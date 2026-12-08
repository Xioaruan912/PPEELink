package api

import (
	"encoding/hex"
	"fmt"
	"net/url"
	"strings"
)

// Both roles install the independent Agent artifact. Keep credentials, atomic
// replacement and service restart in one template so upgrades cannot drift.
func trustedInstallerURL(panel string) bool {
	u, err := url.Parse(panel)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" &&
		u.User == nil && u.RawQuery == "" && !u.ForceQuery && u.Fragment == ""
}

func installerCommand(panel, token, auth, path string) string {
	if !trustedInstallerURL(panel) {
		return ""
	}
	return "curl --proto '=https' -fsS -H " + shellQuote("Authorization: "+auth+" "+token) +
		" " + shellQuote(strings.TrimRight(panel, "/")+path) + " | sh"
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }

func signedAgentInstaller(panel, token, role string) (string, error) {
	if !trustedInstallerURL(panel) {
		return "", fmt.Errorf("Agent 首装必须使用 HTTPS 面板地址")
	}
	manifest, err := readAgentReleaseWithTrust(true)
	if err != nil {
		return "", err
	}
	digests := make(map[string]string)
	for _, arch := range []string{"amd64", "arm64", "arm"} {
		if entry, ok := manifest.Artifacts["linux/"+arch]; ok {
			sum, err := hex.DecodeString(entry.SHA256)
			if err != nil || len(sum) != 32 {
				return "", fmt.Errorf("Agent 发行摘要无效")
			}
			digests[arch] = hex.EncodeToString(sum)
		}
	}
	if len(digests) == 0 {
		return "", fmt.Errorf("没有已签名的 Agent 架构产物")
	}
	return agentInstallScript(panel, token, role, digests), nil
}

func agentInstallScript(panel, token, role string, release ...map[string]string) string {
	auth, path := "Agent", "/agent/binary"
	if role == "monitor" {
		auth, path = "Monitor", "/api/v1/monitor/binary"
	}
	sum := map[string]string{}
	if len(release) > 0 {
		sum = release[0]
	}
	panel = strings.TrimRight(panel, "/")
	// systemd expands percent specifiers even in quoted arguments.
	unitPanel := strings.NewReplacer("%", "%%", "\\", "\\\\", "\"", "\\\"", "\n", "", "\r", "").Replace(panel)
	return fmt.Sprintf(`#!/bin/sh
set -eu
PANEL=%s
TOKEN=%s
ROLE=%s
[ "$(id -u)" = 0 ] || { echo "请用 root 运行"; exit 1; }
command -v systemctl >/dev/null || { echo "需要 systemd"; exit 1; }
command -v sha256sum >/dev/null || { echo "需要 sha256sum"; exit 1; }
case "$(uname -m)" in
 x86_64|amd64) ARCH=amd64; EXPECTED=%s ;;
 aarch64|arm64) ARCH=arm64; EXPECTED=%s ;;
 armv7l|armv7) ARCH=arm; EXPECTED=%s ;;
 *) echo "不支持的架构: $(uname -m)"; exit 1 ;;
esac
[ -n "$EXPECTED" ] || { echo "没有该架构的已签名 Agent"; exit 1; }
BIN="/usr/local/bin/ppeelink-$ROLE"
TMP=$(mktemp "$BIN.XXXXXX")
trap 'rm -f "$TMP"' EXIT HUP INT TERM
curl --proto '=https' -fsS -H "Authorization: %s $TOKEN" "$PANEL%s?arch=$ARCH" -o "$TMP"
[ -s "$TMP" ] && printf '%%s  %%s\n' "$EXPECTED" "$TMP" | sha256sum -c - >/dev/null || {
 echo "Agent 发布摘要校验失败，原程序未更改"; exit 1;
}
chmod 755 "$TMP"
mv -f "$TMP" "$BIN"
mkdir -p "/etc/ppeelink-$ROLE" /var/lib/ppeelink-agent
umask 077
printf 'PPEELINK_AGENT_TOKEN=%%s\n' "$TOKEN" > "/etc/ppeelink-$ROLE/env"
chmod 600 "/etc/ppeelink-$ROLE/env"
cat > "/etc/systemd/system/ppeelink-$ROLE.service" <<'UNIT'
[Unit]
Description=PPEELink %s
After=network-online.target
Wants=network-online.target

[Service]
EnvironmentFile=/etc/ppeelink-%s/env
ExecStart=/usr/local/bin/ppeelink-%s %s -panel "%s"
Restart=always
RestartSec=5

[Install]
WantedBy=multi-user.target
UNIT
systemctl daemon-reload
systemctl enable "ppeelink-$ROLE" >/dev/null 2>&1
systemctl restart "ppeelink-$ROLE"
echo "PPEELink $ROLE 已安装并启动，一分钟内会出现在面板中。"
`, shellQuote(panel), shellQuote(token), shellQuote(role), shellQuote(sum["amd64"]), shellQuote(sum["arm64"]), shellQuote(sum["arm"]), auth, path, role, role, role, role, unitPanel)
}
