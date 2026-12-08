package middlewares

import (
	"bytes"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestHTTPLoggingOmitsRequestAndPanicSecrets(t *testing.T) {
	var output bytes.Buffer
	logger := log.New(&output, "", 0)
	router := gin.New()
	router.Use(AccessLog(logger), SafeRecovery(logger))
	router.GET("/lookup/:id", func(c *gin.Context) { c.Status(http.StatusNoContent) })
	router.GET("/panic/:id", func(c *gin.Context) { panic("fixture-private-panic-details") })
	for path, want := range map[string]int{"/lookup": http.StatusNoContent, "/panic": http.StatusInternalServerError} {
		req := httptest.NewRequest("GET", path+"/fixture-private-path?token=fixture-private-query", nil)
		req.Header.Set("Authorization", "Bearer fixture-private-header")
		req.RemoteAddr = "192.0.2.21:1234"
		resp := httptest.NewRecorder()
		router.ServeHTTP(resp, req)
		if resp.Code != want {
			t.Fatalf("got %d want %d", resp.Code, want)
		}
	}
	raw := output.String()
	if strings.Contains(raw, "fixture-private") || strings.Contains(raw, "192.0.2.21") ||
		!strings.Contains(raw, "/lookup/:id status=204") || !strings.Contains(raw, "/panic/:id status=500") {
		t.Fatal("access or recovery log failed redaction")
	}
}
