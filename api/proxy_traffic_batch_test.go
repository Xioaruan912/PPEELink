package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"ppeelink/models"
	"ppeelink/xraycore"
)

const testAccountTrafficStream = "0123456789abcdef0123456789abcdef"

func TestAccountTrafficBatchThroughAgentEndpoints(t *testing.T) {
	server, _ := setupProxyDB(t)
	if err := models.DB.AutoMigrate(&models.ProxyTrafficReceipt{}); err != nil {
		t.Fatal(err)
	}
	acc := addAccount(t, "batch-test", nil)
	engine := gin.New()
	engine.GET("/api/v1/agent/spec", AgentSpec)
	specRequest := httptest.NewRequest(http.MethodGet, "/api/v1/agent/spec?arch=amd64", nil)
	specRequest.Header.Set("Authorization", "Agent agent-secret")
	specResponse := httptest.NewRecorder()
	engine.ServeHTTP(specResponse, specRequest)
	var spec struct{ Data xraycore.Spec }
	if err := json.Unmarshal(specResponse.Body.Bytes(), &spec); err != nil || specResponse.Code != 200 || spec.Data.TrafficBatchVersion != 1 {
		t.Fatalf("spec did not advertise the batch protocol: %d %s", specResponse.Code, specResponse.Body)
	}

	batch := xraycore.AccountTrafficBatch{StreamID: testAccountTrafficStream, Sequence: 1, Counters: map[string]xraycore.Counter{acc.Email(): {Up: 100}}}
	send := func(b xraycore.AccountTrafficBatch) *httptest.ResponseRecorder {
		return agentIdentityRequest(AgentReport, "agent-secret", xraycore.Report{TrafficBatch: &b})
	}
	wantAck := func(r *httptest.ResponseRecorder, batch xraycore.AccountTrafficBatch) {
		t.Helper()
		var ack struct {
			Data struct{ TrafficBatchID string }
		}
		if err := json.Unmarshal(r.Body.Bytes(), &ack); err != nil || r.Code != 200 || ack.Data.TrafficBatchID != batch.ID() {
			t.Fatalf("wanted ACK for %s, got %d %s", batch.ID(), r.Code, r.Body)
		}
	}
	wantUsage := func(want int64) {
		t.Helper()
		var account models.ProxyAccount
		var totals struct{ Total int64 }
		if err := models.DB.First(&account, acc.UserID).Error; err != nil {
			t.Fatal(err)
		}
		if err := models.DB.Model(&models.ProxyTraffic{}).Select("COALESCE(SUM(up + down), 0) AS total").
			Where("server_id = ? AND user_id = ?", server.ID, acc.UserID).Scan(&totals).Error; err != nil {
			t.Fatal(err)
		}
		if account.TrafficUsed != want || totals.Total != want {
			t.Fatalf("usage=%d daily total=%d want=%d", account.TrafficUsed, totals.Total, want)
		}
	}

	// A failed receipt write must roll back balances and daily aggregation.
	if err := models.DB.Exec(`CREATE TRIGGER stop_traffic_receipt BEFORE INSERT ON proxy_traffic_receipts BEGIN SELECT RAISE(ABORT, 'simulated receipt failure'); END`).Error; err != nil {
		t.Fatal(err)
	}
	if r := send(batch); r.Code != 500 {
		t.Fatalf("receipt failure acknowledged: %d %s", r.Code, r.Body)
	}
	wantUsage(0)
	if err := models.DB.Exec("DROP TRIGGER stop_traffic_receipt").Error; err != nil {
		t.Fatal(err)
	}

	// Simulate a successful HTTP response the Agent does not receive, then retry
	// the frozen batch and report separately collected increments.
	if r := send(batch); r.Code != 200 {
		t.Fatalf("first report: %d %s", r.Code, r.Body)
	}
	wantAck(send(batch), batch)
	next := batch
	next.Sequence++
	next.Counters = map[string]xraycore.Counter{acc.Email(): {Down: 30}}
	wantAck(send(next), next)
	wantAck(send(batch), batch)
	wantUsage(130)

	changed := next
	changed.Counters = map[string]xraycore.Counter{acc.Email(): {Down: 31}}
	if r := send(changed); r.Code != 400 {
		t.Fatalf("modified batch received an ACK: %d %s", r.Code, r.Body)
	}
	wantUsage(130)
	var receipts int64
	if err := models.DB.Model(&models.ProxyTrafficReceipt{}).Count(&receipts).Error; err != nil || receipts != 1 {
		t.Fatalf("one receipt per stream, got %d: %v", receipts, err)
	}

	// Pre-upgrade standalone Agents still send the original flat traffic map.
	legacy := agentIdentityRequest(AgentReport, "agent-secret", xraycore.Report{Traffic: map[string]xraycore.Counter{acc.Email(): {Up: 5}}})
	if legacy.Code != 200 {
		t.Fatalf("legacy report rejected: %s", legacy.Body)
	}
	wantUsage(135)
}

func TestAccountTrafficBatchRetryDoesNotMoveToNextDay(t *testing.T) {
	server, _ := setupProxyDB(t)
	if err := models.DB.AutoMigrate(&models.ProxyTrafficReceipt{}); err != nil {
		t.Fatal(err)
	}
	acc := addAccount(t, "day-test", nil)
	batch := xraycore.AccountTrafficBatch{StreamID: testAccountTrafficStream, Sequence: 1, Counters: map[string]xraycore.Counter{acc.Email(): {Up: 100}}}
	days := []string{"2026-11-30", "2026-12-01"}
	for _, day := range days {
		if err := models.DB.Transaction(func(tx *gorm.DB) error { return applyAccountTrafficBatch(tx, server.ID, day, &batch) }); err != nil {
			t.Fatal(err)
		}
	}
	var rows []models.ProxyTraffic
	if err := models.DB.Find(&rows).Error; err != nil || len(rows) != 1 || rows[0].Day != days[0] || rows[0].Up != 100 {
		t.Fatalf("retry changed accounting: %+v %v", rows, err)
	}
	var account models.ProxyAccount
	if err := models.DB.First(&account, acc.UserID).Error; err != nil || account.TrafficUsed != 100 {
		t.Fatalf("retry changed quota usage: %d %v", account.TrafficUsed, err)
	}
	var receipt models.ProxyTrafficReceipt
	if err := models.DB.First(&receipt).Error; err != nil || receipt.Day != days[0] || receipt.Sequence != 1 {
		t.Fatalf("receipt: %+v %v", receipt, err)
	}
}
