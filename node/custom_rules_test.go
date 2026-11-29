package node

import (
	"encoding/json"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestApplyCustomRulesAcrossClients(t *testing.T) {
	cfg := SqlConfig{
		CustomRules: []CustomRule{
			{Type: "DOMAIN", Value: "RS.FOFA.IM", Target: "🇭🇰 AsiaCLoud_HK", Note: "RustDesk"},
			{Type: "IP-CIDR", Value: "103.117.120.98", Target: "🇭🇰 AsiaCLoud_HK"},
			{Type: "DOMAIN-SUFFIX", Value: "lan.example.com", Target: "DIRECT"},
		},
	}
	if err := ValidateCustomRules(cfg.CustomRules); err != nil {
		t.Fatalf("ValidateCustomRules failed: %v", err)
	}

	// Clash
	clashIn := []byte("proxy-groups:\n  - name: 日常使用\n    type: select\n    proxies: [DIRECT]\nrules:\n  - MATCH,日常使用\n")
	clashOut, err := ApplyCustomRules("clash", clashIn, cfg)
	if err != nil {
		t.Fatalf("clash ApplyCustomRules: %v", err)
	}
	var clashDoc struct {
		Rules []string `yaml:"rules"`
	}
	if err := yaml.Unmarshal(clashOut, &clashDoc); err != nil {
		t.Fatalf("clash yaml unmarshal: %v", err)
	}
	wantClash := []string{
		"DOMAIN,rs.fofa.im,🇭🇰 AsiaCLoud_HK",
		"IP-CIDR,103.117.120.98/32,🇭🇰 AsiaCLoud_HK,no-resolve",
		"DOMAIN-SUFFIX,lan.example.com,DIRECT",
		"MATCH,日常使用",
	}
	if len(clashDoc.Rules) != len(wantClash) {
		t.Fatalf("clash rules count=%d want %d: %#v", len(clashDoc.Rules), len(wantClash), clashDoc.Rules)
	}
	for i, want := range wantClash {
		if clashDoc.Rules[i] != want {
			t.Fatalf("clash rule[%d]=%q want %q", i, clashDoc.Rules[i], want)
		}
	}

	// Loon / Surge
	loonIn := []byte("[General]\n[Rule]\nFINAL,PROXY\n")
	loonOut, err := ApplyCustomRules("loon", loonIn, cfg)
	if err != nil {
		t.Fatalf("loon ApplyCustomRules: %v", err)
	}
	ls := string(loonOut)
	if strings.Index(ls, "DOMAIN,rs.fofa.im,🇭🇰 AsiaCLoud_HK") < 0 || strings.Index(ls, "IP-CIDR,103.117.120.98/32,🇭🇰 AsiaCLoud_HK,no-resolve") > strings.Index(ls, "FINAL,PROXY") {
		t.Fatalf("loon rules order invalid:\n%s", ls)
	}

	// sing-box
	sbIn := []byte(`{"route":{"rules":[{"outbound":"proxy"}]}}`)
	sbOut, err := ApplyCustomRules("singbox", sbIn, cfg)
	if err != nil {
		t.Fatalf("singbox ApplyCustomRules: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(sbOut, &doc); err != nil {
		t.Fatalf("singbox json invalid: %v", err)
	}
	rules := doc["route"].(map[string]any)["rules"].([]any)
	if len(rules) != 4 {
		t.Fatalf("expected 4 singbox rules, got %d", len(rules))
	}
}
