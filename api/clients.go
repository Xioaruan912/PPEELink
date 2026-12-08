package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/url"
	"ppeelink/models"
	"ppeelink/node"
	"ppeelink/utils"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

// expandNodeLink 将一个存储的节点链接展开为一到多个分享链接。
// 支持逗号分隔的多链接、远程订阅/转换地址（base64/明文链接列表或 Clash YAML）以及普通链接。
func expandNodeLink(link string) []string {
	out, _ := expandNodeLinkFor(context.Background(), "", link)
	return out
}
func expandNodeLinkFor(ctx context.Context, scope, link string) ([]string, error) {
	link = strings.TrimSpace(link)
	switch {
	case link == "":
		return nil, nil
	case strings.HasPrefix(link, "http://") || strings.HasPrefix(link, "https://"):
		return fetchAndExpandRemote(ctx, scope, link)
	case strings.Contains(link, ","):
		parts := strings.Split(link, ",")
		out := make([]string, 0, len(parts))
		for _, p := range parts {
			if p = strings.TrimSpace(p); p != "" {
				out = append(out, p)
			}
		}
		return out, nil
	default:
		return []string{link}, nil
	}
}

func fetchAndExpandRemote(ctx context.Context, scope, rawURL string) ([]string, error) {
	if scope != "" {
		scope = "links:" + scope
	}
	body, err := utils.FetchSubscriptionSource(ctx, scope, rawURL)
	if err != nil {
		return nil, err
	}
	if node.IsClashConfig(body) {
		clashNodes, err := node.ParseClashToNodes(body)
		if err != nil || len(clashNodes) > 10000 {
			return nil, fmt.Errorf("解析上游节点失败")
		}
		out := make([]string, 0, len(clashNodes))
		for _, cn := range clashNodes {
			out = append(out, cn.Link)
		}
		return out, nil
	}
	decoded := node.Base64Decode(string(body))
	if strings.TrimSpace(decoded) == "" {
		decoded = string(body)
	}
	if strings.Count(decoded, "\n")+strings.Count(decoded, "\r") > 20000 {
		return nil, fmt.Errorf("上游节点数量过多")
	}
	lines := strings.FieldsFunc(decoded, func(r rune) bool { return r == '\n' || r == '\r' })
	out := make([]string, 0, len(lines))
	for _, l := range lines {
		if l = strings.TrimSpace(l); l != "" {
			if !strings.Contains(l, "://") || len(out) >= 10000 {
				return nil, fmt.Errorf("上游节点列表无效或过大")
			}
			out = append(out, l)
		}
	}
	return out, nil
}

// collectNodeInputs 展开订阅节点的链接，并带上每个节点的构建覆盖属性。
func collectNodeInputs(nodes []models.Node) ([]string, map[string]node.NodeFlags) {
	urls := []string{}
	flags := map[string]node.NodeFlags{}
	for _, n := range nodes {
		links := expandNodeLink(n.Link)
		f := decodeNodeFlags(n.Flags)
		urls = append(urls, links...)
		if !f.Empty() {
			for _, link := range links {
				flags[link] = f
			}
		}
	}
	return urls, flags
}

// mergeGroupNodes 将订阅引用的分组节点合并进 sub.Nodes（去重，分组节点在后），
// 并去掉暂不下发的节点（见 node_delivery.go）。
// 分组引用按 ID 关联，分组节点变化后订阅拉取时自动跟进
func mergeGroupNodes(sub *models.Subcription) error {
	_, err := mergeGroupNodesDetailed(sub)
	return err
}

// mergeGroupNodesDetailed 同 mergeGroupNodes，另外返回被暂不下发的节点及原因。
func mergeGroupNodesDetailed(sub *models.Subcription) ([]excludedNode, error) {
	if sub.ID == 0 {
		return nil, nil
	}
	var withRefs models.Subcription
	if err := models.DB.Preload("Nodes").Preload("GroupRefs.Nodes").First(&withRefs, sub.ID).Error; err != nil {
		return nil, err
	}
	// 收集当前手动节点（按名称去重）
	seen := map[string]bool{}
	merged := []models.Node{}
	hiddenIDs, _ := models.GloballyHiddenNodeIDs()
	for _, n := range withRefs.Nodes {
		if n.Name == "" || n.Hidden || hiddenIDs[n.ID] || seen[n.Name] {
			continue
		}
		seen[n.Name] = true
		merged = append(merged, n)
	}

	// 追加各分组当前节点
	for _, g := range withRefs.GroupRefs {
		if g.Hidden {
			continue
		}
		for _, n := range g.Nodes {
			if n.Name == "" || n.Hidden || hiddenIDs[n.ID] {
				continue
			}
			if seen[n.Name] {
				continue
			}
			seen[n.Name] = true
			merged = append(merged, n)
		}
	}

	merged, excluded := filterDeliverable(merged, undeliverableNodes(time.Now()))
	sub.Nodes = merged
	if sub.Pipeline != "" {
		preview, err := ApplySubscriptionPipeline(sub.Nodes, sub.Pipeline)
		if err != nil {
			return excluded, err
		}
		sub.Nodes = preview.Nodes
	}
	return excluded, nil
}

