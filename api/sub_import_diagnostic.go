package api

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"ppeelink/middlewares"
	"ppeelink/models"
)

const (
	importDiagnosticTTL    = 5 * time.Minute
	importDiagnosticLimit  = 128
	importDiagnosticHeader = "X-PPEELink-Import-Check"
)

type importDiagnosticResult struct {
	ID        string    `json:"id"`
	Status    string    `json:"status"`
	ExpiresAt time.Time `json:"expiresAt"`
}

type importDiagnostic struct {
	result importDiagnosticResult
	userID int
	subID  int
	client string
	timer  *time.Timer
}

var subscriptionImportDiagnostics = struct {
	sync.Mutex
	items map[string]*importDiagnostic
}{items: make(map[string]*importDiagnostic)}

// The receipt identifies a short-lived observation, not a credential. Keep
// only the ownership/matching keys and the result in memory, never data from
// the fetch (address, token, User-Agent, body, or error text).
func startImportDiagnostic(userID, subID int, client string) (importDiagnosticResult, bool, error) {
	var raw [24]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return importDiagnosticResult{}, false, err
	}
	id := base64.RawURLEncoding.EncodeToString(raw[:])
	subscriptionImportDiagnostics.Lock()
	defer subscriptionImportDiagnostics.Unlock()
	now := time.Now()
	for oldID, old := range subscriptionImportDiagnostics.items {
		if !old.result.ExpiresAt.After(now) || (old.userID == userID && old.subID == subID && old.client == client) {
			old.timer.Stop()
			delete(subscriptionImportDiagnostics.items, oldID)
		}
	}
	if len(subscriptionImportDiagnostics.items) >= importDiagnosticLimit {
		return importDiagnosticResult{}, false, nil
	}
	d := &importDiagnostic{
		result: importDiagnosticResult{ID: id, Status: "waiting", ExpiresAt: now.Add(importDiagnosticTTL)},
		userID: userID, subID: subID, client: client,
	}
	subscriptionImportDiagnostics.items[id] = d
	d.timer = time.AfterFunc(time.Until(d.result.ExpiresAt), func() {
		subscriptionImportDiagnostics.Lock()
		defer subscriptionImportDiagnostics.Unlock()
		if subscriptionImportDiagnostics.items[id] == d {
			delete(subscriptionImportDiagnostics.items, id)
		}
	})
	return d.result, true, nil
}

func validImportDiagnosticID(id string) bool {
	return len(id) == 32
}

// Match after the usual public subscription token/expiry checks. Only a
// matching live receipt bypasses legacy IP geolocation; normal requests and
// requests carrying an unvalidated identifier keep the existing behavior.
func observeSubscriptionImport(c *gin.Context, subID int, client string) func() {
	id := c.Query("import_check")
	if !validImportDiagnosticID(id) {
		return func() {}
	}
	subscriptionImportDiagnostics.Lock()
	d := subscriptionImportDiagnostics.items[id]
	matched := d != nil && d.subID == subID && d.client == client && d.result.ExpiresAt.After(time.Now())
	subscriptionImportDiagnostics.Unlock()
	if !matched {
		return func() {}
	}
	c.Set(middlewares.SkipSubscriptionIPKey, true)
	// Do not let an intermediary satisfy a diagnostic fetch from its cache or
	// save the observed response under the temporary query string.
	c.Header("Cache-Control", "private, no-store")
	return func() {
		if !c.Writer.Written() {
			return
		}
		var status string
		switch c.Writer.Status() {
		case http.StatusOK:
			status = "served"
			if c.Writer.Header().Get("X-SubLinkX-Artifact") == "last-known-good" {
				status = "served_fallback"
			}
		case http.StatusUnprocessableEntity:
			status = "incompatible"
		default:
			status = "failed"
		}
		subscriptionImportDiagnostics.Lock()
		defer subscriptionImportDiagnostics.Unlock()
		if subscriptionImportDiagnostics.items[id] == d && d.result.ExpiresAt.After(time.Now()) {
			d.result.Status = status
		}
	}
}

