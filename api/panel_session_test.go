package api

import (
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"ppeelink/middlewares"
	"ppeelink/models"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func TestPanelSessionLogoutSurvivesSQLiteReopen(t *testing.T) {
	oldDB, oldSecret := models.DB, middlewares.Secret
	t.Cleanup(func() { models.DB, middlewares.Secret = oldDB, oldSecret })
	middlewares.Secret = []byte("synthetic-session-test-signing-key")
	dbPath := filepath.Join(t.TempDir(), "panel.db")
	open := func() *gorm.DB {
		db, err := gorm.Open(sqlite.Open(dbPath), &gorm.Config{})
		if err != nil {
			t.Fatal(err)
		}
		models.DB = db
		return db
	}
	closeDB := func() {
		sqlDB, err := models.DB.DB()
		if err != nil {
			t.Fatal(err)
		}
		if err := sqlDB.Close(); err != nil {
			t.Fatal(err)
		}
	}
	db := open()
	if err := db.AutoMigrate(&models.User{}, &models.PanelSession{}); err != nil {
		t.Fatal(err)
	}
	user := &models.User{Username: "account", Password: "synthetic-panel-login", Role: models.RoleAdmin}
	if err := user.Create(); err != nil {
		t.Fatal(err)
	}
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(middlewares.AuthorToken)
	router.POST("/api/v1/auth/login", UserLogin)
	router.DELETE("/api/v1/auth/logout", UserOut)
	router.GET("/api/v1/users/me", UserMe)
	login := func(password string) string {
		t.Helper()
		form := url.Values{"username": {user.Username}, "password": {password}}
		req := httptest.NewRequest("POST", "/api/v1/auth/login", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		var reply struct {
			Data struct {
				AccessToken string `json:"accessToken"`
			} `json:"data"`
		}
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &reply) != nil || reply.Data.AccessToken == "" {
			t.Fatalf("login failed: %d", rec.Code)
		}
		return reply.Data.AccessToken
	}
	call := func(method, path, token string) int {
		t.Helper()
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec.Code
	}
	first, second := login("synthetic-panel-login"), login("synthetic-panel-login")
	if first == second {
		t.Fatal("simultaneous logins must have distinct sessions")
	}
	if code := call("GET", "/api/v1/users/me", first); code != 200 {
		t.Fatalf("signed-in request status %d", code)
	}
	if code := call("DELETE", "/api/v1/auth/logout", first); code != 200 {
		t.Fatalf("logout status %d", code)
	}
	closeDB()
	defer closeDB()
	db = open()
	if code := call("GET", "/api/v1/users/me", first); code != 401 {
		t.Fatalf("logged-out session after database reopen: %d", code)
	}
	if code := call("GET", "/api/v1/users/me", second); code != 200 {
		t.Fatalf("independent session after database reopen: %d", code)
	}
	if err := user.Set(&models.User{Password: "updated-synthetic-panel-login"}); err != nil {
		t.Fatal(err)
	}
	if code := call("GET", "/api/v1/users/me", second); code != 401 {
		t.Fatalf("pre-reset session status %d", code)
	}
	third := login("updated-synthetic-panel-login")
	if err := models.PrepareRestoredSessions(db); err != nil {
		t.Fatal(err)
	}
	if code := call("GET", "/api/v1/users/me", third); code != 401 {
		t.Fatalf("restored historical session status %d", code)
	}
}
