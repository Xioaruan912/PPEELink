package api

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"net/http"
	"net/http/httptest"
	"net/url"
	"ppeelink/models"
	"strings"
	"testing"
	"time"
)

func fetchPublicSub(t *testing.T, sub models.Subcription, client string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/c/?client="+client+"&token="+url.QueryEscape(sub.Token), nil)
	GetClient(c)
	return w
}
func TestPublicPublicationKeepsBoundedRedactedHistory(t *testing.T) {
	sub, _, nodes := deliveryFixture(t)
	sub.Config = "{}"
	if err := models.DB.Model(&sub).Update("config", sub.Config).Error; err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 7; i++ {
		link := fmt.Sprintf("trojan://fixture-private@node-%d.example.test:443#node", i)
		if err := models.DB.Model(&nodes[0]).Update("link", link).Error; err != nil {
			t.Fatal(err)
		}
		r := fetchPublicSub(t, sub, "v2ray")
		if r.Code != 200 {
			t.Fatalf("round %d returned %d", i, r.Code)
		}
	}
	if r := fetchPublicSub(t, sub, "v2ray"); r.Code != 200 {
		t.Fatal("repeat failed")
	}
	var a []models.SubscriptionArtifact
	models.DB.Where("subscription_id=? AND client=?", sub.ID, "v2ray").Order("id desc").Find(&a)
	if len(a) != artifactRetention || a[0].ID != 7 || a[len(a)-1].ID != 3 {
		t.Fatalf("retention/dedup %v, latest=%v", len(a), a[0].ID)
	}
	for _, v := range a {
		if v.ValidationStatus != "structure-valid" || v.TestStatus != "not-run" {
			t.Fatal("unexpected validation claims")
		}
	}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("GET", fmt.Sprintf("/api/v1/subcription/history?id=%d", sub.ID), nil)
	SubscriptionHistory(c)
	var history struct{ Data []artifactSummary }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &history) != nil || len(history.Data) != 5 {
		t.Fatal(w.Code, w.Body.String())
	}
	if !history.Data[0].Current || history.Data[0].Change == nil || !history.Data[0].Change.Content || history.Data[4].Change != nil {
		t.Fatal("incorrect predecessor or pointer")
	}
	for _, private := range []string{"fixture-private", "node-6.example.test", string(a[0].Content), a[0].ContentChecksum, a[0].InputDigest} {
		if strings.Contains(w.Body.String(), private) {
			t.Fatal("history returned private data")
		}
	}
	if err := sub.Del(); err != nil {
		t.Fatal(err)
	}
	var count int64
	models.DB.Model(&models.SubscriptionArtifact{}).Where("subscription_id=?", sub.ID).Count(&count)
	if count != 0 {
		t.Fatal("deleted subscription retained version bodies")
	}
}
func TestPublicationRollbackAndLateBuildCannotDisplacePointer(t *testing.T) {
	sub, _, _ := deliveryFixture(t)
	save := func(want uint, body string) error {
		return models.DB.Transaction(func(tx *gorm.DB) error {
			return saveArtifact(tx, sub.ID, "fixture", want, []byte(body), preparedOutput{digest: body})
		})
	}
	if err := save(0, "first"); err != nil {
		t.Fatal(err)
	}
	pointer := func() uint {
		id, e := pointerID(models.DB, sub.ID, "fixture")
		if e != nil {
			t.Fatal(e)
		}
		return id
	}
	first := pointer()
	if err := save(first, "second"); err != nil {
		t.Fatal(err)
	}
	second := pointer()
	if err := save(first, "late-build"); err == nil || pointer() != second {
		t.Fatal("stale generation replaced pointer")
	}
	if err := models.DB.Exec("CREATE TRIGGER simulate_store_fault BEFORE UPDATE ON subscription_artifact_pointers BEGIN SELECT RAISE(ABORT,'fixture'); END").Error; err != nil {
		t.Fatal(err)
	}
	if err := save(second, "third"); err == nil || pointer() != second {
		t.Fatal("pointer failure was ignored")
	}
	var count int64
	models.DB.Model(&models.SubscriptionArtifact{}).Where("subscription_id=?", sub.ID).Count(&count)
	if count != 2 {
		t.Fatal("failed publication left orphan")
	}
}
func TestPublicBuildRechecksScopeAfterUpstreamRead(t *testing.T) {
	t.Setenv("SUBLINKX_ALLOW_PRIVATE_FETCH", "1")
	sub, _, nodes := deliveryFixture(t)
	started := make(chan struct{})
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { close(started); <-release; fmt.Fprintln(w, testLinkA) }))
	defer server.Close()
	if err := models.DB.Model(&nodes[0]).Update("link", server.URL+"/source?q=x,y").Error; err != nil {
		t.Fatal(err)
	}
	if err := models.DB.Model(&sub).Update("config", "{}").Error; err != nil {
		t.Fatal(err)
	}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- fetchPublicSub(t, sub, "v2ray") }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("missing expected upstream read")
	}
	e := models.DB.Model(&nodes[0]).Update("delivery_disabled", true).Error
	close(release)
	if e != nil {
		t.Fatal(e)
	}
	w := <-done
	if w.Code == 200 || w.Header().Get("X-SubLinkX-Artifact") != "" {
		t.Fatal("stale build served across policy change")
	}
	var n int64
	models.DB.Model(&models.SubscriptionArtifact{}).Count(&n)
	if n != 0 {
		t.Fatal("stale build retained")
	}
}

func TestFallbackMatchesExactReauthorizedInputs(t *testing.T) {
	sub, _, nodes := deliveryFixture(t)
	sub.Config = "{}"
	if e := models.DB.Model(&sub).Update("config", sub.Config).Error; e != nil {
		t.Fatal(e)
	}
	r := fetchPublicSub(t, sub, "v2ray")
	if r.Code != 200 {
		t.Fatal(r.Code)
	}
	id, e := pointerID(models.DB, sub.ID, "v2ray")
	if e != nil {
		t.Fatal(e)
	}
	prep := func() preparedOutput {
		state, e := readDeliveryState(models.DB, sub)
		if e != nil {
			t.Fatal(e)
		}
		p, e := prepareOutput(context.Background(), state, "v2ray", "http://example.com", state.sub.Pipeline, false)
		if e != nil {
			t.Fatal(e)
		}
		return p
	}
	p := prep()
	old, e := recoverArtifactFor(models.DB, sub.ID, "v2ray", id, p, false)
	if e != nil || string(old) != r.Body.String() {
		t.Fatalf("eligible fallback not identical: %v", e)
	}
	p.canReplay = false
	if _, e := recoverArtifactFor(models.DB, sub.ID, "v2ray", id, p, false); e == nil {
		t.Fatal("dynamic inputs replayed")
	}
	if e := models.DB.Model(&nodes[0]).Update("delivery_disabled", true).Error; e != nil {
		t.Fatal(e)
	}
	if _, e := recoverArtifactFor(models.DB, sub.ID, "v2ray", id, prep(), false); e == nil {
		t.Fatal("changed admission replayed")
	}
	if e := models.DB.Model(&models.Subcription{}).Where("id = ?", sub.ID).Update("token", "replacement").Error; e != nil {
		t.Fatal(e)
	}
	if _, e := readDeliveryState(models.DB, sub); e == nil {
		t.Fatal("revoked token retained scope")
	}
}
