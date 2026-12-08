<p align="center">
  <img src="docs/media/hero-banner.svg" alt="PPEELink" width="100%" />
</p>

<p align="center">
  <a href="README.en-US.md">English</a> ·
  <a href="#界面预览">界面预览</a> ·
  <a href="#核心能力">核心能力</a> ·
  <a href="#三分支架构">架构</a> ·
  <a href="#快速开始">快速开始</a> ·
  <a href="#致-ai-开发者">致 AI 开发者</a>
</p>

<br />

**PPEELink** 是一款基于 Go 与 Vue 3 构建的自建代理节点、双端 Agent 探针与智能订阅管理面板。

它将多台 VPS 的 Xray-core 入站管理、原生解锁矩阵与订阅智能分流、本机用户侧双通道真测速与 Clash 联动、以及低密度多卡片的 Agent 车队管理收拢进同一套克制、清晰的界面里。

<br />

## 界面预览

<p align="center">
  <img src="docs/media/dashboard-map.png" alt="全球节点写实地图" width="100%" />
</p>

<table>
  <tr>
    <td width="50%">
      <img src="docs/media/servers-3xui.png" alt="3x-ui 全量入站配置" width="100%" />
      <p align="center"><sub>自建实例与 10 种 Xray 入站协议（含 Reality SNI VPS 侧实测体检）</sub></p>
    </td>
    <td width="50%">
      <img src="docs/media/nodes-country.png" alt="按国家地区自动归类节点" width="100%" />
      <p align="center"><sub>按国家 / 地区自动归类节点与多视角真实可达性监测</sub></p>
    </td>
  </tr>
  <tr>
    <td colspan="2">
      <img src="docs/media/template-builder.png" alt="四步分流模板编排" width="100%" />
      <p align="center"><sub>四步分流模板编排（Clash / Mihomo · Surge · Loon）</sub></p>
    </td>
  </tr>
</table>

<br />

## 核心能力

| 模块 | 说明 |
| :--- | :--- |
| **一体化工作台与 4 域导航** | 侧边栏精简为 **订阅与分流 · 服务器 · 本机与诊断 · 系统** 4 大域。**主机工作台**合一承载 `WebShell / 文件管理 / Docker 容器 / 内核与安全（日志·BBR·防火墙·内核升级）`；**本机 Clash 与 Agent** 首屏直出 Clash 控制台；**模板与规则**（3 Tab）与 **网络诊断**（4 Tab）告别碎片化跳转。 |
| **自建实例与入站管理** | 通过独立 Server Agent（`v1.26`）管理 Xray-core，支持 VLESS（Reality Vision / XHTTP / gRPC / WS+TLS）、VMess（WS+TLS / TCP）、Trojan（Reality / TLS）、Shadowsocks 2022 与 Hysteria2。支持免域名自动证书、Reality SNI 分地区 VPS 侧实测评分、**单机 Cloudflare WARP 按域名分流出口**、**防滥用秒级配置唤醒**、一键批量升级全部节点与内核 BBR / 16MB UDP 缓冲区调优。 |
| **极简 3 组智能分流与置顶规则** | 融合「Server Agent 原生检测」与「本机 Clash 链路实测」双源解锁矩阵（每 12 小时自动巡检），内置三端智能分流模板 **`clash-smart.yaml` / `loon-smart.conf` / `surge-smart.conf`**，精简为 **`日常使用` · `AI` · `自建服务`（自动锁定香港）** 3 个核心策略组；支持**订阅级自定义置顶分流规则**（`DOMAIN` / `IP-CIDR` 等全端同步），新建订阅默认开启 UDP，导入 iOS 客户端时自动跳过桌面进程规则。 |
| **7 大规则源仓库** | 内置 `ShuntRules`、`ios_rule_script`、`Sukka Ruleset`、`MetaCubeX`、`Loyalsoldier`、`ACL4SSR`、`AdRules` 7 个主流规则源并支持自定义 GitHub 规则源管理，一键同步与检索数千条分类规则集。 |
| **用户 Agent `v1.15`：UDP/NAT 与 Clash 联动** | 运行在用户本机（纯静默后台、无原生托盘）。区分「物理网卡直连」与「代理出口」双通道；支持**本机 Clash 多策略组切换、一键更新订阅 Provider**、流式逐行全节点真测速 + **双 STUN 端点 UDP 转发与 NAT 类型（Cone / Symmetric）检测** + 6 项解锁矩阵，以及 3 秒代理/DNS/TUN 一键网络体检。 |
| **WebDAV 云端自动备份与整机恢复** | 系统设置「备份与恢复」支持 SQLite `VACUUM INTO` + 模板整机 `.tar.gz` 本机导出与校验恢复（恢复前自动留存安全副本），内置纯 Go WebDAV 客户端，适配**坚果云 / Alist / Nextcloud / 群晖**定时上传已加密快照、按份数清理加密文件与云端还原。启用前需配置独立密钥；本机导出仍为未加密文件。[密钥配置、旧版迁移和恢复](docs/webdav-encrypted-backup.md)。 |
| **Agent 车队集中管理与安全防护** | Server Agent 与 User Agent 均提供低密度多卡片管理抽屉：一键全量静默升级（严格版本号比较）、**面板域名 URL 预检迁移**、**主机与用户侧安全隐私权限策略**；VPS 侧支持入站扫描审计与 `iptables` 一键封禁，面板内置 JWT 登出吊销、登录防爆破与 SQLite WAL 调优。 |

