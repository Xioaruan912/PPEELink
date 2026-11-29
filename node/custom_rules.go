package node

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"strings"

	"gopkg.in/yaml.v3"
)

// CustomRule 定义订阅级自定义置顶分流规则（同步生效于 Clash / Loon / Surge / sing-box）。
type CustomRule struct {
	Type   string `json:"type"`           // DOMAIN | DOMAIN-SUFFIX | DOMAIN-KEYWORD | IP-CIDR | IP-CIDR6
	Value  string `json:"value"`          // 例如 rs.fofa.im 或 103.117.120.98/32
	Target string `json:"target"`         // DIRECT | REJECT | PROXY | 节点名或策略组名
	Note   string `json:"note,omitempty"` // 可选备注，如 RustDesk
}

func normalizeCustomRule(r CustomRule, idx int) (CustomRule, error) {
	t := strings.ToUpper(strings.TrimSpace(r.Type))
	v := strings.TrimSpace(r.Value)
	target := strings.TrimSpace(r.Target)
	note := strings.TrimSpace(r.Note)

	if target == "" || len(target) > 255 || strings.ContainsAny(target, ",\r\n\x00") {
		return CustomRule{}, fmt.Errorf("第 %d 条置顶规则的目标无效", idx+1)
	}
	if v == "" || len(v) > 255 || strings.ContainsAny(v, " ,\t\r\n\x00") {
		return CustomRule{}, fmt.Errorf("第 %d 条置顶规则的匹配值无效", idx+1)
	}
	switch t {
	case "DOMAIN", "DOMAIN-SUFFIX", "DOMAIN-KEYWORD":
		v = strings.TrimSuffix(strings.ToLower(v), ".")
		if v == "" {
			return CustomRule{}, fmt.Errorf("第 %d 条置顶规则的域名不能为空", idx+1)
		}
	case "IP-CIDR", "IP-CIDR6":
		if strings.Contains(v, "/") {
			p, err := netip.ParsePrefix(v)
			if err != nil {
				return CustomRule{}, fmt.Errorf("第 %d 条置顶规则的 CIDR 无效: %s", idx+1, v)
			}
			v = p.String()
			if p.Addr().Is6() {
				t = "IP-CIDR6"
			} else {
				t = "IP-CIDR"
			}
		} else {
			addr, err := netip.ParseAddr(v)
			if err != nil {
				return CustomRule{}, fmt.Errorf("第 %d 条置顶规则的 IP 地址无效: %s", idx+1, v)
			}
			if addr.Is6() {
				t = "IP-CIDR6"
				v = addr.String() + "/128"
			} else {
				t = "IP-CIDR"
				v = addr.String() + "/32"
			}
		}
	default:
		return CustomRule{}, fmt.Errorf("第 %d 条置顶规则的类型不受支持: %s", idx+1, r.Type)
	}
	if len(note) > 64 {
		note = note[:64]
	}
	return CustomRule{Type: t, Value: v, Target: target, Note: note}, nil
}

// ValidateCustomRules 校验订阅级自定义置顶分流规则。
func ValidateCustomRules(rules []CustomRule) error {
	if len(rules) > 64 {
		return fmt.Errorf("置顶分流规则最多 64 条")
	}
	for i, r := range rules {
		if _, err := normalizeCustomRule(r, i); err != nil {
			return err
		}
	}
	return nil
}

func formatRuleLine(r CustomRule, target string) string {
	if r.Type == "IP-CIDR" || r.Type == "IP-CIDR6" {
		return fmt.Sprintf("%s,%s,%s,no-resolve", r.Type, r.Value, target)
	}
	return fmt.Sprintf("%s,%s,%s", r.Type, r.Value, target)
}

func resolveProxyFallback(groups []string) string {
	for _, preferred := range []string{"日常使用", "PROXY", "Proxy", "节点选择"} {
		for _, g := range groups {
			if g == preferred {
				return g
			}
		}
	}
	for _, g := range groups {
		u := strings.ToUpper(strings.TrimSpace(g))
		if u != "" && u != "DIRECT" && u != "REJECT" && u != "GLOBAL" {
			return g
		}
	}
	return "PROXY"
}