// subName 从请求上下文取订阅名（由 GetClient 匹配后设置，避免全局变量并发串号）
func subName(c *gin.Context) string {
	v, _ := c.Get("subname")
	s, _ := v.(string)
	return s
}

func GetClient(c *gin.Context) {
	token := c.Query("token")
	if token == "" {
		c.String(400, "token为空")
		return
	}
	// 仅按随机 token 匹配，不再兼容可猜测的 md5(订阅名)
	sub, err := models.FindSubscriptionByToken(token)
	if err != nil {
		// 非 200 状态让客户端保留旧配置，而不是把错误文字当配置保存
		c.String(404, "无效的订阅令牌")
		return
	}
	if sub.ExpiresAt != nil && time.Now().After(*sub.ExpiresAt) {
		c.String(410, "订阅已过期")
		return
	}
	// 记录订阅名供访问日志中间件使用
	c.Set("subname", sub.Name)
	client := normalizeClient(c.Query("client"))
	if client == "" {
		client = clientFromUserAgent(c.Request.UserAgent())
	}
	defer observeSubscriptionImport(c, sub.ID, client)()
	serveSubscriptionClient(c, *sub, client)
}

// normalizeClient 将客户端标识归一化为内部名称，无法识别时返回空串。
func normalizeClient(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	// Stash / Egern / FlClash / Clash Verge 等读取 Clash(mihomo) 配置
	case "stash", "egern", "surfboard":
		return strings.ToLower(strings.TrimSpace(raw))
	case "clash", "mihomo", "clashmeta", "clash.meta", "meta", "flclash", "clash-verge", "clashverge", "meowx":
		return "clash"
	// Surfboard 与 Surge Mac 使用 Surge 风格配置
	case "surge", "surgemac", "surge-mac":
		return "surge"
	case "loon":
		return "loon"
	case "v2ray", "v2rayng", "v2raytun":
		return "v2ray"
	case "clash-proxies":
		return "clash-proxies"
	case "singbox", "sing-box", "sing_box":
		return "singbox"
	case "qx", "quantumultx", "quantumult", "quantumult x":
		return "qx"
	case "shadowrocket", "srocket", "sr":
		return "shadowrocket"
	default:
		return ""
	}
}

