package api

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"ppeelink/models"
	"ppeelink/node"
	"ppeelink/xraycore"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// ---- 服务器 ----------------------------------------------------------------

type serverView struct {
	models.ProxyServer
	Inbounds  []models.ProxyInbound `json:"inbounds"`
	Online    bool                  `json:"online"`
	TodayUp   int64                 `json:"todayUp"`
	TodayDown int64                 `json:"todayDown"`
	Users     int                   `json:"users"`
	Quota     serverQuotaState      `json:"quota"`
	// AgentHash 用于校验程序完整性；展示版本使用实际上报的 AgentVersion。
	AgentHash          string                 `json:"agentHash"`
	LatestAgentVersion string                 `json:"latestAgentVersion,omitempty"`
	Unlock             *serverOpsUnlockReport `json:"unlock,omitempty"`
}

// ProxyServerList 服务器、入站与今日流量。agent 超过 3 分钟没回报视为离线。
func ProxyServerList(c *gin.Context) {
	var servers []models.ProxyServer
	if err := models.DB.Order("id asc").Find(&servers).Error; err != nil {
		c.JSON(500, gin.H{"code": "50000", "msg": "读取服务器失败"})
		return
	}
	latestVer := ""
	if m, err := readAgentRelease(); err == nil {
		latestVer = m.Version
	}
	day := time.Now().Format("2006-01-02")
	clashByServer, _ := loadClashSnapshotsByServerID()
	views := make([]serverView, 0, len(servers))
	for _, s := range servers {
		v := serverView{ProxyServer: s, Inbounds: []models.ProxyInbound{}, LatestAgentVersion: latestVer}
		if merged := buildMergedServerUnlockReport(&s, clashByServer); merged != nil {
			v.Unlock = merged
		}
		models.DB.Where("server_id = ?", s.ID).Order("id asc").Find(&v.Inbounds)
		v.Online = s.LastSeenAt != nil && time.Since(*s.LastSeenAt) < 3*time.Minute
		var sum struct{ Up, Down int64 }
		models.DB.Model(&models.ProxyTraffic{}).Select("COALESCE(SUM(up),0) AS up, COALESCE(SUM(down),0) AS down").
			Where("day = ? AND server_id = ?", day, s.ID).Scan(&sum)
		if models.DB.Migrator().HasTable(&models.AgentRelayDay{}) {
			var raw struct{ Up, Down int64 }
			models.DB.Model(&models.AgentRelayDay{}).Select("COALESCE(SUM(up),0) AS up, COALESCE(SUM(down),0) AS down").Where("server_id = ? AND day = ?", s.ID, day).Scan(&raw)
			sum.Up += raw.Up
			sum.Down += raw.Down
		}
		v.TodayUp, v.TodayDown = sum.Up, sum.Down
		var users int64
		models.DB.Model(&models.ProxyTraffic{}).Where("day = ? AND server_id = ?", day, s.ID).Distinct("user_id").Count(&users)
		v.Users = int(users)
		v.Quota = serverQuota(s, time.Now())
		var monitor models.Monitor
		if err := models.DB.Select("agent_hash").Where("proxy_server_id = ?", s.ID).First(&monitor).Error; err == nil {
			v.AgentHash = monitor.AgentHash
		}
		views = append(views, v)
	}
	c.JSON(200, gin.H{"code": "00000", "data": views, "msg": "自建服务器"})
}

type serverSaveRequest struct {
	ID         uint   `json:"id"`
	Name       string `json:"name"`
	Kind       string `json:"kind"`
	PublicHost string `json:"publicHost"`
	Enabled    bool   `json:"enabled"`
	// 月流量上限（GB，0 不限）与每月重置日（1-28）
	TrafficLimitGB        float64 `json:"trafficLimitGb"`
	ResetDay              int     `json:"resetDay"`
	MonitorEnabled        bool    `json:"monitorEnabled"`
	WebsiteTrafficEnabled bool    `json:"websiteTrafficEnabled"`
	AutoFirewall          bool    `json:"autoFirewall"`
	WarpEnabled           bool    `json:"warpEnabled"`
	WarpDomains           string  `json:"warpDomains"`
}