<br />

## 三分支架构

<p align="center">
  <img src="docs/media/flow-diagram.svg" alt="Panel 与 Agent 架构" width="100%" />
</p>

仓库由三个职责清晰的独立分支协同组成：

| 分支 | 定位 | 产物目录 |
| :--- | :--- | :--- |
| **`main`** | 主面板（Go 1.25 + Gin + GORM + SQLite WAL + Vue 3 嵌入式单文件） | 面板可执行文件 `ppeelink` |
| **`agent`** | 远端服务器 Agent（当前 `v1.26`，独立 Go 模块，支持 `linux/amd64`、`arm64`、`armv7`） | 放入面板运行目录 `downloads/agent/` |
| **`userAgent`** | 本机用户侧探针（当前 `v1.15`，独立 Go 模块，支持 Windows / macOS / Linux，纯静默后台） | 放入面板运行目录 `downloads/user-agent/` |

<br />

## 快速开始

### 让 AI 帮你部署

可将以下指令直接发给你的 AI 编程助手（Antigravity / Claude Code / Cursor / Codex 等），按根目录 [AGENTS.md](AGENTS.md) 自动完成编译、产物部署与 systemd 托管：

```text
请帮我把 https://github.com/Xioaruan912/PPEELink 部署到我的 Linux 服务器。
请严格按照仓库根目录的 AGENTS.md「AI 协助用户部署标准流程」执行：
先询问我目标服务器的连接方式、监听端口和是否需要域名 HTTPS，再完成主面板与双端 Agent 编译、产物放置、systemd 服务配置并验证启动成功。
```

### 从源码构建

需要 Go 1.25+ 与 Node.js 20+（pnpm）：

```bash
# 1. 构建前端
cd webs
pnpm install
pnpm build
cd ..

# 2. 编译面板（需开启 with_utls 与 with_quic）
go build -tags "with_utls with_quic" -ldflags="-w -s" -o ppeelink .

# 3. 启动（新装默认监听 127.0.0.1:8000；从私有终端读取 ./db/initial-admin-password）
./ppeelink
```

常用运维命令：

```bash
./ppeelink run -port 8001
./ppeelink setting -username admin -password-file /path/to/private-password-file
```

### 发布双端 Agent 产物

- **Server Agent（`agent` 分支）**：运行 `./build.sh`，将 `dist/` 内三架构二进制与 `release.json` 复制到面板工作目录的 `downloads/agent/`。
- **User Agent（`userAgent` 分支）**：运行 `./build.sh`，将 `dist/` 内五平台二进制复制到面板工作目录的 `downloads/user-agent/`。

<br />

## 致 AI 开发者

接手继续开发前，请先阅读根目录 [AGENTS.md](AGENTS.md) 与 [webs/DESIGN.md](webs/DESIGN.md)：

- **设计约束**：遵循克制的石色调面板与低密度多卡片视觉语言，拒绝冗余小字与花哨装饰。
- **构建门禁**：前端先过 `vue-tsc` 再构建，后端编译必须带 `-tags "with_utls with_quic"`，发布 Agent 后务必核对 `release.json` 版本号与 SHA-256。
- **文档与分支**：`AGENTS.md` 仅允许在文末日志区追加；commit message 禁止附加 `Co-Authored-By:`；仓库仅维护 `main`、`agent`、`userAgent` 三个分支。

<br />

## License

[MIT](LICENSE)