// clientFromUserAgent 根据 User-Agent 猜测客户端，默认 V2Ray。
func clientFromUserAgent(ua string) string {
	lower := strings.ToLower(ua)
	switch {
	case strings.Contains(lower, "stash"):
		return "stash"
	case strings.Contains(lower, "egern"):
		return "egern"
	case strings.Contains(lower, "surfboard"):
		return "surfboard"
	case strings.Contains(lower, "mihomo") || strings.Contains(lower, "clash") ||
		strings.Contains(lower, "stash") || strings.Contains(lower, "egern"):
		return "clash"
	case strings.Contains(lower, "surge") || strings.Contains(lower, "surfboard"):
		return "surge"
	case strings.Contains(lower, "loon"):
		return "loon"
	case strings.Contains(lower, "sing-box") || strings.Contains(lower, "singbox"):
		return "singbox"
	case strings.Contains(lower, "quantumult"):
		return "qx"
	case strings.Contains(lower, "shadowrocket"):
		return "shadowrocket"
	default:
		return "v2ray"
	}
}
func GetV2ray(c *gin.Context) {
	var sub models.Subcription
	if subName(c) == "" {
		c.Writer.WriteString("订阅名为空")
		return
	}
	// subname := c.Param("subname")
	// subname := SunName
	// subname = node.Base64Decode(subname)
	sub.Name = subName(c)
	err := sub.Find()
	if err != nil {
		c.Writer.WriteString("找不到这个订阅:" + subName(c))
		return
	}
	// 合并引用分组节点（分组变化自动跟进）
	sub.Pipeline = pipelineWithOverrides(sub.Pipeline, c)
	if err := mergeGroupNodes(&sub); err != nil {
		log.Println("合并分组节点失败:", err)
	}
	baselist := ""
	for _, v := range sub.Nodes {
		for _, link := range expandNodeLink(v.Link) {
			baselist += link + "\n"
		}
	}
	c.Set("subname", subName(c))
	filename := fmt.Sprintf("%s.txt", subName(c))
	encodedFilename := url.QueryEscape(filename)
	c.Writer.Header().Set("Content-Disposition", "inline; filename*=utf-8''"+encodedFilename)
	c.Writer.Header().Set("Content-Type", "text/html; charset=utf-8")
	c.Writer.WriteString(node.Base64Encode(baselist))
}
func GetClash(c *gin.Context) {
	var sub models.Subcription
	// subname := c.Param("subname")
	// subname := node.Base64Decode(SunName)
	sub.Name = subName(c)
	err := sub.Find()
	if err != nil {
		c.Writer.WriteString("找不到这个订阅:" + subName(c))
		return
	}
	// 合并引用分组节点（分组变化自动跟进）
	sub.Pipeline = pipelineWithOverrides(sub.Pipeline, c)
	if err := mergeGroupNodes(&sub); err != nil {
		log.Println("合并分组节点失败:", err)
	}

	urls, flags := collectNodeInputs(sub.Nodes)
	urls, ok := filterExportInputs(c, urls, "clash")
	if !ok {
		return
	}
	log.Printf("[Subscription] 构建 Clash 订阅: %s，节点数: %d\n", sub.Name, len(sub.Nodes))
	log.Printf("[Subscription] Clash 转换输入节点数: %d\n", len(urls))
	var configs node.SqlConfig
	err = json.Unmarshal([]byte(sub.Config), &configs)
	if err != nil {
		c.Writer.WriteString("配置读取错误")
		return
	}
	var DecodeClash []byte
	proxiesOnly := c.GetBool("clashProxiesOnly")
	token := c.GetString("subToken")
	base := c.GetString("providerBase")
	switch {
	case proxiesOnly:
		DecodeClash, err = node.EncodeClashProxies(urls, flags, configs)
	case configs.ProxyProvider && token != "" && base != "" && (c.GetString("compatibilityClient") == "clash" || c.GetString("compatibilityClient") == ""):
		providerURL := base + "/c/?token=" + url.QueryEscape(token) + "&client=clash-proxies"
		DecodeClash, err = node.EncodeClashProvider(configs.Clash, "sub-"+token[:8], providerURL, "")
	default:
		DecodeClash, err = node.EncodeClashWithFlags(urls, flags, configs)
	}
	if err != nil {
		c.String(500, err.Error())
		return
	}
	c.Set("subname", subName(c))
	filename := fmt.Sprintf("%s.yaml", subName(c))
	encodedFilename := url.QueryEscape(filename)
	c.Writer.Header().Set("Content-Disposition", "inline; filename*=utf-8''"+encodedFilename)
	c.Writer.Header().Set("Content-Type", "text/plain; charset=utf-8")
	c.Writer.WriteString(string(DecodeClash))
}
func GetSurge(c *gin.Context) {
	var sub models.Subcription
	// subname := c.Param("subname")
	// subname := node.Base64Decode(SunName)
	sub.Name = subName(c)
	err := sub.Find()
	if err != nil {
		c.Writer.WriteString("找不到这个订阅:" + subName(c))
		return
	}
	// 合并引用分组节点（分组变化自动跟进）
	sub.Pipeline = pipelineWithOverrides(sub.Pipeline, c)
	if err := mergeGroupNodes(&sub); err != nil {
		log.Println("合并分组节点失败:", err)
	}
	urls, flags := collectNodeInputs(sub.Nodes)
	urls, ok := filterExportInputs(c, urls, "surge")
	if !ok {
		return
	}

	var configs node.SqlConfig
	err = json.Unmarshal([]byte(sub.Config), &configs)
	if err != nil {
		c.Writer.WriteString("配置读取错误")
		return
	}
	// log.Println("surge路径:", configs)
	DecodeClash, err := node.EncodeSurgeWithFlags(urls, flags, configs)
	if err != nil {
		writeClientExportError(c, err)
		return
	}
	c.Set("subname", subName(c))
	filename := fmt.Sprintf("%s.conf", subName(c))
	encodedFilename := url.QueryEscape(filename)
	c.Writer.Header().Set("Content-Disposition", "inline; filename*=utf-8''"+encodedFilename)
	c.Writer.Header().Set("Content-Type", "text/plain; charset=utf-8")
	host := c.Request.Host
	url := c.Request.URL.String()
	// 如果包含头部更新信息
	if strings.Contains(DecodeClash, "#!MANAGED-CONFIG") {
		c.Writer.WriteString(DecodeClash)
		return
	}
	// 否则就插入头部更新信息
	interval := fmt.Sprintf("#!MANAGED-CONFIG %s interval=86400 strict=false", host+url)
	c.Writer.WriteString(string(interval + "\n" + DecodeClash))
}

