package middlewares

import (
	"errors"
	"log"
	"net/http"
	"ppeelink/models"
	"strings"
	"sync"
	"time"

	"github.com/dgrijalva/jwt-go"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// Secret 在配置初始化完成后由 InitSecret 加载，避免包初始化阶段读到空配置。
var Secret []byte

var tokenLastUsedWrite = struct {
	sync.Mutex
	items map[uint]time.Time
}{items: map[uint]time.Time{}}

func shouldTouchAPIToken(id uint, now time.Time) bool {
	tokenLastUsedWrite.Lock()
	defer tokenLastUsedWrite.Unlock()
	if last, ok := tokenLastUsedWrite.items[id]; ok && now.Sub(last) < time.Minute {
		return false
	}
	tokenLastUsedWrite.items[id] = now
	return true
}

// InitSecret 加载 JWT 密钥；密钥为空时终止启动，避免用空密钥签发/校验 token。
func InitSecret() {
	Secret = []byte(models.ReadConfig().JwtSecret)
	if len(Secret) == 0 {
		log.Fatal("JWT 密钥为空，已拒绝启动以避免空密钥 token 风险")
	}
}

// JwtClaims jwt声明
type JwtClaims struct {
	Username string `json:"username"`
	UserID   int    `json:"uid"`
	jwt.StandardClaims
}

// AuthorToken 验证token中间件
func AuthorToken(c *gin.Context) {
	if publicOrDeviceRoute(c.Request.Method, c.FullPath()) {
		c.Next()
		return
	}
	authorization := strings.TrimSpace(c.Request.Header.Get("Authorization"))
	if authorization == "" {
		c.JSON(400, gin.H{"msg": "请求未携带token"})
		c.Abort()
		return
	}
	credential := strings.TrimSpace(strings.TrimPrefix(authorization, "Bearer "))
	if credential == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"code": 401, "msg": "token为空"})
		c.Abort()
		return
	}
	if strings.Count(credential, ".") == 2 {
		claims, err := ParseToken(credential)
		if err != nil {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"code": 401, "msg": "登录态已失效，请重新登录"})
			return
		}
		var session models.PanelSession
		if err := models.DB.Where("digest = ? AND user_id = ? AND expires_at > ?", models.PanelSessionDigest(credential), claims.UserID, time.Now()).Take(&session).Error; err != nil {
			if !errors.Is(err, gorm.ErrRecordNotFound) {
				c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"code": 503, "msg": "无法验证登录会话"})
				return
			}
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"code": 401, "msg": "登录态已失效，请重新登录"})
			return
		}
		if !authorizeSessionUser(c, claims, &session) {
			c.Abort()
			return
		}
		c.Set("jwtSessionDigest", session.Digest)
		c.Next()
		return
	}
	var apiToken models.APIToken
	if err := models.DB.Where("token_hash = ? AND enabled = ?", models.HashAPIToken(credential), true).First(&apiToken).Error; err != nil {
		c.JSON(http.StatusUnauthorized, gin.H{"code": 401, "msg": "无效的 API Token"})
		c.Abort()
		return
	}
	if apiToken.ExpiresAt != nil && time.Now().After(*apiToken.ExpiresAt) {
		c.JSON(http.StatusUnauthorized, gin.H{"code": 401, "msg": "API Token 已过期"})
		c.Abort()
		return
	}
	required := requiredScope(c.Request.Method, c.FullPath())
	if required == "" || !apiToken.HasScope(required) {
		c.JSON(http.StatusForbidden, gin.H{"code": 403, "msg": "此 API Token 无权访问该接口"})
		c.Abort()
		return
	}
	now := time.Now()
	if shouldTouchAPIToken(apiToken.ID, now) {
		_ = models.DB.Model(&apiToken).Update("last_used_at", &now).Error
	}
	c.Set("username", "api-token:"+apiToken.Name)
	c.Set("authType", "api-token")
	c.Set("apiTokenId", apiToken.ID)
	c.Set("apiScopes", apiToken.Scopes)
	c.Next()
}

// 账户自身可用的接口：必须先改密码的账户、普通用户都只能访问这些。
func selfServiceRoute(method, path string) bool {
	switch method + " " + path {
	case "GET /api/v1/users/me", "POST /api/v1/users/update", "DELETE /api/v1/auth/logout",
		"GET /api/v1/menus/routes", "GET /api/v1/version":
		return true
	}
	return false
}

func authorizeSessionUser(c *gin.Context, claims *JwtClaims, session *models.PanelSession) bool {
	var user models.User
	if err := models.DB.First(&user, claims.UserID).Error; err != nil || user.Disabled ||
		user.Username != claims.Username || user.AuthEpoch != session.AuthEpoch {
		c.JSON(http.StatusUnauthorized, gin.H{"code": 401, "msg": "账户或登录状态已变更，请重新登录"})
		return false
	}
	return authorizeUser(c, &user)
}

// AuthorizeUser applies account-level permissions to an already verified username.
func AuthorizeUser(c *gin.Context, username string) bool {
	var user models.User
	if err := models.DB.Where("username = ?", username).First(&user).Error; err != nil || user.Disabled {
		c.JSON(http.StatusUnauthorized, gin.H{"code": 401, "msg": "账户不存在或已停用"})
		return false
	}
	return authorizeUser(c, &user)
}

func authorizeUser(c *gin.Context, user *models.User) bool {
	c.Set("username", user.Username)
	c.Set("userId", user.ID)
	c.Set("authType", "jwt")
	c.Set("isAdmin", user.IsAdmin())
	path := c.FullPath()
	if path == "" { // Also supports direct invocation by unit tests.
		path = c.Request.URL.Path
	}
	method := c.Request.Method
	self := selfServiceRoute(method, path)
	userAllowed := method == http.MethodGet && (path == "/api/v1/my/subscriptions" || path == "/api/v1/my/self-hosted")
	if path == "/api/v1/subcription/import-diagnostic" {
		// Each handler verifies the current subscription assignment and, when
		// reading/stopping, requires the logged-in creator of the receipt.
		userAllowed = method == http.MethodGet || method == http.MethodPost || method == http.MethodDelete
	}
	if user.MustChangePassword && !self {
		c.JSON(http.StatusForbidden, gin.H{"code": "40310", "msg": "请先修改默认密码"})
		return false
	}
	if !user.IsAdmin() && !self && !userAllowed {
		c.JSON(http.StatusForbidden, gin.H{"code": "40300", "msg": "没有权限访问"})
		return false
	}
	return true
}

// ParseToken 解析JWT
func ParseToken(tokenString string) (*JwtClaims, error) {
	if len(Secret) == 0 {
		return nil, errors.New("JWT 密钥未初始化")
	}
	// 只接受 HS256，避免算法混淆
	token, err := jwt.ParseWithClaims(tokenString, &JwtClaims{}, func(token *jwt.Token) (i interface{}, err error) {
		if token.Method != jwt.SigningMethodHS256 {
			return nil, errors.New("unexpected signing method")
		}
		return Secret, nil
	})
	if err != nil {
		return nil, err
	}
	if claims, ok := token.Claims.(*JwtClaims); ok && token.Valid &&
		claims.UserID > 0 && claims.Username != "" && claims.Subject == claims.Username &&
		claims.Id != "" && claims.ExpiresAt > 0 && claims.IssuedAt > 0 {
		return claims, nil
	}
	return nil, errors.New("invalid token")
}
