package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"gorm.io/gorm"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"gopkg.in/yaml.v3"
	"ppeelink/models"
	"ppeelink/node"
)

func shaHex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// validateSubscriptionContent 对生成结果做结构校验，不通过时回退到上一次成功的版本。
func validateSubscriptionContent(client string, body []byte) error {
	if len(body) == 0 {
		return fmt.Errorf("订阅产物为空")
	}
	switch clientFormat(strings.ToLower(client)) {
	case "clash", "clash-proxies":
		var root map[string]any
		if err := yaml.Unmarshal(body, &root); err != nil {
			return fmt.Errorf("Clash YAML 无效: %w", err)
		}
		if len(root) == 0 {
			return fmt.Errorf("Clash YAML 为空")
		}
	case "surge", "loon":
		if !strings.Contains(string(body), "[") {
			return fmt.Errorf("配置缺少段落")
		}
	case "v2ray", "shadowrocket":
		decoded := node.Base64Decode(string(body))
		if decoded == "" || !strings.Contains(decoded, "://") {
			return fmt.Errorf("V2Ray 订阅未解析到节点")
		}
	case "singbox":
		var root map[string]any
		if err := json.Unmarshal(body, &root); err != nil {
			return fmt.Errorf("sing-box JSON 无效: %w", err)
		}
		if _, ok := root["outbounds"]; !ok {
			return fmt.Errorf("sing-box 配置缺少 outbounds")
		}
	case "qx":
		if !strings.Contains(string(body), "=") {
			return fmt.Errorf("Quantumult X 节点列表为空")
		}
	default:
		return fmt.Errorf("未知客户端 %s", client)
	}
	return nil
}

const artifactRetention = 5

// Fixed stripes bound lock memory. The expected pointer also guards against a
// late build replacing a newer version produced by another process.
var artifactPublishLocks [64]sync.Mutex

func pointerID(tx *gorm.DB, id int, client string) (uint, error) {
	var current uint
	e := tx.Model(&models.SubscriptionArtifactPointer{}).Where("subscription_id = ? AND client = ?", id, client).Select("last_known_good_artifact_id").Scan(&current).Error
	return current, e
}
func currentArtifact(tx *gorm.DB, id int, client string, pointer uint, withBody bool) (models.SubscriptionArtifact, error) {
	var a models.SubscriptionArtifact
	q := tx.Where("subscription_id = ? AND client = ? AND id = ?", id, client, pointer)
	if !withBody {
		q = q.Omit("content")
	}
	e := q.First(&a).Error
	return a, e
}
func saveArtifact(tx *gorm.DB, id int, client string, expected uint, body []byte, p preparedOutput) error {
	cur, e := pointerID(tx, id, client)
	if e != nil {
		return e
	}
	checksum := shaHex(body)
	if cur != 0 {
		a, e := currentArtifact(tx, id, client, cur, false)
		if e != nil {
			return e
		}
		if a.ContentChecksum == checksum && a.InputDigest == p.digest && a.ValidationStatus == "structure-valid" {
			return nil
		}
	}
	if expected != cur {
		return errDeliveryChanged
	}
	a := models.SubscriptionArtifact{SubscriptionID: id, Client: client, InputDigest: p.digest, ContentChecksum: checksum, TemplateChecksum: p.templateDigest, RulesChecksum: p.rulesDigest, ByteSize: len(body), ValidationStatus: "structure-valid", TestStatus: "not-run", Content: body}
	if e := tx.Create(&a).Error; e != nil {
		return e
	}
	if cur == 0 {
		ptr := models.SubscriptionArtifactPointer{SubscriptionID: id, Client: client, LastKnownGoodArtifactID: a.ID}
		if e := tx.Create(&ptr).Error; e != nil {
			return e
		}
	} else {
		q := tx.Model(&models.SubscriptionArtifactPointer{}).Where("subscription_id = ? AND client = ? AND last_known_good_artifact_id = ?", id, client, cur).Update("last_known_good_artifact_id", a.ID)
		if q.Error != nil {
			return q.Error
		}
		if q.RowsAffected != 1 {
			return errDeliveryChanged
		}
	}
	retained := tx.Model(&models.SubscriptionArtifact{}).Select("id").Where("subscription_id = ? AND client = ?", id, client).Order("id DESC").Limit(artifactRetention)
	return tx.Where("subscription_id = ? AND client = ? AND id NOT IN (?)", id, client, retained).Delete(&models.SubscriptionArtifact{}).Error
}

// Never replay an unknown scope or dynamic upstream; compatibility and byte
// identity must match, and an older pointer is not a manual rollback target.
func recoverArtifactFor(tx *gorm.DB, id int, key string, expected uint, p preparedOutput, app bool) ([]byte, error) {
	if !p.canReplay || app || p.digest == "" || expected == 0 {
		return nil, errDeliveryChanged
	}
	cur, e := pointerID(tx, id, key)
	if e != nil {
		return nil, e
	}
	if cur != expected {
		return nil, errDeliveryChanged
	}
	a, e := currentArtifact(tx, id, key, cur, true)
	if e != nil {
		return nil, e
	}
	if a.ValidationStatus != "structure-valid" || a.InputDigest != p.digest || len(a.Content) == 0 || shaHex(a.Content) != a.ContentChecksum {
		return nil, errDeliveryChanged
	}
	return a.Content, nil
}