// ApplyCustomRules 将订阅级自定义置顶分流规则注入到 Clash / Loon / Surge / sing-box 输出顶部。
func ApplyCustomRules(client string, body []byte, cfg SqlConfig) ([]byte, error) {
	if len(cfg.CustomRules) == 0 {
		return body, nil
	}
	normalized := make([]CustomRule, 0, len(cfg.CustomRules))
	for i, r := range cfg.CustomRules {
		nr, err := normalizeCustomRule(r, i)
		if err != nil {
			return nil, err
		}
		normalized = append(normalized, nr)
	}

	c := strings.ToLower(strings.TrimSpace(client))
	switch c {
	case "clash":
		var doc map[string]any
		if err := yaml.Unmarshal(body, &doc); err != nil || doc == nil {
			return body, nil
		}
		var groupNames []string
		if list, ok := doc["proxy-groups"].([]any); ok {
			for _, item := range list {
				if m, ok := item.(map[string]any); ok {
					if n, ok := m["name"].(string); ok && n != "" {
						groupNames = append(groupNames, n)
					}
				}
			}
		}
		fallback := resolveProxyFallback(groupNames)
		generated := make([]any, 0, len(normalized))
		seen := map[string]bool{}
		for _, r := range normalized {
			target := r.Target
			if target == "PROXY" {
				target = fallback
			}
			line := formatRuleLine(r, target)
			if seen[line] {
				continue
			}
			seen[line] = true
			generated = append(generated, line)
		}
		old, _ := doc["rules"].([]any)
		doc["rules"] = append(generated, old...)
		return yaml.Marshal(doc)

	case "loon", "surge":
		text := string(body)
		lines := strings.Split(text, "\n")
		ruleIdx := -1
		for i, line := range lines {
			if strings.EqualFold(strings.TrimSpace(line), "[Rule]") {
				ruleIdx = i
				break
			}
		}
		if ruleIdx < 0 {
			return body, nil
		}
		inserted := make([]string, 0, len(normalized))
		seen := map[string]bool{}
		for _, r := range normalized {
			line := formatRuleLine(r, r.Target)
			if seen[line] {
				continue
			}
			seen[line] = true
			inserted = append(inserted, line)
		}
		out := make([]string, 0, len(lines)+len(inserted))
		out = append(out, lines[:ruleIdx+1]...)
		out = append(out, inserted...)
		out = append(out, lines[ruleIdx+1:]...)
		return []byte(strings.Join(out, "\n")), nil

	case "singbox":
		var doc map[string]any
		if err := json.Unmarshal(body, &doc); err != nil || doc == nil {
			return body, nil
		}
		route, _ := doc["route"].(map[string]any)
		if route == nil {
			route = map[string]any{}
			doc["route"] = route
		}
		generated := make([]any, 0, len(normalized))
		for _, r := range normalized {
			rule := map[string]any{}
			switch r.Type {
			case "DOMAIN":
				rule["domain"] = []string{r.Value}
			case "DOMAIN-SUFFIX":
				rule["domain_suffix"] = []string{r.Value}
			case "DOMAIN-KEYWORD":
				rule["domain_keyword"] = []string{r.Value}
			case "IP-CIDR", "IP-CIDR6":
				rule["ip_cidr"] = []string{r.Value}
			}
			switch strings.ToUpper(r.Target) {
			case "REJECT":
				rule["action"] = "reject"
			case "DIRECT":
				rule["action"] = "route"
				rule["outbound"] = "direct"
			case "PROXY":
				rule["action"] = "route"
				rule["outbound"] = "proxy"
			default:
				rule["action"] = "route"
				rule["outbound"] = r.Target
			}
			generated = append(generated, rule)
		}
		old, _ := route["rules"].([]any)
		route["rules"] = append(generated, old...)
		return json.MarshalIndent(doc, "", "  ")

	default:
		return body, nil
	}
}
