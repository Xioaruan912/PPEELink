package middlewares

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"ppeelink/models"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func TestAPITokenScopeMiddlewareEnforcesDeclaredAdminRoutes(t *testing.T) {
	oldDB := models.DB
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "scope.db")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	models.DB = db
	t.Cleanup(func() {
		models.DB = oldDB
		sqlDB, err := db.DB()
		if err == nil {
			_ = sqlDB.Close()
		}
	})
	if err := db.AutoMigrate(&models.APIToken{}); err != nil {
		t.Fatal(err)
	}
	credentials := map[string]string{}
	for _, scope := range []string{"read", "write", "admin"} {
		plain, prefix, digest, err := models.GenerateAPIToken()
		if err != nil {
			t.Fatal(err)
		}
		credentials[scope] = plain
		if err := db.Create(&models.APIToken{Name: "fixture-" + scope, Scopes: scope, TokenPrefix: prefix, TokenHash: digest, Enabled: true}).Error; err != nil {
			t.Fatal(err)
		}
	}
	r := gin.New()
	r.Use(AuthorToken)
	done := func(c *gin.Context) { c.Status(http.StatusNoContent) }
	r.GET("/api/v1/monitors/list", done)
	r.POST("/api/v1/users/create", done)
	r.POST("/api/v1/ops/backup/webdav/restore", done)
	r.POST("/api/v1/tasks/retry", done)
	r.POST("/api/v1/probes/push-config", done)
	r.POST("/api/v1/unknown/route", done)
	r.POST("/api/v1/auth/login-other", done)
	for _, fixture := range []struct {
		method, path       string
		read, write, admin int
	}{
		{"GET", "/api/v1/monitors/list", 204, 204, 204},
		{"POST", "/api/v1/users/create", 403, 403, 204},
		{"POST", "/api/v1/ops/backup/webdav/restore", 403, 403, 204},
		{"POST", "/api/v1/tasks/retry", 403, 403, 204},
		{"POST", "/api/v1/probes/push-config", 403, 403, 204},
		{"POST", "/api/v1/unknown/route", 403, 403, 403},
		{"POST", "/api/v1/auth/login-other", 403, 403, 403},
	} {
		for scope, want := range map[string]int{"read": fixture.read, "write": fixture.write, "admin": fixture.admin} {
			req := httptest.NewRequest(fixture.method, fixture.path, nil)
			req.Header.Set("Authorization", "Bearer "+credentials[scope])
			got := httptest.NewRecorder()
			r.ServeHTTP(got, req)
			if got.Code != want {
				t.Errorf("%s %s with %s: got %d want %d", fixture.method, fixture.path, scope, got.Code, want)
			}
		}
	}
}
