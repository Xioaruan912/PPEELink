package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"ppeelink/models"
)

func testFleetProbe(t *testing.T, name string, online, reportIP, allowClash, auto bool) models.Probe {
	t.Helper()
	p := models.Probe{
		Name: name, TokenHash: models.HashProbeToken("fixture-" + name), Enabled: true,
		ReportPublicIP: &reportIP, AllowClash: &allowClash, AutoProbe: auto,
		Concurrency: 4, ISP: "fixture", Version: "1.15",
	}
	if online {
		now := time.Now()
		p.LastSeenAt = &now
	}
	if err := models.DB.Create(&p).Error; err != nil {
		t.Fatal(err)
	}
	return p
}

func setupFleetProbeDB(t *testing.T) {
	t.Helper()
	setupTestDB(t)
	if err := models.DB.AutoMigrate(&models.Probe{}); err != nil {
		t.Fatal(err)
	}
}

func TestProbeFleetSettingsOnlyChangeExplicitTargetsAndFields(t *testing.T) {
	setupFleetProbeDB(t)
	a := testFleetProbe(t, "a", true, false, false, true)
	b := testFleetProbe(t, "b", true, true, true, false)
	offline := testFleetProbe(t, "offline", false, true, false, false)

	for _, body := range []any{
		gin.H{"concurrency": 6},
		gin.H{"probeIds": []uint{}, "concurrency": 6},
		gin.H{"probeIds": []uint{a.ID}},
	} {
		response := jsonRequest(t, ProbePushConfig, body, nil)
		if response.Code != 400 {
			t.Fatalf("implicit/empty change must fail: %d %s", response.Code, response.Body)
		}
	}
	waitA := probeHub.register(a.ID)
	defer probeHub.unregister(a.ID, waitA)
	waitB := probeHub.register(b.ID)
	defer probeHub.unregister(b.ID, waitB)
	responseCh := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		responseCh <- jsonRequest(t, ProbePushConfig, gin.H{
			"probeIds": []uint{a.ID, b.ID, a.ID, offline.ID, 99999}, "concurrency": 6,
		}, nil)
	}()
	for _, target := range []struct {
		probe models.Probe
		wait  <-chan queuedProbeJob
	}{{a, waitA}, {b, waitB}} {
		select {
		case job := <-target.wait:
			raw, _ := json.Marshal(job.Config)
			if job.Action != "set-config" || string(raw) != `{"concurrency":6}` {
				t.Fatalf("sent untouched fields to %d: %s %s", target.probe.ID, job.Action, raw)
			}
			// A different device cannot complete this operation; use the real Ack handler.
			jsonRequest(t, ProbeAck, gin.H{"jobId": job.ID, "action": "set-config", "ok": false, "error": "unrelated device"}, func(c *gin.Context) {
				c.Request.Header.Set("Authorization", "Probe fixture-offline")
			})
			jsonRequest(t, ProbeAck, gin.H{"jobId": job.ID, "action": "set-config", "ok": true}, func(c *gin.Context) {
				c.Request.Header.Set("Authorization", "Probe fixture-"+target.probe.Name)
			})
		case <-time.After(3 * time.Second):
			t.Fatal("expected config delivery")
		}
	}
	select {
	case response := <-responseCh:
		var result struct {
			Data struct {
				Results []struct {
					ProbeID uint
					Saved   bool
					Status  string
				}
				OkCount int
				Total   int
			}
		}
		if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &result) != nil || result.Data.OkCount != 2 || result.Data.Total != 4 {
			t.Fatalf("unexpected batch results: %d %s", response.Code, response.Body)
		}
		for i, status := range []string{"acknowledged", "acknowledged", "offline", "unavailable"} {
			if out := result.Data.Results[i]; out.Status != status || out.Saved != (i < 2) {
				t.Fatalf("unexpected per-device outcome: %+v", out)
			}
		}
	case <-time.After(3 * time.Second):
		t.Fatal("missing batch response")
	}

	for _, orig := range []models.Probe{a, b, offline} {
		var saved models.Probe
		if err := models.DB.First(&saved, orig.ID).Error; err != nil {
			t.Fatal(err)
		}
		wantConcurrency := 6
		if orig.ID == offline.ID {
			wantConcurrency = orig.Concurrency
		}
		if saved.Concurrency != wantConcurrency || saved.AutoProbe != orig.AutoProbe ||
			*saved.AllowClash != *orig.AllowClash || *saved.ReportPublicIP != *orig.ReportPublicIP {
			t.Fatalf("unexpected persisted fields for %s: %+v", orig.Name, saved)
		}
	}

	// An explicitly false panel-side field is a change and never sends a device job.
	auto := jsonRequest(t, ProbePushConfig, gin.H{"probeIds": []uint{a.ID}, "autoProbe": false}, nil)
	if auto.Code != 200 || !containsReceiptStatus(auto, "saved") {
		t.Fatalf("panel-only change should be acknowledged as saved: %d %s", auto.Code, auto.Body)
	}
	var saved models.Probe
	if err := models.DB.First(&saved, a.ID).Error; err != nil || saved.AutoProbe {
		t.Fatalf("explicit false should persist: %v %+v", err, saved)
	}
}

