package middlewares

import (
	"log"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
)

func accessRoute(c *gin.Context) string {
	if path := c.FullPath(); path != "" {
		return path
	}
	return "(unmatched)"
}

// AccessLog writes only the route template, not a raw request URL, query,
// client address, headers, handler error text or route parameters.
func AccessLog(logger *log.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		c.Next()
		logger.Printf("HTTP %s %s status=%d duration=%s", c.Request.Method, accessRoute(c), c.Writer.Status(), time.Since(start))
	}
}

// SafeRecovery keeps request and panic details out of logs. Gin's default
// recovery can dump request data in debug mode and on broken connections.
func SafeRecovery(logger *log.Logger) gin.HandlerFunc {
	return gin.CustomRecoveryWithWriter(nil, func(c *gin.Context, _ any) {
		logger.Printf("HTTP panic recovered: %s %s", c.Request.Method, accessRoute(c))
		c.AbortWithStatus(http.StatusInternalServerError)
	})
}