// shouldApplyAppRules 判断当前订阅请求是否应注入桌面/Android 应用进程规则。
// iOS 客户端（Loon / Shadowrocket / Surge / Stash / Egern / Quantumult X 以及带 iOS UA 的 Clash/sing-box）
// 与纯节点格式（v2ray / clash-proxies）不支持进程级分流，自动跳过应用规则以保证正常导入。
func shouldApplyAppRules(client, userAgent string) bool {
	c := strings.ToLower(strings.TrimSpace(client))
	if c != "clash" && c != "singbox" {
		return false
	}
	ua := strings.ToLower(strings.TrimSpace(userAgent))
	for _, iosHint := range []string{
		"iphone", "ipad", "ipod", "ios",
		"shadowrocket", "loon", "stash", "egern",
		"surge", "quantumult", "sfi/",
	} {
		if strings.Contains(ua, iosHint) {
			return false
		}
	}
	return true
}

// Helper for local previews/tests; public requests additionally recheck policy before delivery.
func buildSubscriptionOutput(sub models.Subcription, client, base string) ([]byte, error) {
	var state deliveryState
	err := models.DB.Transaction(func(tx *gorm.DB) error { var e error; state, e = readDeliveryState(tx, sub); return e })
	if err != nil {
		return nil, err
	}
	app := client == "clash" || client == "singbox"
	p, err := prepareOutput(context.Background(), state, client, base, state.sub.Pipeline, app)
	if err != nil {
		return nil, err
	}
	return p.render(state.sub, client, base, app)
}

var clientFileExt = map[string]string{
	"clash": "yaml", "clash-proxies": "yaml", "surge": "conf", "loon": "conf",
	"v2ray": "txt", "shadowrocket": "txt", "singbox": "json", "qx": "conf",
}

func serveSubscriptionClient(c *gin.Context, sub models.Subcription, client string) {
	client = strings.ToLower(client)
	ctx, cancel := context.WithTimeout(c.Request.Context(), 30*time.Second)
	defer cancel()
	var state deliveryState
	var expected uint
	var key string
	var app bool
	err := models.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var e error
		state, e = readDeliveryState(tx, sub)
		if e != nil {
			return e
		}
		var cfg node.SqlConfig
		if e = json.Unmarshal([]byte(state.sub.Config), &cfg); e != nil {
			return e
		}
		key = client
		app = len(cfg.AppRules) > 0 && shouldApplyAppRules(client, c.Request.UserAgent())
		if len(cfg.AppRules) > 0 && !app {
			c.Header("X-PPEELink-AppRules", "skipped")
			if client == "clash" || client == "singbox" {
				key += "-noapp"
			}
		}
		expected, e = pointerID(tx, sub.ID, key)
		return e
	})
	if err != nil {
		c.String(502, "无法确认当前订阅下发范围")
		return
	}
	base := baseURL(c)
	// Only configured policy is authoritative: caller query strings must not
	// replace a saved exclusion/maximum. Produce the same profile as the UI link.
	prepared, err := prepareOutput(ctx, state, client, base, state.sub.Pipeline, app)
	if errors.Is(err, node.ErrNoCompatibleNodes) {
		c.String(422, err.Error())
		return
	}
	if err != nil {
		c.String(502, "无法确认订阅输入，已保留客户端上一版本")
		return
	}
	body, renderErr := prepared.render(state.sub, client, base, app)
	if errors.Is(renderErr, node.ErrNoCompatibleNodes) {
		c.String(422, renderErr.Error())
		return
	}
	replay := false
	lock := &artifactPublishLocks[uint(sub.ID)%uint(len(artifactPublishLocks))]
	lock.Lock()
	err = models.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		current, e := readDeliveryState(tx, sub)
		if e != nil {
			return e
		}
		if current.digest != state.digest {
			return errDeliveryChanged
		}
		if prepared.localFile != "" {
			data, e := node.SubscriptionTemplate(ctx, "", prepared.localFile)
			if e != nil || shaHex(data) != prepared.templateDigest {
				return errDeliveryChanged
			}
		}
		if renderErr == nil {
			return saveArtifact(tx, sub.ID, key, expected, body, prepared)
		}
		old, e := recoverArtifactFor(tx, sub.ID, key, expected, prepared, app)
		if e != nil {
			return e
		}
		body = old
		replay = true
		return nil
	})
	lock.Unlock()
	if err != nil {
		if errors.Is(err, errDeliveryChanged) {
			c.String(409, "订阅已变化，请重新拉取")
		} else {
			c.String(502, "订阅生成失败，未下发旧配置")
		}
		return
	}
	if replay {
		c.Header("X-SubLinkX-Artifact", "last-known-good")
	}
	sub = state.sub
	if info := subscriptionUserinfo(sub); info != "" {
		c.Header("Subscription-Userinfo", info)
	}
	c.Header("Profile-Update-Interval", "24")
	contentType := "text/plain; charset=utf-8"
	if client == "singbox" {
		contentType = "application/json; charset=utf-8"
	}
	filename := sub.Name + "." + clientFileExt[clientFormat(client)]
	c.Header("Content-Disposition", "inline; filename*=utf-8''"+url.QueryEscape(filename))
	c.Data(200, contentType, body)
}