func validHost(host string) bool {
	if net.ParseIP(host) != nil {
		return true
	}
	if len(host) > 253 || !strings.Contains(host, ".") {
		return false
	}
	for _, r := range host {
		if !(r == '.' || r == '-' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}

func installCommand(c *gin.Context, token string) string {
	return fmt.Sprintf("curl -fsSL -H 'Authorization: Agent %s' %s/agent/install.sh | sh", token, baseURL(c))
}

// ProxyServerSave 新建或修改服务器。新建 agent 服务器时返回一次性的令牌与安装命令。
func ProxyServerSave(c *gin.Context) {
	var req serverSaveRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(400, gin.H{"code": "40000", "msg": "参数错误"})
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	req.PublicHost = strings.TrimSpace(req.PublicHost)
	if req.Name == "" || !validHost(req.PublicHost) {
		c.JSON(400, gin.H{"code": "40000", "msg": "请填写名称和节点对外的代理 IP 或域名"})
		return
	}
	if req.TrafficLimitGB < 0 || req.ResetDay < 0 || req.ResetDay > 28 {
		c.JSON(400, gin.H{"code": "40000", "msg": "月流量上限不能为负，重置日需在 1-28 之间"})
		return
	}
	if req.ResetDay == 0 {
		req.ResetDay = 1
	}
	limit := int64(req.TrafficLimitGB * (1 << 30))
	if req.ID != 0 {
		err := models.DB.Transaction(func(tx *gorm.DB) error {
			res := tx.Model(&models.ProxyServer{}).Where("id = ? AND removing = ?", req.ID, false).
				Updates(map[string]any{"name": req.Name, "public_host": req.PublicHost, "enabled": req.Enabled,
					"traffic_limit": limit, "reset_day": req.ResetDay, "monitor_enabled": req.MonitorEnabled,
					"website_traffic_enabled": req.WebsiteTrafficEnabled, "auto_firewall": req.AutoFirewall,
					"warp_enabled": req.WarpEnabled, "warp_domains": strings.TrimSpace(req.WarpDomains)})
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected == 0 {
				return gorm.ErrRecordNotFound
			}
			return tx.Model(&models.Monitor{}).Where("proxy_server_id = ?", req.ID).Update("enabled", req.MonitorEnabled).Error
		})
		if err != nil {
			if err == gorm.ErrRecordNotFound {
				c.JSON(404, gin.H{"code": "40400", "msg": "服务器不存在"})
			} else {
				c.JSON(500, gin.H{"code": "50000", "msg": "保存服务器配置失败"})
			}
			return
		}
		NotifyProxyChanged()
		c.JSON(200, gin.H{"code": "00000", "msg": "已保存"})
		return
	}
	if req.Kind == "" {
		req.Kind = models.ServerKindAgent
	}
	if req.Kind != models.ServerKindAgent {
		c.JSON(400, gin.H{"code": "40000", "msg": "现在只支持添加远程服务器；面板服务器已停用"})
		return
	}
	server := models.ProxyServer{Name: req.Name, Kind: req.Kind, PublicHost: req.PublicHost, Enabled: true,
		TrafficLimit: limit, ResetDay: req.ResetDay, MonitorEnabled: req.MonitorEnabled,
		WebsiteTrafficEnabled: req.WebsiteTrafficEnabled, AutoFirewall: req.AutoFirewall,
		WarpEnabled: req.WarpEnabled, WarpDomains: strings.TrimSpace(req.WarpDomains)}
	token := ""
	if req.Kind == models.ServerKindAgent {
		token = models.RandomHex(24)
		server.AgentToken = models.HashAgentToken(token)
	}
	if err := models.DB.Create(&server).Error; err != nil {
		c.JSON(500, gin.H{"code": "50000", "msg": "创建失败"})
		return
	}
	NotifyProxyChanged()
	data := gin.H{"id": server.ID}
	if token != "" {
		data["token"], data["install"] = token, installCommand(c, token)
	}
	c.JSON(200, gin.H{"code": "00000", "data": data, "msg": "已创建"})
}

// ProxyServerResetToken 重置 agent 令牌（旧 agent 立即失效），返回新的安装命令。
func ProxyServerResetToken(c *gin.Context) {
	id, _ := strconv.Atoi(c.Query("id"))
	token := models.RandomHex(24)
	if err := resetServerAgentToken(uint(id), models.HashAgentToken(token)); err != nil {
		c.JSON(404, gin.H{"code": "40400", "msg": "agent 服务器不存在"})
		return
	}
	c.JSON(200, gin.H{"code": "00000", "data": gin.H{"token": token, "install": installCommand(c, token)}, "msg": "令牌已重置"})
}

// agentUninstallCommand agent 离线时在服务器上手动执行的卸载命令。
const agentUninstallCommand = "systemctl disable --now ppeelink-agent ppeelink-xray; " +
	"rm -rf /etc/systemd/system/ppeelink-agent.service /etc/systemd/system/ppeelink-xray.service " +
	"/etc/ppeelink-agent /var/lib/ppeelink-agent /usr/local/bin/ppeelink-agent; systemctl daemon-reload"

// ProxyServerUpdateAgent 面板主动请求 agent 自更新；cancel=1 可撤销尚未执行的请求。
func ProxyServerUpdateAgent(c *gin.Context) {
	id, _ := strconv.Atoi(c.Query("id"))
	var server models.ProxyServer
	if err := models.DB.First(&server, id).Error; err != nil {
		c.JSON(404, gin.H{"code": "40400", "msg": "服务器不存在"})
		return
	}
	if server.Kind != models.ServerKindAgent {
		c.JSON(400, gin.H{"code": "40000", "msg": "只有远程 agent 服务器支持主动更新"})
		return
	}
	requested := c.Query("cancel") != "1"
	if requested {
		if server.AllowAutoUpdate != nil && !*server.AllowAutoUpdate {
			c.JSON(403, gin.H{"code": "40300", "msg": "该服务器已关闭远程自更新权限"})
			return
		}
		if _, err := loadAgentArtifact(server.Arch); err != nil {
			c.JSON(503, gin.H{"code": "50300", "msg": err.Error()})
			return
		}
	}
	if err := models.DB.Model(&server).Update("agent_update_requested", requested).Error; err != nil {
		c.JSON(500, gin.H{"code": "50000", "msg": "更新请求保存失败"})
		return
	}
	msg := "已下发更新请求，agent 下次拉取配置时自动替换并重启"
	if !requested {
		msg = "已撤销更新请求"
	}
	c.JSON(200, gin.H{"code": "00000", "data": gin.H{"requested": requested}, "msg": msg})
}

// ProxyServerDelete 删除服务器并清理机器上的 xray。
//   - 面板服务器：立即停止并卸载本机 xray。
//   - 远程服务器：标记为卸载中，agent 下一轮拉取时卸载 xray 和自身，回报后删除记录。
//     agent 从未连上或 force=1 时直接删除记录，并返回手动卸载命令。
func ProxyServerDelete(c *gin.Context) {
	id, _ := strconv.Atoi(c.Query("id"))
	force := c.Query("force") == "1"
	var s models.ProxyServer
	if err := models.DB.First(&s, id).Error; err != nil {
		c.JSON(404, gin.H{"code": "40400", "msg": "服务器不存在"})
		return
	}
	if err := deleteServerAgentRelays(s.ID); err != nil {
		c.JSON(500, gin.H{"code": "50000", "msg": "清理中转线路失败，服务器尚未删除"})
		return
	}
	models.DB.Where("server_id = ?", s.ID).Delete(&models.ProxyInbound{})
	// 先停用让同步清空节点
	models.DB.Model(&s).Update("enabled", false)
	_ = SyncSelfHostedNodes()

	if s.Kind == models.ServerKindAgent && !force && s.LastSeenAt != nil {
		models.DB.Model(&s).Update("removing", true)
		c.JSON(200, gin.H{"code": "00000", "data": gin.H{"pending": true},
			"msg": "已通知 agent 卸载，一分钟内完成后自动移除"})
		return
	}
	purgeProxyServer(s)
	if s.Kind == models.ServerKindLocal {
		if err := UninstallLocalProxy(); err != nil {
			c.JSON(200, gin.H{"code": "00000", "msg": "已删除，但卸载 xray 失败: " + err.Error()})
			return
		}
		c.JSON(200, gin.H{"code": "00000", "msg": "已删除，并卸载了面板服务器上的 xray"})
		return
	}
	c.JSON(200, gin.H{"code": "00000", "data": gin.H{"uninstall": agentUninstallCommand},
		"msg": "已删除；请在服务器上执行卸载命令"})
}

// purgeProxyServer 删除服务器记录与入站（流量历史保留）。
func purgeProxyServer(s models.ProxyServer) {
	models.DB.Where("server_id = ?", s.ID).Delete(&models.ProxyInbound{})
	var monitor models.Monitor
	if models.DB.Where("proxy_server_id = ?", s.ID).First(&monitor).Error == nil {
		models.DB.Where("monitor_id = ?", monitor.ID).Delete(&models.MonitorMetric{})
		models.DB.Delete(&monitor)
	}
	models.DB.Delete(&models.ProxyServer{}, s.ID)
	NotifyProxyChanged()
}

// ---- 入站 ------------------------------------------------------------------

type inboundSaveRequest struct {
	Listen      string  `json:"listen"`
	Fingerprint string  `json:"fingerprint"`
	SpiderX     string  `json:"spiderX"`
	PrivateKey  string  `json:"privateKey"`
	ShortID     *string `json:"shortId"`

	DomainRoutes  []models.DomainRoute `json:"domainRoutes"`
	TLSMode       string               `json:"tlsMode"`
	EgressNodeID  int                  `json:"egressNodeId"`
	TLSCertFile   string               `json:"tlsCertFile"`
	TLSKeyFile    string               `json:"tlsKeyFile"`
	ID            uint                 `json:"id"`
	ServerID      uint                 `json:"serverId"`
	Remark        string               `json:"remark"`
	Template      string               `json:"template"`
	Port          int                  `json:"port"`
	PortHopping   string               `json:"portHopping"`
	Target        string               `json:"target"`
	SNI           string               `json:"sni"`
	Path          string               `json:"path"`
	Host          string               `json:"host"`
	Method        string               `json:"method"`
	Enabled       bool                 `json:"enabled"`
	RegenerateKey bool                 `json:"regenerateKey"`
}

// ProxyInboundSave 新建或修改入站；新建时自动生成 Reality 密钥与 shortId 或 SS-2022 密钥。
func ProxyInboundSave(c *gin.Context) {
	var req inboundSaveRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(400, gin.H{"code": "40000", "msg": "参数错误"})
		return
	}
	if !xraycore.IsValidTemplate(req.Template) {
		c.JSON(400, gin.H{"code": "40000", "msg": "未知的入站模板"})
		return
	}
	if req.Port < 1024 || req.Port > 65535 || req.Port == xrayAPIPort {
		c.JSON(400, gin.H{"code": "40000", "msg": "端口需在 1024 到 65535 之间"})
		return
	}
	req.PortHopping = strings.TrimSpace(req.PortHopping)
	if req.PortHopping != "" {
		if req.Template != xraycore.TemplateHysteria2 {
			req.PortHopping = ""
		} else {
			parts := strings.Split(req.PortHopping, "-")
			if len(parts) != 2 {
				c.JSON(400, gin.H{"code": "40000", "msg": "端口跳跃格式需为 起始-结束，例如 30000-40000"})
				return
			}
			sPort, e1 := strconv.Atoi(strings.TrimSpace(parts[0]))
			ePort, e2 := strconv.Atoi(strings.TrimSpace(parts[1]))
			if e1 != nil || e2 != nil || sPort < 1024 || ePort > 65535 || sPort >= ePort {
				c.JSON(400, gin.H{"code": "40000", "msg": "端口跳跃范围无效，需满足 1024 <= 起始 < 结束 <= 65535"})
				return
			}
			req.PortHopping = fmt.Sprintf("%d-%d", sPort, ePort)
		}
	}
	usesReality := xraycore.TemplateUsesReality(req.Template)
	usesTLS := xraycore.TemplateUsesTLS(req.Template)
	if usesReality {
		if _, _, err := net.SplitHostPort(req.Target); err != nil {
			c.JSON(400, gin.H{"code": "40000", "msg": "伪装目标需为 域名:端口，如 www.amd.com:443"})
			return
		}
		if strings.TrimSpace(req.SNI) == "" {
			req.SNI, _, _ = net.SplitHostPort(req.Target)
		}
	}
	if req.Template == xraycore.TemplateXHTTPReality && !strings.HasPrefix(req.Path, "/") {
		req.Path = "/" + models.RandomHex(6)
	}
	if (req.Template == xraycore.TemplateVLESSWSTLS || req.Template == xraycore.TemplateVMessWSTLS) && !strings.HasPrefix(req.Path, "/") {
		if req.Template == xraycore.TemplateVMessWSTLS {
			req.Path = "/vmess"
		} else {
			req.Path = "/ws"
		}
	}
	if req.Template == xraycore.TemplateGRPCReality && strings.TrimSpace(req.Path) == "" {
		req.Path = "grpc"
	}
	if req.Template == xraycore.TemplateSS2022 {
		req.Method = xraycore.NormalizeSS2022Method(req.Method)
	}
	var server models.ProxyServer
	if err := models.DB.First(&server, req.ServerID).Error; err != nil {
		c.JSON(404, gin.H{"code": "40400", "msg": "服务器不存在"})
		return
	}
	relayMutationMu.Lock()
	defer relayMutationMu.Unlock()
	if err := relayPortConflict(req.ServerID, req.Port, 0, req.ID); err != nil {
		c.JSON(400, gin.H{"code": "40000", "msg": err.Error()})
		return
	}
	var clash int64
	models.DB.Model(&models.ProxyInbound{}).Where("server_id = ? AND port = ? AND id <> ?", req.ServerID, req.Port, req.ID).Count(&clash)
	if clash > 0 {
		c.JSON(400, gin.H{"code": "40000", "msg": "该端口已被本服务器的其他入站使用"})
		return
	}
	in := models.ProxyInbound{}
	if req.ID != 0 {
		if err := models.DB.First(&in, req.ID).Error; err != nil {
			c.JSON(404, gin.H{"code": "40400", "msg": "入站不存在"})
			return
		}
	}
	if req.TLSMode != "" && req.TLSMode != "manual" && req.TLSMode != "auto" && req.TLSMode != "self-signed" {
		c.JSON(400, gin.H{"code": "40000", "msg": "证书模式无效"})
		return
	}
	if req.TLSMode == "auto" || req.TLSMode == "self-signed" {
		if !usesTLS || (req.TLSMode == "auto" && net.ParseIP(strings.Trim(server.PublicHost, "[]")) == nil) {
			c.JSON(400, gin.H{"code": "40000", "msg": "无域名自动证书需选择 TLS 类协议（如 Hysteria2 / WS TLS / Trojan TLS），指纹模式需将服务器地址填写为 IP"})
			return
		}
		if server.Kind == models.ServerKindAgent && server.ProxyFeatures < 2 {
			c.JSON(400, gin.H{"code": "40000", "msg": "请先升级 Agent 以支持自动证书"})
			return
		}
		if in.TLSAutoID == "" || in.ServerID != req.ServerID {
			in.TLSAutoID = models.RandomHex(16)
			in.TLSCertificate = ""
			in.TLSFingerprint = ""
		}
		req.SNI = xraycore.AutoTLSServerName
		req.TLSCertFile = ""
		req.TLSKeyFile = ""
	} else {
		in.TLSAutoID = ""
		in.TLSCertificate = ""
		in.TLSFingerprint = ""
	}
	in.TLSMode = req.TLSMode
	if usesTLS && req.TLSMode != "auto" && req.TLSMode != "self-signed" {
		if err := xraycore.ValidateHysteriaTLS(strings.TrimSpace(req.SNI), req.TLSCertFile, req.TLSKeyFile); err != nil {
			c.JSON(400, gin.H{"code": "40000", "msg": err.Error()})
			return
		}
	}
	if req.EgressNodeID < 0 {
		c.JSON(400, gin.H{"code": "40000", "msg": "出口节点无效"})
		return
	}
	req.Remark = strings.TrimSpace(req.Remark)
	if req.EgressNodeID > 0 {
		if req.Remark == "" || len([]rune(req.Remark)) > 80 || strings.ContainsAny(req.Remark, "\r\n") {
			c.JSON(400, gin.H{"code": "40000", "msg": "请填写 1–80 字的网关节点名称"})
			return
		}
		var names int64
		if err := models.DB.Model(&models.ProxyInbound{}).Where("egress_node_id > 0 AND remark = ? AND id <> ?", req.Remark, req.ID).Count(&names).Error; err != nil {
			c.JSON(500, gin.H{"code": "50000", "msg": "检查节点名称失败"})
			return
		}
		if names > 0 {
			c.JSON(400, gin.H{"code": "40000", "msg": "已有同名网关，请填写不同的节点名称"})
			return
		}
	}
	if (req.EgressNodeID > 0 || req.Template == xraycore.TemplateHysteria2) && server.Kind == models.ServerKindAgent && server.ProxyFeatures < 1 {
		c.JSON(400, gin.H{"code": "40000", "msg": "请先升级此服务器 Agent，再配置新增代理功能"})
		return
	}
	if len(req.DomainRoutes) > 0 && server.Kind == models.ServerKindAgent && server.ProxyFeatures < 3 {
		c.JSON(400, gin.H{"code": "40000", "msg": "请先升级 Agent 以支持网站分流"})
		return
	}
	if needsCategoryCapability(req.DomainRoutes) && server.Kind == models.ServerKindAgent && server.ProxyFeatures < 4 {
		c.JSON(400, gin.H{"code": "40000", "msg": "请先升级 Agent 以支持网站分类"})
		return
	}
	domainRoutes, routeErr := normalizeInboundDomainRoutes(req.DomainRoutes)
	if routeErr != nil {
		c.JSON(400, gin.H{"code": "40000", "msg": routeErr.Error()})
		return
	}
	listen, listenErr := xraycore.NormalizeListen(req.Listen)
	if listenErr != nil {
		c.JSON(400, gin.H{"code": "40000", "msg": listenErr.Error()})
		return
	}
	in.Listen = listen
	if server.Kind == models.ServerKindAgent && server.ProxyFeatures < 6 && (req.TLSMode == "self-signed" || req.PrivateKey != "" || req.Fingerprint != "" || req.SpiderX != "" || req.ShortID != nil || req.Listen != "") {
		c.JSON(400, gin.H{"code": "40000", "msg": "请先升级 Agent 至1.12，以使用 x-ui 部署配置"})
		return
	}
	if usesReality {
		if req.PrivateKey != "" && req.RegenerateKey {
			c.JSON(400, gin.H{"code": "40000", "msg": "导入私钥与重新生成密钥不能同时选择"})
			return
		}
		if req.PrivateKey != "" {
			pub, keyErr := xraycore.PublicKeyFor(strings.TrimSpace(req.PrivateKey))
			if keyErr != nil {
				c.JSON(400, gin.H{"code": "40000", "msg": "x-ui Reality 私钥格式无效"})
				return
			}
			in.PrivateKey = strings.TrimSpace(req.PrivateKey)
			in.PublicKey = pub
		}
		sid := in.ShortID
		if req.ShortID != nil {
			sid = *req.ShortID
		}
		target, sni, shortID, normalizeErr := xraycore.NormalizeReality(req.Target, req.SNI, sid)
		if normalizeErr != nil {
			c.JSON(400, gin.H{"code": "40000", "msg": normalizeErr.Error()})
			return
		}
		if xraycore.IsCloudflareTarget(target, sni, 2*time.Second) {
			c.JSON(400, gin.H{"code": "40000", "msg": "已排除使用 Cloudflare CDN 的伪装目标（存在被用于攻击的风险），请更换非 CF 站点（如 www.amd.com）"})
			return
		}
		req.Target, req.SNI = target, sni
		if req.ShortID != nil {
			in.ShortID = shortID
		}
		fp := strings.TrimSpace(req.Fingerprint)
		if fp == "" {
			fp = in.Fingerprint
		}
		if fp == "" {
			fp = "chrome"
		}
		switch fp {
		case "chrome", "firefox", "safari", "ios", "android", "edge", "random", "randomized":
		default:
			c.JSON(400, gin.H{"code": "40000", "msg": "客户端指纹不受支持"})
			return
		}
		spider := strings.TrimSpace(req.SpiderX)
		if spider == "" {
			spider = in.SpiderX
		}
		if spider == "" {
			spider = "/"
		}
		if len(spider) > 512 || !strings.HasPrefix(spider, "/") || strings.ContainsAny(spider, "\r\n") {
			c.JSON(400, gin.H{"code": "40000", "msg": "SpiderX 需为 / 开头的路径"})
			return
		}
		in.Fingerprint, in.SpiderX = fp, spider
	}
	in.DomainRoutes = domainRoutes
	in.EgressNodeID = req.EgressNodeID
	in.TLSCertFile, in.TLSKeyFile = req.TLSCertFile, req.TLSKeyFile
	in.ServerID, in.Remark, in.Template, in.Port, in.PortHopping = req.ServerID, strings.TrimSpace(req.Remark), req.Template, req.Port, req.PortHopping
	in.Target, in.SNI, in.Path, in.Host, in.Method, in.Enabled = req.Target, strings.TrimSpace(req.SNI), req.Path, strings.TrimSpace(req.Host), req.Method, req.Enabled
	if usesReality && (in.PrivateKey == "" || req.RegenerateKey) {
		priv, pub, err := xraycore.GenerateRealityKeys()
		if err != nil {
			c.JSON(500, gin.H{"code": "50000", "msg": "生成密钥失败"})
			return
		}
		in.PrivateKey, in.PublicKey = priv, pub
		if req.ShortID == nil {
			in.ShortID = models.RandomHex(4)
		}
	}
	if in.Template == xraycore.TemplateSS2022 && (in.PrivateKey == "" || req.RegenerateKey) {
		in.PrivateKey = xraycore.GenerateSS2022Key(in.Method)
		in.PublicKey = ""
	}
	egress, routes, err := resolveInboundRoutes(in, server)
	if err == nil {
		err = requireGatewayCapability(egress, routes, server)
	}
	if err == nil {
		err = validateManagedForwardGraph(nil, &in)
	}
	if err != nil {
		c.JSON(400, gin.H{"code": "40000", "msg": err.Error()})
		return
	}
	if err := models.DB.Save(&in).Error; err != nil {
		c.JSON(500, gin.H{"code": "50000", "msg": "保存失败"})
		return
	}
	NotifyProxyChanged()
	c.JSON(200, gin.H{"code": "00000", "data": in, "msg": "已保存，服务器将在一分钟内应用"})
}

func ProxyInboundDelete(c *gin.Context) {
	id, _ := strconv.Atoi(c.Query("id"))
	if err := models.DB.Delete(&models.ProxyInbound{}, id).Error; err != nil {
		c.JSON(500, gin.H{"code": "50000", "msg": "删除失败"})
		return
	}
	NotifyProxyChanged()
	c.JSON(200, gin.H{"code": "00000", "msg": "已删除"})
}

// ProxyCheckTarget 从面板所在机器检测伪装目标是否支持 TLS 1.3 与 h2。
func ProxyCheckTarget(c *gin.Context) {
	var req struct {
		Target string `json:"target"`
		SNI    string `json:"sni"`
	}
	_ = c.ShouldBindJSON(&req)
	c.JSON(200, gin.H{"code": "00000", "data": xraycore.CheckRealityTarget(req.Target, req.SNI, 6*time.Second), "msg": "检测完成"})
}

// ---- 账户配额 ---------------------------------------------------------------

type accountView struct {
	models.ProxyAccount
	Username   string `json:"username"`
	Nickname   string `json:"nickname"`
	TodayBytes int64  `json:"todayBytes"`
	Active     bool   `json:"active"`
}

// ProxyAccountList 所有账户的自建节点权限、配额与用量（未开通的也列出，便于开通）。
func ProxyAccountList(c *gin.Context) {
	var users []models.User
	models.DB.Order("id asc").Find(&users)
	day := time.Now().Format("2006-01-02")
	now := time.Now()
	list := make([]accountView, 0, len(users))
	for _, u := range users {
		var acc models.ProxyAccount
		if models.DB.Where("user_id = ?", u.ID).First(&acc).Error != nil {
			acc = models.ProxyAccount{UserID: u.ID}
		}
		var today struct{ Total int64 }
		models.DB.Model(&models.ProxyTraffic{}).Select("COALESCE(SUM(up+down),0) AS total").
			Where("day = ? AND user_id = ?", day, u.ID).Scan(&today)
		list = append(list, accountView{ProxyAccount: acc, Username: u.Username, Nickname: u.Nickname,
			TodayBytes: today.Total, Active: !u.Disabled && acc.Active(now)})
	}
	c.JSON(200, gin.H{"code": "00000", "data": list, "msg": "自建节点账户"})
}

type accountSaveRequest struct {
	UserID       int        `json:"userId"`
	Enabled      bool       `json:"enabled"`
	TrafficLimit int64      `json:"trafficLimit"`
	ResetDay     int        `json:"resetDay"`
	ExpireAt     *time.Time `json:"expireAt"`
	DeviceLimit  int        `json:"deviceLimit"`
	ResetUsage   bool       `json:"resetUsage"`
	Regenerate   bool       `json:"regenerate"`
	Unblock      bool       `json:"unblock"`
}

// ProxyAccountSave 开通 / 停用、设置配额；可清零用量、解除临时封禁或更换凭据。
func ProxyAccountSave(c *gin.Context) {
	var req accountSaveRequest
	if err := c.ShouldBindJSON(&req); err != nil || req.UserID <= 0 {
		c.JSON(400, gin.H{"code": "40000", "msg": "参数错误"})
		return
	}
	if req.TrafficLimit < 0 || req.DeviceLimit < 0 || req.ResetDay < 0 || req.ResetDay > 28 {
		c.JSON(400, gin.H{"code": "40000", "msg": "配额参数无效（清零日为 1 到 28）"})
		return
	}
	var user models.User
	if err := models.DB.First(&user, req.UserID).Error; err != nil {
		c.JSON(404, gin.H{"code": "40400", "msg": "用户不存在"})
		return
	}
	acc, err := models.EnsureProxyAccount(models.DB, req.UserID)
	if err != nil {
		c.JSON(500, gin.H{"code": "50000", "msg": "读取账户失败"})
		return
	}
	updates := map[string]any{
		"enabled": req.Enabled, "traffic_limit": req.TrafficLimit, "reset_day": req.ResetDay,
		"expire_at": req.ExpireAt, "device_limit": req.DeviceLimit,
	}
	if req.ResetUsage {
		updates["traffic_used"] = 0
		updates["last_reset_at"] = time.Now()
	}
	if req.Unblock {
		updates["blocked_until"] = nil
		updates["blocked_reason"] = ""
	}
	if req.Regenerate {
		updates["uuid"] = models.NewUUIDv4()
		updates["sub_token"] = models.RandomHex(16)
	}
	if err := models.DB.Model(&models.ProxyAccount{}).Where("user_id = ?", acc.UserID).Updates(updates).Error; err != nil {
		c.JSON(500, gin.H{"code": "50000", "msg": "保存失败"})
		return
	}
	NotifyProxyChanged()
	c.JSON(200, gin.H{"code": "00000", "msg": "已保存"})
}

// ProxyTrafficDaily 最近 N 天的每日总流量（按服务器汇总）。
func ProxyTrafficDaily(c *gin.Context) {
	days, _ := strconv.Atoi(c.DefaultQuery("days", "30"))
	if days <= 0 || days > 180 {
		days = 30
	}
	since := time.Now().AddDate(0, 0, -days+1).Format("2006-01-02")
	var rows []struct {
		Day      string `json:"day"`
		ServerID uint   `json:"serverId"`
		Up       int64  `json:"up"`
		Down     int64  `json:"down"`
	}
	models.DB.Model(&models.ProxyTraffic{}).Select("day, server_id, SUM(up) AS up, SUM(down) AS down").
		Where("day >= ?", since).Group("day, server_id").Order("day asc").Scan(&rows)
	c.JSON(200, gin.H{"code": "00000", "data": rows, "msg": "每日流量"})
}

// ---- agent 接口（令牌认证，不走 JWT） -----------------------------------------

func agentServer(c *gin.Context) (*models.ProxyServer, bool) {
	auth := strings.TrimSpace(c.GetHeader("Authorization"))
	var token string
	switch {
	case strings.HasPrefix(auth, "Agent "):
		token = strings.TrimSpace(strings.TrimPrefix(auth, "Agent "))
	case strings.HasPrefix(auth, "Bearer "):
		token = strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
	}
	if token == "" {
		c.JSON(401, gin.H{"code": "40100", "msg": "缺少 agent 令牌"})
		return nil, false
	}
	var s models.ProxyServer
	if err := models.DB.Where("agent_token = ? AND kind = ?", models.HashAgentToken(token), models.ServerKindAgent).Limit(1).Find(&s).Error; err != nil || s.ID == 0 {
		if monitorServer, monitorErr := monitorAgent(token); monitorErr == nil {
			return monitorServer, true
		}
		c.JSON(401, gin.H{"code": "40100", "msg": "agent 令牌无效"})
		return nil, false
	}
	return &s, true
}

func AgentSpec(c *gin.Context) {
	s, ok := agentServer(c)
	if !ok {
		return
	}
	selected := *s
	if arch := c.Query("arch"); arch != "" {
		switch arch {
		case "amd64", "arm64", "arm":
			selected.Arch = arch
		default:
			c.JSON(400, gin.H{"code": "40000", "msg": "不支持的 Agent 架构"})
			return
		}
	}
	spec, err := BuildServerSpec(selected)
	if err != nil {
		c.JSON(500, gin.H{"code": "50000", "msg": "生成配置失败"})
		return
	}
	c.JSON(200, gin.H{"code": "00000", "data": spec, "msg": "ok"})
}

func AgentReport(c *gin.Context) {
	s, ok := agentServer(c)
	if !ok {
		return
	}
	var report xraycore.Report
	if err := c.ShouldBindJSON(&report); err != nil {
		c.JSON(400, gin.H{"code": "40000", "msg": "回报格式错误"})
		return
	}
	if err := ApplyServerReport(*s, report); err != nil {
		c.JSON(500, gin.H{"code": "50000", "msg": "记录失败"})
		return
	}
	if s.Removing && report.Uninstalled {
		purgeProxyServer(*s)
	}
	c.JSON(200, gin.H{"code": "00000", "msg": "ok"})
}

// AgentInstallScript 生成安装脚本：下载与面板同版本的程序，以 systemd 运行 agent。
// 令牌放在 EnvironmentFile（600 权限）里，不出现在进程参数中。
func AgentInstallScript(c *gin.Context) {
	if _, ok := agentServer(c); !ok {
		return
	}
	token := strings.TrimSpace(strings.TrimPrefix(c.GetHeader("Authorization"), "Agent "))
	panel := baseURL(c)
	script := agentInstallScript(panel, token, "agent")
	c.Data(200, "text/x-shellscript; charset=utf-8", []byte(script))
}

// AgentBinary serves the separately built Agent, never the panel executable.
func AgentBinary(c *gin.Context) {
	if _, ok := agentServer(c); !ok {
		return
	}
	serveAgentArtifact(c, "ppeelink-agent")
}

// ---- 个人自建节点订阅（公开，按账户令牌） -----------------------------------------

func defaultTemplates() node.SqlConfig {
	cfg := node.SqlConfig{Udp: true}
	for path, set := range map[string]*string{"./template/clash.yaml": &cfg.Clash, "./template/surge.conf": &cfg.Surge, "./template/loon.conf": &cfg.Loon} {
		if _, err := os.Stat(path); err == nil {
			*set = path
		}
	}
	return cfg
}

// accountUserinfo 个人订阅的流量头：已用量、额度与到期时间。
func accountUserinfo(acc models.ProxyAccount) string {
	var expire int64
	if acc.ExpireAt != nil {
		expire = acc.ExpireAt.Unix()
	}
	return fmt.Sprintf("upload=0; download=%d; total=%d; expire=%d", acc.TrafficUsed, acc.TrafficLimit, expire)
}

// GetPersonalSubscription /p/?token=：账户在全部自建服务器上的节点。
func GetPersonalSubscription(c *gin.Context) {
	var acc models.ProxyAccount
	token := strings.TrimSpace(c.Query("token"))
	if token == "" || models.DB.Where("sub_token = ?", token).First(&acc).Error != nil {
		c.String(http.StatusNotFound, "无效的订阅令牌")
		return
	}
	var user models.User
	if models.DB.First(&user, acc.UserID).Error != nil || user.Disabled || !acc.Enabled {
		c.String(http.StatusForbidden, "自建节点未开通或账户已停用")
		return
	}
	nodes := AccountNodes(acc)
	if len(nodes) == 0 {
		c.String(http.StatusServiceUnavailable, "暂无可用的自建节点")
		return
	}
	client := normalizeClient(c.Query("client"))
	if client == "" {
		client = clientFromUserAgent(c.Request.UserAgent())
	}
	body, ext, contentType, err := renderClientNodes(client, nodes, defaultTemplates())
	if err != nil {
		writeClientExportError(c, err)
		return
	}
	c.Header("Subscription-Userinfo", accountUserinfo(acc))
	c.Header("Profile-Update-Interval", "12")
	c.Header("Content-Disposition", "inline; filename*=utf-8''"+strings.ReplaceAll("自建节点."+ext, " ", "%20"))
	c.Data(200, contentType, body)
}

// personalLinks “我的订阅”里展示的自建节点订阅链接。
func personalLinks(c *gin.Context, acc models.ProxyAccount) (map[string]string, map[string]string) {
	base := baseURL(c)
	links := map[string]string{}
	for _, cl := range subscriptionClients {
		links[cl] = base + "/p/?token=" + acc.SubToken + "&client=" + cl
	}
	return links, importLinks(links)
}

// MySelfHosted 当前账户的自建节点订阅（未开通时 enabled 为 false）。
func MySelfHosted(c *gin.Context) {
	user, ok := currentUser(c)
	if !ok {
		c.JSON(401, gin.H{"code": 401, "msg": "账户不存在"})
		return
	}
	var acc models.ProxyAccount
	if models.DB.Where("user_id = ?", user.ID).First(&acc).Error != nil || !acc.Enabled {
		c.JSON(200, gin.H{"code": "00000", "data": gin.H{"enabled": false}, "msg": "未开通"})
		return
	}
	links, imports := personalLinks(c, acc)
	accountNodes := AccountNodes(acc)
	c.JSON(200, gin.H{"code": "00000", "data": gin.H{
		"enabled": true, "active": acc.Active(time.Now()), "links": links, "imports": imports,
		"used": acc.TrafficUsed, "limit": acc.TrafficLimit, "expireAt": acc.ExpireAt,
		"blockedReason": acc.BlockedReason, "blockedUntil": acc.BlockedUntil, "nodes": len(accountNodes), "compatibility": compatibilityPayload(accountNodes, ""),
	}, "msg": "自建节点"})
}
