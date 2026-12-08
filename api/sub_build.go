package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"gorm.io/gorm"
	"ppeelink/models"
	"ppeelink/node"
	"ppeelink/utils"
)

var errDeliveryChanged = errors.New("订阅或下发范围已变化，请重新拉取")

type deliveryState struct {
	sub    models.Subcription
	digest string
	nodes  []models.Node
}

func digestParts(parts ...any) string { raw, _ := json.Marshal(parts); return shaHex(raw) }

// Read only current, authorized membership. The same snapshot query is used
// before rendering and inside the short publish transaction (no network I/O).
func readDeliveryState(tx *gorm.DB, expected models.Subcription) (deliveryState, error) {
	var s models.Subcription
	if err := tx.Preload("Nodes", func(db *gorm.DB) *gorm.DB { return db.Order("nodes.id") }).Preload("GroupRefs", func(db *gorm.DB) *gorm.DB { return db.Order("group_nodes.id") }).Preload("GroupRefs.Nodes", func(db *gorm.DB) *gorm.DB { return db.Order("nodes.id") }).First(&s, expected.ID).Error; err != nil {
		return deliveryState{}, err
	}
	now := time.Now()
	if s.Name != expected.Name || s.Token == "" || s.Token != expected.Token || (s.ExpiresAt != nil && !s.ExpiresAt.After(now)) {
		return deliveryState{}, errDeliveryChanged
	}
	hidden, err := models.GloballyHiddenNodeIDsTx(tx)
	if err != nil {
		return deliveryState{}, err
	}
	candidates := append([]models.Node{}, s.Nodes...)
	for _, g := range s.GroupRefs {
		if !g.Hidden {
			candidates = append(candidates, g.Nodes...)
		}
	}
	blocks := map[int]deliveryBlock{}
	for _, n := range candidates {
		if n.Source == selfHostedSource {
			blocks, err = undeliverableNodesTx(tx, now)
			if err != nil {
				return deliveryState{}, err
			}
			break
		}
	}
	kept := make([]models.Node, 0, len(candidates))
	seen := map[string]bool{}
	type input struct {
		ID                int
		Name, Link, Flags string
	}
	inputs := []input{}
	for _, n := range candidates {
		if n.Name == "" || n.Hidden || hidden[n.ID] || seen[n.Name] {
			continue
		}
		seen[n.Name] = true
		if n.DeliveryDisabled || (n.PausedUntil != nil && n.PausedUntil.After(now)) {
			continue
		}
		if _, off := blocks[n.ID]; off {
			continue
		}
		kept = append(kept, n)
		inputs = append(inputs, input{n.ID, n.Name, n.Link, n.Flags})
	}
	d := digestParts("delivery-v2", node.CompatibilityRevision, s.ID, s.Name, s.Config, s.Pipeline, s.NodeOrder, s.ExpiresAt, s.Token, inputs)
	return deliveryState{sub: s, nodes: kept, digest: d}, nil
}

type preparedOutput struct {
	cfg                                 node.SqlConfig
	links                               []string
	flags                               map[string]node.NodeFlags
	digest, templateDigest, rulesDigest string
	localFile                           string
	canReplay                           bool
}