// GetLoon 输出 Loon 订阅（填充 [Proxy] 段，策略组靠 Remote Filter 筛选）
func GetLoon(c *gin.Context) {
	var sub models.Subcription
	sub.Name = subName(c)
	err := sub.Find()
	if err != nil {
		c.Writer.WriteString("找不到这个订阅:" + subName(c))
		return
	}
	// 合并引用分组节点（分组变化自动跟进）
	sub.Pipeline = pipelineWithOverrides(sub.Pipeline, c)
	if err := mergeGroupNodes(&sub); err != nil {
		log.Println("合并分组节点失败:", err)
	}

	urls, flags := collectNodeInputs(sub.Nodes)
	urls, ok := filterExportInputs(c, urls, "loon")
	if !ok {
		return
	}

	var configs node.SqlConfig
	err = json.Unmarshal([]byte(sub.Config), &configs)
	if err != nil {
		c.Writer.WriteString("配置读取错误")
		return
	}
	loonText, err := node.EncodeLoonWithFlags(urls, flags, configs)
	if err != nil {
		writeClientExportError(c, err)
		return
	}
	c.Set("subname", subName(c))
	filename := fmt.Sprintf("%s.conf", subName(c))
	encodedFilename := url.QueryEscape(filename)
	c.Writer.Header().Set("Content-Disposition", "inline; filename*=utf-8''"+encodedFilename)
	c.Writer.Header().Set("Content-Type", "text/plain; charset=utf-8")
	c.Writer.WriteString(loonText)
}

// GetSingbox 输出 sing-box 客户端配置（JSON）。
func GetSingbox(c *gin.Context) {
	var sub models.Subcription
	sub.Name = subName(c)
	if err := sub.Find(); err != nil {
		c.Writer.WriteString("找不到这个订阅:" + subName(c))
		return
	}
	sub.Pipeline = pipelineWithOverrides(sub.Pipeline, c)
	if err := mergeGroupNodes(&sub); err != nil {
		log.Println("合并分组节点失败:", err)
	}
	urls, flags := collectNodeInputs(sub.Nodes)
	urls, ok := filterExportInputs(c, urls, "singbox")
	if !ok {
		return
	}
	var configs node.SqlConfig
	if err := json.Unmarshal([]byte(sub.Config), &configs); err != nil {
		c.Writer.WriteString("配置读取错误")
		return
	}
	text, err := node.EncodeSingboxWithFlags(urls, flags, configs)
	if err != nil {
		writeClientExportError(c, err)
		return
	}
	c.Set("subname", subName(c))
	filename := fmt.Sprintf("%s.json", subName(c))
	c.Writer.Header().Set("Content-Disposition", "inline; filename*=utf-8''"+url.QueryEscape(filename))
	c.Writer.Header().Set("Content-Type", "application/json; charset=utf-8")
	c.Writer.WriteString(text)
}

// GetQX 输出 Quantumult X 节点列表。
func GetQX(c *gin.Context) {
	var sub models.Subcription
	sub.Name = subName(c)
	if err := sub.Find(); err != nil {
		c.Writer.WriteString("找不到这个订阅:" + subName(c))
		return
	}
	sub.Pipeline = pipelineWithOverrides(sub.Pipeline, c)
	if err := mergeGroupNodes(&sub); err != nil {
		log.Println("合并分组节点失败:", err)
	}
	urls, _ := collectNodeInputs(sub.Nodes)
	urls, ok := filterExportInputs(c, urls, "qx")
	if !ok {
		return
	}
	var configs node.SqlConfig
	if err := json.Unmarshal([]byte(sub.Config), &configs); err != nil {
		c.Writer.WriteString("配置读取错误")
		return
	}
	text, err := node.EncodeQX(urls, configs)
	if err != nil {
		writeClientExportError(c, err)
		return
	}
	c.Set("subname", subName(c))
	filename := fmt.Sprintf("%s.conf", subName(c))
	c.Writer.Header().Set("Content-Disposition", "inline; filename*=utf-8''"+url.QueryEscape(filename))
	c.Writer.Header().Set("Content-Type", "text/plain; charset=utf-8")
	c.Writer.WriteString(text)
}
