package api

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
	"ppeelink/middlewares"
	"ppeelink/models"
)

func TestSubscriptionImportDiagnosticHTTP(t *testing.T) {
	setupTestDB(t)
	if err := models.DB.AutoMigrate(&models.PanelSession{}, &models.AuditLog{}); err != nil {
		t.Fatal(err)
	}
	const endpoint = "/api/v1/subcription/import-diagnostic"
	const sourceToken = "fixture-mobile-subscription-key"
	node := models.Node{Name: "Fixture", Link: "trojan://fixture@127.0.0.1:443#Fixture"}
	if err := models.DB.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	sub := models.Subcription{Name: "Probe fixture", Token: sourceToken, Config: "{}", Nodes: []models.Node{node}}
	if err := models.DB.Create(&sub).Error; err != nil {
		t.Fatal(err)
	}
	makeUser := func(name string, assigned bool) (*models.User, string) {
		t.Helper()
		user := &models.User{Username: name, Password: "synthetic-mobile-password", Role: models.RoleUser}
		if err := user.Create(); err != nil {
			t.Fatal(err)
		}
		if assigned {
			if err := models.DB.Model(user).Association("Subscriptions").Append(&sub); err != nil {
				t.Fatal(err)
			}
		}
		token, err := getToken(user)
		if err != nil {
			t.Fatal(err)
		}
		return user, token
	}
	owner, ownerJWT := makeUser("mobile-owner", true)
	_, otherJWT := makeUser("mobile-other", true)
	_, noAssignmentJWT := makeUser("mobile-unassigned", false)
	r := gin.New()
	r.Use(middlewares.AuthorToken, middlewares.AuditTrail)
	r.POST(endpoint, StartSubscriptionImportDiagnostic)
	r.GET(endpoint, SubscriptionImportDiagnosticStatus)
	r.DELETE(endpoint, StopSubscriptionImportDiagnostic)
	// Observe the middleware signal, without running the legacy external
	// geo-lookup or needing any actual device/remote service in this fixture.
	skipIP := false
	r.GET("/c/", func(c *gin.Context) {
		GetClient(c)
		skipIP = c.GetBool(middlewares.SkipSubscriptionIPKey)
	})
	call := func(method, path, jwt, id string, body any, want int) importDiagnosticResult {
		t.Helper()
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(method, path, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		if jwt != "" {
			req.Header.Set("Authorization", "Bearer "+jwt)
		}
		if id != "" {
			req.Header.Set(importDiagnosticHeader, id)
			req.Header.Set("X-PPEELink-Subscription-ID", "1")
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s %s: got %d, want %d: %s", method, strings.Split(path, "?")[0], rec.Code, want, rec.Body.String())
		}
		if path == endpoint && strings.Contains(rec.Body.String(), sourceToken) {
			t.Fatal("diagnostic controller response included the subscription credential")
		}
		var reply struct{ Data importDiagnosticResult }
		_ = json.Unmarshal(rec.Body.Bytes(), &reply)
		return reply.Data
	}
	request := gin.H{"subscriptionId": sub.ID, "client": "shadowrocket"}
	call("POST", endpoint, noAssignmentJWT, "", request, http.StatusNotFound)
	d := call("POST", endpoint, ownerJWT, "", request, http.StatusOK)
	if d.ID == "" || d.Status != "waiting" || time.Until(d.ExpiresAt) > importDiagnosticTTL || !d.ExpiresAt.After(time.Now()) {
		t.Fatalf("unexpected start result: %+v", d)
	}
	call("GET", endpoint, "", d.ID, nil, http.StatusBadRequest) // possession does not authenticate the panel
	if x := call("GET", endpoint, otherJWT, d.ID, nil, http.StatusOK); x.Status != "unavailable" || x.ID != "" {
		t.Fatalf("another assigned user saw the receipt: %+v", x)
	}
	call("GET", "/c/?"+url.Values{"import_check": {d.ID}, "client": {"shadowrocket"}}.Encode(), "", "", nil, http.StatusBadRequest)
	if skipIP {
		t.Fatal("a bare receipt unexpectedly matched authorization")
	}
	const wrongToken = "fixture-invalid-never-log"
	var sqlLogs bytes.Buffer
	priorDB := models.DB
	models.DB = models.DB.Session(&gorm.Session{Logger: logger.New(log.New(&sqlLogs, "", 0), logger.Config{LogLevel: logger.Info})})
	call("GET", "/c/?"+url.Values{"token": {wrongToken}, "import_check": {d.ID}, "client": {"shadowrocket"}}.Encode(), "", "", nil, http.StatusNotFound)
	models.DB = priorDB
	if strings.Contains(sqlLogs.String(), wrongToken) || skipIP {
		t.Fatal("an invalid subscription request leaked its token or matched authorization")
	}
	path := func(client string) string {
		return "/c/?" + url.Values{"token": {sourceToken}, "import_check": {d.ID}, "client": {client}}.Encode()
	}
	call("GET", path("v2ray"), "", "", nil, http.StatusOK)
	if skipIP {
		t.Fatal("the wrong client must not bypass normal logging")
	}
	if x := call("GET", endpoint, ownerJWT, d.ID, nil, http.StatusOK); x.Status != "waiting" {
		t.Fatalf("unmatched requests observed by receipt: %+v", x)
	}
	call("GET", path("shadowrocket"), "", "", nil, http.StatusOK)
	if !skipIP {
		t.Fatal("valid diagnostic did not skip legacy IP geolocation")
	}
	if x := call("GET", endpoint, ownerJWT, d.ID, nil, http.StatusOK); x.Status != "served" {
		t.Fatalf("no served observation: %+v", x)
	}
	if err := models.DB.Model(&sub).Association("Nodes").Clear(); err != nil {
		t.Fatal(err)
	}
	call("GET", path("shadowrocket"), "", "", nil, http.StatusUnprocessableEntity)
	if x := call("GET", endpoint, ownerJWT, d.ID, nil, http.StatusOK); x.Status != "incompatible" {
		t.Fatalf("no incompatibility observation: %+v", x)
	}
	if x := call("DELETE", endpoint, otherJWT, d.ID, nil, http.StatusOK); x.Status != "unavailable" {
		t.Fatalf("another assigned user unexpectedly controls receipt: %+v", x)
	}
	if x := call("GET", endpoint, ownerJWT, d.ID, nil, http.StatusOK); x.Status != "incompatible" {
		t.Fatal("another user's delete ended the receipt")
	}
	if err := models.DB.Model(owner).Association("Subscriptions").Clear(); err != nil {
		t.Fatal(err)
	}
	call("GET", endpoint, ownerJWT, d.ID, nil, http.StatusNotFound)
	call("DELETE", endpoint, ownerJWT, d.ID, nil, http.StatusNotFound)
	if err := models.DB.Model(owner).Association("Subscriptions").Append(&sub); err != nil {
		t.Fatal(err)
	}
	if x := call("DELETE", endpoint, ownerJWT, d.ID, nil, http.StatusOK); x.Status != "unavailable" {
		t.Fatalf("stop returned an active receipt: %+v", x)
	}
	call("GET", path("shadowrocket"), "", "", nil, http.StatusUnprocessableEntity)
	if skipIP {
		t.Fatal("stopped receipt still skipping legacy behavior")
	}
	var events []models.AuditLog
	if err := models.DB.Find(&events).Error; err != nil || len(events) == 0 {
		t.Fatalf("missing audit metadata: %v", err)
	}
	for _, e := range events {
		if e.IP != "" || e.Path != endpoint {
			t.Fatalf("private data landed in diagnostic audit: %+v", e)
		}
	}
}

func TestSubscriptionImportDiagnosticExpiryAndFallback(t *testing.T) {
	gin.SetMode(gin.TestMode)
	diagnostic, added, err := startImportDiagnostic(9501, 9502, "loon")
	if err != nil || !added {
		t.Fatalf("start: %v", err)
	}
	defer func() {
		subscriptionImportDiagnostics.Lock()
		defer subscriptionImportDiagnostics.Unlock()
		if d := subscriptionImportDiagnostics.items[diagnostic.ID]; d != nil {
			d.timer.Stop()
			delete(subscriptionImportDiagnostics.items, diagnostic.ID)
		}
	}()
	request := func() (*gin.Context, *httptest.ResponseRecorder) {
		t.Helper()
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest("GET", "/c/?import_check="+diagnostic.ID, nil)
		return c, rec
	}
	c, rec := request()
	done := observeSubscriptionImport(c, 9502, "loon")
	c.Header("X-SubLinkX-Artifact", "last-known-good")
	c.String(200, "fixture")
	done()
	subscriptionImportDiagnostics.Lock()
	d := subscriptionImportDiagnostics.items[diagnostic.ID]
	status := d.result.Status
	d.result.ExpiresAt = time.Now().Add(-time.Second)
	subscriptionImportDiagnostics.Unlock()
	if status != "served_fallback" || rec.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("fallback/no-store missing: %q, %v", status, rec.Header())
	}
	c, _ = request()
	done = observeSubscriptionImport(c, 9502, "loon")
	c.String(422, "fixture")
	done()
	if c.GetBool(middlewares.SkipSubscriptionIPKey) {
		t.Fatal("expired identifiers must no longer observe requests")
	}
	subscriptionImportDiagnostics.Lock()
	status = d.result.Status
	subscriptionImportDiagnostics.Unlock()
	if status != "served_fallback" {
		t.Fatalf("expired receipt was updated: %s", status)
	}
}