func prepareOutput(ctx context.Context, state deliveryState, client, base, pipeline string, app bool) (preparedOutput, error) {
	var p preparedOutput
	if err := json.Unmarshal([]byte(state.sub.Config), &p.cfg); err != nil {
		return p, err
	}
	result, err := ApplySubscriptionPipeline(state.nodes, pipeline)
	if err != nil {
		return p, err
	}
	scope := digestParts(state.sub.ID, state.sub.Token) // identical remote credentials may be shared only within this authorization
	p.flags = map[string]node.NodeFlags{}
	p.canReplay = true
	// Runtime scripts/DNS and changing upstream inventories are not safe to replay.
	var cfg SubscriptionPipeline
	_ = json.Unmarshal([]byte(pipeline), &cfg)
	if cfg.Script != "" || cfg.ResolveDomain {
		p.canReplay = false
	}
	bytesUsed := 0
	for _, n := range result.Nodes {
		if err := ctx.Err(); err != nil {
			return p, err
		}
		if strings.HasPrefix(n.Link, "http://") || strings.HasPrefix(n.Link, "https://") {
			p.canReplay = false
		}
		links, err := expandNodeLinkFor(ctx, scope, n.Link)
		if err != nil {
			return p, err
		}
		f := decodeNodeFlags(n.Flags)
		for _, l := range links {
			bytesUsed += len(l)
			if bytesUsed > utils.SubscriptionSourceLimit || len(p.links) >= 10000 {
				return p, errors.New("订阅节点数量或大小超限")
			}
			p.links = append(p.links, l)
			if !f.Empty() {
				p.flags[l] = f
			}
		}
	}
	p.links, _ = node.FilterClientLinks(p.links, client)
	if len(p.links) == 0 {
		return p, node.ErrNoCompatibleNodes
	}
	var file string
	switch clientFormat(client) {
	case "clash":
		file = p.cfg.Clash
	case "surge":
		file = p.cfg.Surge
	case "loon":
		file = p.cfg.Loon
	}
	if file != "" {
		p.cfg.TemplateData, err = node.SubscriptionTemplate(ctx, scope, file)
		if err != nil {
			return p, err
		}
		p.templateDigest = shaHex(p.cfg.TemplateData)
		if strings.Contains(file, "://") {
			p.canReplay = false
		} else {
			p.localFile = file
		}
	}
	p.rulesDigest = digestParts(p.cfg.AppRules, p.cfg.CustomRules, pipeline, app)
	p.digest = digestParts(state.digest, client, base, p.rulesDigest, p.templateDigest, p.links, p.flags)
	return p, nil
}

func (p preparedOutput) render(s models.Subcription, client, base string, app bool) ([]byte, error) {
	var b []byte
	var text string
	var err error
	switch clientFormat(client) {
	case "clash":
		if p.cfg.ProxyProvider && client == "clash" && base != "" {
			n := min(8, len(s.Token))
			source := base + "/c/?token=" + url.QueryEscape(s.Token) + "&client=clash-proxies"
			b, err = node.EncodeClashProviderPrepared(p.cfg.Clash, "sub-"+s.Token[:n], source, "", p.cfg.TemplateData)
		} else {
			b, err = node.EncodeClashWithFlags(p.links, p.flags, p.cfg)
		}
	case "clash-proxies":
		b, err = node.EncodeClashProxies(p.links, p.flags, p.cfg)
	case "surge":
		text, err = node.EncodeSurgeWithFlags(p.links, p.flags, p.cfg)
		if err == nil && base != "" && !strings.Contains(text, "#!MANAGED-CONFIG") {
			text = "#!MANAGED-CONFIG " + base + "/c/?token=" + url.QueryEscape(s.Token) + "&client=" + client + " interval=86400 strict=false\n" + text
		}
		b = []byte(text)
	case "loon":
		text, err = node.EncodeLoonWithFlags(p.links, p.flags, p.cfg)
		b = []byte(text)
	case "singbox":
		text, err = node.EncodeSingboxWithFlags(p.links, p.flags, p.cfg)
		b = []byte(text)
	case "qx":
		text, err = node.EncodeQX(p.links, p.cfg)
		b = []byte(text)
	case "v2ray", "shadowrocket":
		b = []byte(node.Base64Encode(strings.Join(p.links, "\n") + "\n"))
	default:
		return nil, fmt.Errorf("不支持的客户端")
	}
	if err != nil {
		return nil, err
	}
	if app && (client == "clash" || client == "singbox") {
		b, err = node.ApplyApplicationRules(client, b, p.cfg)
		if err != nil {
			return nil, err
		}
	}
	if len(p.cfg.CustomRules) > 0 && (client == "clash" || client == "surge" || client == "loon" || client == "singbox") {
		b, err = node.ApplyCustomRules(client, b, p.cfg)
	}
	if err == nil {
		err = validateSubscriptionContent(client, b)
	}
	return b, err
}