func importDiagnosticUser(c *gin.Context) (*models.User, bool) {
	if c.GetString("authType") == "jwt" {
		if user, ok := currentUser(c); ok && !user.Disabled && !user.MustChangePassword {
			return user, true
		}
	}
	c.JSON(http.StatusUnauthorized, gin.H{"code": "40100", "msg": "请登录后诊断订阅"})
	return nil, false
}

func getImportDiagnosticSubscription(c *gin.Context, user *models.User, id int) (*models.Subcription, bool) {
	var sub models.Subcription
	query := models.DB.WithContext(c.Request.Context()).Select("subcriptions.id", "subcriptions.token", "subcriptions.expires_at")
	if !user.IsAdmin() {
		query = query.Joins("JOIN user_subscriptions ON user_subscriptions.subcription_id = subcriptions.id AND user_subscriptions.user_id = ?", user.ID)
	}
	if err := query.First(&sub, "subcriptions.id = ?", id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"code": "40400", "msg": "订阅不可用"})
		} else {
			c.JSON(http.StatusServiceUnavailable, gin.H{"code": "50300", "msg": "无法验证订阅权限"})
		}
		return nil, false
	}
	return &sub, true
}

func StartSubscriptionImportDiagnostic(c *gin.Context) {
	user, ok := importDiagnosticUser(c)
	if !ok {
		return
	}
	var req struct {
		SubscriptionID int    `json:"subscriptionId"`
		Client         string `json:"client"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1024)
	if err := c.ShouldBindJSON(&req); err != nil || req.SubscriptionID <= 0 || req.Client == "" || req.Client == "clash-proxies" || req.Client != normalizeClient(req.Client) {
		c.JSON(http.StatusBadRequest, gin.H{"code": "40000", "msg": "请先选择订阅和客户端"})
		return
	}
	sub, ok := getImportDiagnosticSubscription(c, user, req.SubscriptionID)
	if !ok {
		return
	}
	if sub.Token == "" || (sub.ExpiresAt != nil && !sub.ExpiresAt.After(time.Now())) {
		c.JSON(http.StatusConflict, gin.H{"code": "40900", "msg": "订阅未启用或已过期，无法开始诊断"})
		return
	}
	result, added, err := startImportDiagnostic(user.ID, sub.ID, req.Client)
	if err != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"code": "50300", "msg": "暂时无法开始诊断"})
		return
	}
	if !added {
		c.JSON(http.StatusTooManyRequests, gin.H{"code": "42900", "msg": "正在进行的诊断已满，请稍后重试"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": "00000", "data": result})
}

func SubscriptionImportDiagnosticStatus(c *gin.Context) {
	subscriptionImportDiagnosticControl(c, false)
}
func StopSubscriptionImportDiagnostic(c *gin.Context) { subscriptionImportDiagnosticControl(c, true) }

func subscriptionImportDiagnosticControl(c *gin.Context, stop bool) {
	user, ok := importDiagnosticUser(c)
	if !ok {
		return
	}
	subID, err := strconv.Atoi(c.Request.Header.Get("X-PPEELink-Subscription-ID"))
	id := c.Request.Header.Get(importDiagnosticHeader)
	if err != nil || subID <= 0 || !validImportDiagnosticID(id) {
		c.JSON(http.StatusBadRequest, gin.H{"code": "40000", "msg": "诊断参数无效"})
		return
	}
	if _, ok := getImportDiagnosticSubscription(c, user, subID); !ok {
		return
	}
	subscriptionImportDiagnostics.Lock()
	d := subscriptionImportDiagnostics.items[id]
	// A missing, expired, or other user's observation never exposes its state.
	result := importDiagnosticResult{Status: "unavailable"}
	if d != nil && d.userID == user.ID && d.subID == subID && d.result.ExpiresAt.After(time.Now()) {
		result = d.result
		if stop {
			d.timer.Stop()
			delete(subscriptionImportDiagnostics.items, id)
			result = importDiagnosticResult{Status: "unavailable"}
		}
	}
	subscriptionImportDiagnostics.Unlock()
	c.JSON(http.StatusOK, gin.H{"code": "00000", "data": result})
}