func containsReceiptStatus(resp *httptest.ResponseRecorder, status string) bool {
	return json.Valid(resp.Body.Bytes()) && strings.Contains(resp.Body.String(), fmt.Sprintf(`"status":"%s"`, status))
}

func TestProbeUpgradeRequiresFreshVersionAfterDelivery(t *testing.T) {
	setupFleetProbeDB(t)
	device := testFleetProbe(t, "update", true, false, true, false)
	t.Cleanup(func() { probeUpgrades.forget(device.ID) })
	poll := func(version string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodGet, "/?version="+version, nil)
		c.Request.Header.Set("Authorization", "Probe fixture-update")
		ProbeWait(c)
		return rec
	}
	progress := func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodGet, "/", nil)
		ProbeList(c)
		return rec
	}
	// Let a real ProbeWait exit promptly after recording its version.
	dummy := func() {
		t.Helper()
		id, _, ok := probeHub.dispatchAction(device.ID, "probe", nil, true)
		if !ok {
			t.Fatal("failed to queue isolated test poll")
		}
		t.Cleanup(func() { probeHub.cleanupDone(id) })
	}

	start := jsonRequest(t, ProbeUpdate, gin.H{"id": device.ID}, nil)
	if start.Code != 200 || !containsReceiptStatus(start, "queued") {
		t.Fatalf("should accept without claiming delivery: %d %s", start.Code, start.Body)
	}
	sw := poll("1.15")
	var delivered struct {
		Data struct{ JobID, Action string }
	}
	if sw.Code != 200 || json.Unmarshal(sw.Body.Bytes(), &delivered) != nil || delivered.Data.Action != "update" || delivered.Data.JobID == "" {
		t.Fatalf("device didn't receive update: %s", sw.Body)
	}
	jsonRequest(t, ProbeAck, gin.H{"jobId": delivered.Data.JobID, "action": "update", "ok": true}, func(c *gin.Context) {
		c.Request.Header.Set("Authorization", "Probe fixture-update")
	})
	for _, version := range []string{"", "1.15"} {
		dummy()
		poll(version)
		if response := progress(); !containsReceiptStatus(response, "waiting-version") {
			t.Fatalf("ACK, old version and generic heartbeat are not completion: %s", response.Body)
		}
	}
	dummy()
	poll(latestUserAgentVersion)
	if response := progress(); !containsReceiptStatus(response, "verified") {
		t.Fatalf("fresh target report should verify: %s", response.Body)
	}

	start = jsonRequest(t, ProbeUpdate, gin.H{"id": device.ID}, nil)
	if start.Code != 200 || !containsReceiptStatus(start, "queued") {
		t.Fatalf("reinstall request must not act like a previous receipt: %s", start.Body)
	}
	poll(latestUserAgentVersion)
	dummy()
	poll(latestUserAgentVersion)
	if response := progress(); !containsReceiptStatus(response, "restart-unverified") {
		t.Fatalf("same Version is not a restart identifier: %s", response.Body)
	}
}

func TestProbeUpgradeExpiryAndPreDeliveryHeartbeats(t *testing.T) {
	now := time.Now()
	u := &probeUpgradeTracker{receipts: make(map[uint]probeUpgradeReceipt)}
	if _, started := u.begin(1, "first", "1.15", now); !started {
		t.Fatal("first update should start")
	}
	if _, started := u.begin(1, "duplicate", "1.15", now); started {
		t.Fatal("in-flight update must not enqueue another job")
	}
	u.observeVersion(1, latestUserAgentVersion, now.Add(time.Second))
	if !u.deliver(1, "first", now.Add(2*time.Second)) {
		t.Fatal("expected to deliver first job")
	}
	u.observeVersion(1, latestUserAgentVersion, now.Add(time.Second))
	if got := u.get(1, now.Add(3*time.Second)); got.Status != "waiting-version" {
		t.Fatalf("pre-delivery request confirmed upgrade: %+v", got)
	}
	if got := u.get(1, now.Add(probeUpgradeReceiptWindow)); got.Status != "unconfirmed" {
		t.Fatalf("timed-out upgrade should remain unconfirmed: %+v", got)
	}
}
