import type { Component } from "vue";
import type { CommandItem } from "@/ui";
import type { NavigationItem } from "./navigation";
import { flattenNavigation } from "./navigation";

export interface CommandHostSummary {
  id: number;
  name: string;
  group?: string;
  sshHost?: string;
  online?: boolean;
  hidden?: boolean;
}

export interface CommandCatalogIcons {
  ops?: Component;
  terminal?: Component;
  files?: Component;
  docker?: Component;
  clash?: Component;
  sub?: Component;
  rules?: Component;
  diag?: Component;
  server?: Component;
  settings?: Component;
  theme?: Component;
  tasks?: Component;
  password?: Component;
  logout?: Component;
}

export interface BuildCommandCatalogOptions {
  navigation: NavigationItem[];
  hosts: readonly CommandHostSummary[];
  isAdmin: boolean;
  isDark: boolean;
  icons?: CommandCatalogIcons;
  navigate: (target: string | { path: string; query?: Record<string, string> }) => void | Promise<unknown>;
  toggleTheme: () => void;
  openTasks: () => void;
  logout: () => void | Promise<unknown>;
}

const ROUTE_KEYWORDS: Record<string, string> = {
  "/dashboard": "dashboard home 首页 概览 态势 健康度 到期",
  "/subcription/subs": "sub subscription 订阅 链接 二维码 客户端 rustdesk 置顶规则 自定义规则",
  "/my/subscriptions": "my sub 我的订阅 导入 链接",
  "/subcription/nodes": "node nodes 节点 资产 分组 测速 延迟",
  "/template/builder": "template rule builder 模板 分流 编排 规则 策略组 clash loon surge",
  "/subcription/servers": "server vps xray vless reality hysteria warp 出口 自建 实例 部署",
  "/subcription/relays": "relay 中转 网关 端口转发 入口",
  "/monitor/index": "monitor agent 监控 探针 遥测 升级 负载",
  "/monitor/workspace": "workspace ops bbr udp terminal ssh files docker 内核 安全 防火墙 日志 终端 文件 容器",
  "/monitor/user-agent": "user-agent clash mihomo verge nat stun udp 本机 探针 策略组 体检",
  "/subcription/diagnostic": "diagnostic unlock traceroute throughput 诊断 解锁 路由 追踪 吞吐 测速 三网",
  "/monitor/website": "website traffic 流量 排行 网站 统计",
  "/system/users": "users member role 成员 权限 角色 账号",
  "/system/settings": "settings webdav backup restore api token audit shortlink 系统 设置 备份 恢复 短链 审计",
};

interface DeepActionDef {
  id: string;
  label: string;
  hint: string;
  requiredPath: string;
  target: { path: string; query?: Record<string, string> };
  keywords: string;
  iconKey: keyof CommandCatalogIcons;
  badge?: string;
}

const DEEP_ACTIONS: DeepActionDef[] = [
  {
    id: "action:kernel-ops",
    label: "内核调优、BBR 与内核升级",
    hint: "打开主机工作台 · 内核与安全（BBR / UDP 缓冲区 / 一键升级）",
    requiredPath: "/monitor/workspace",
    target: { path: "/monitor/workspace", query: { tab: "ops" } },
    keywords: "bbr udp rmem wmem sysctl kernel ops 内核 调优 升级 缓冲区 加速",
    iconKey: "ops",
    badge: "主机工作台",
  },
  {
    id: "action:security-firewall",
    label: "安全防护、防火墙与实时日志",
    hint: "打开主机工作台 · 内核与安全（防火墙 / Fail2ban / 服务日志）",
    requiredPath: "/monitor/workspace",
    target: { path: "/monitor/workspace", query: { tab: "ops" } },
    keywords: "firewall ufw nftables fail2ban logs security 防火墙 安全 日志 ssh 拦截",
    iconKey: "ops",
    badge: "主机工作台",
  },
  {
    id: "action:webshell",
    label: "WebShell 主机终端",
    hint: "在浏览器中直接打开 VPS 交互式终端",
    requiredPath: "/monitor/workspace",
    target: { path: "/monitor/workspace", query: { tab: "terminal" } },
    keywords: "ssh terminal webshell shell 终端 命令行 控制台",
    iconKey: "terminal",
    badge: "主机工作台",
  },
  {
    id: "action:server-files",
    label: "主机文件管理",
    hint: "浏览、编辑、上传或下载 VPS 文件",
    requiredPath: "/monitor/workspace",
    target: { path: "/monitor/workspace", query: { tab: "files" } },
    keywords: "files sftp editor upload download 文件 管理 编辑 上传 下载",
    iconKey: "files",
    badge: "主机工作台",
  },
  {
    id: "action:server-docker",
    label: "Docker 容器管理",
    hint: "查看容器状态、日志与启停控制",
    requiredPath: "/monitor/workspace",
    target: { path: "/monitor/workspace", query: { tab: "docker" } },
    keywords: "docker container compose image 容器 镜像 重启",
    iconKey: "docker",
    badge: "主机工作台",
  },
  {
    id: "action:clash-console",
    label: "本机 Clash 控制台与 UDP/NAT 检测",
    hint: "切换策略组、3 秒网络体检、STUN NAT 检测与重载订阅",
    requiredPath: "/monitor/user-agent",
    target: { path: "/monitor/user-agent", query: { tab: "clash" } },
    keywords: "clash mihomo verge udp nat stun reload 3秒体检 策略组 节点测速 更新订阅 切换节点",
    iconKey: "clash",
    badge: "本机联动",
  },
  {
    id: "action:agent-direct",
    label: "本机 Agent 设备管理与直连实测",
    hint: "安装命令、版本升级、直连延迟实测与订阅重排",
    requiredPath: "/monitor/user-agent",
    target: { path: "/monitor/user-agent", query: { tab: "direct" } },
    keywords: "agent probe 探针 设备 安装命令 直连 实测 延迟 排序 升级",
    iconKey: "clash",
    badge: "本机联动",
  },
  {
    id: "action:pinned-rules",
    label: "置顶分流规则（RustDesk / 自定义域名）",
    hint: "进入订阅链接编辑自定义域名/IP 置顶分流与策略组",
    requiredPath: "/subcription/subs",
    target: { path: "/subcription/subs" },
    keywords: "rustdesk pinned custom rules 置顶 规则 分流 自定义域名 ip 订阅",
    iconKey: "sub",
    badge: "订阅",
  },
  {
    id: "action:template-builder",
    label: "可视化分流编排",
    hint: "调整日常使用 / AI / 自建服务等策略组与分流规则",
    requiredPath: "/template/builder",
    target: { path: "/template/builder", query: { tab: "builder" } },
    keywords: "builder 策略组 分流 编排 ai 自建服务 日常使用",
    iconKey: "rules",
    badge: "模板与规则",
  },
  {
    id: "action:template-list",
    label: "编辑客户端配置模板",
    hint: "管理 Clash / Loon / Surge 智能模板文件",
    requiredPath: "/template/builder",
    target: { path: "/template/builder", query: { tab: "list" } },
    keywords: "template list clash loon surge yaml conf 配置模板",
    iconKey: "rules",
    badge: "模板与规则",
  },
  {
    id: "action:rule-repo",
    label: "规则仓库与规则源",
    hint: "维护上游规则集同步与自定义规则目录",
    requiredPath: "/template/builder",
    target: { path: "/template/builder", query: { tab: "rules" } },
    keywords: "rules repo provider 规则仓库 规则源 规则集",
    iconKey: "rules",
    badge: "模板与规则",
  },
  {
    id: "action:diag-unlock",
    label: "流媒体 / AI 解锁与三网可达",
    hint: "检测 ChatGPT、Claude、Gemini、Netflix 解锁与国内三网连通性",
    requiredPath: "/subcription/diagnostic",
    target: { path: "/subcription/diagnostic", query: { tab: "unlock" } },
    keywords: "unlock chatgpt claude gemini netflix disney tiktok 解锁 三网 可达性",
    iconKey: "diag",
    badge: "网络诊断",
  },
  {
    id: "action:diag-traceroute",
    label: "VPS 路由追踪",
    hint: "对比各台服务器到目标地址的逐跳链路",
    requiredPath: "/subcription/diagnostic",
    target: { path: "/subcription/diagnostic", query: { tab: "traceroute" } },
    keywords: "traceroute mtr route 路由 追踪 回程 去程 跳数",
    iconKey: "diag",
    badge: "网络诊断",
  },
  {
    id: "action:diag-throughput",
    label: "VPS 吞吐互测",
    hint: "双向带宽测速与同落地中转对比",
    requiredPath: "/subcription/diagnostic",
    target: { path: "/subcription/diagnostic", query: { tab: "throughput" } },
    keywords: "throughput iperf speedtest 吞吐 测速 带宽 中转对比",
    iconKey: "diag",
    badge: "网络诊断",
  },
  {
    id: "action:warp-server",
    label: "WARP 出口与自建实例",
    hint: "管理自有服务器 xray-core 部署与 Cloudflare WARP 出口",
    requiredPath: "/subcription/servers",
    target: { path: "/subcription/servers" },
    keywords: "warp cloudflare xray vless reality hy2 hysteria 出口 自建 实例",
    iconKey: "server",
    badge: "服务器",
  },
  {
    id: "action:webdav-backup",
    label: "WebDAV 自动备份与恢复",
    hint: "配置定时备份、立即同步、恢复快照与 API 令牌",
    requiredPath: "/system/settings",
    target: { path: "/system/settings" },
    keywords: "webdav backup restore snapshot api token shortlink 备份 恢复 令牌 短链",
    iconKey: "settings",
    badge: "系统",
  },
];

export function buildCommandCatalog(
  options: BuildCommandCatalogOptions
): CommandItem[] {
  const {
    navigation,
    hosts,
    isAdmin,
    isDark,
    icons = {},
    navigate,
    toggleTheme,
    openTasks,
    logout,
  } = options;

  const permittedLeaves = flattenNavigation(navigation);
  const permittedPaths = new Set(permittedLeaves.map((item) => item.path));

  const quickActions: CommandItem[] = DEEP_ACTIONS.filter((def) =>
    permittedPaths.has(def.requiredPath)
  ).map((def) => ({
    id: def.id,
    label: def.label,
    group: "高频功能直达",
    hint: def.hint,
    badge: def.badge,
    icon: icons[def.iconKey],
    keywords: def.keywords,
    run: () => navigate(def.target),
  }));

  const pageCommands: CommandItem[] = navigation.flatMap((group) =>
    flattenNavigation([group]).map((item) => ({
      id: `page:${item.path}`,
      label: item.label,
      group: "页面与工作台",
      hint: item.hint,
      badge: group.label !== item.label ? group.label : undefined,
      icon: item.icon,
      keywords: `${item.path} ${group.label} ${item.hint || ""} ${ROUTE_KEYWORDS[item.path] || ""}`,
      run: () => navigate(item.path),
    }))
  );

  const hostCommands: CommandItem[] = [];
  if (permittedPaths.has("/monitor/workspace")) {
    for (const host of hosts) {
      if (host.hidden) continue;
      const statusBadge = host.online ? "在线" : "离线";
      const baseKeywords = `${host.name} ${host.group || ""} ${host.sshHost || ""} ${statusBadge}`;
      hostCommands.push(
        {
          id: `host:${host.id}:ops`,
          label: `${host.name} · 内核与安全`,
          group: "主机直达",
          hint: "BBR 调优、UDP 缓冲区、防火墙、内核升级与实时日志",
          badge: statusBadge,
          icon: icons.ops,
          keywords: `${baseKeywords} bbr udp sysctl 内核 防火墙 日志 升级 ops kernel`,
          run: () =>
            navigate({
              path: "/monitor/workspace",
              query: { id: String(host.id), tab: "ops" },
            }),
        },
        {
          id: `host:${host.id}:terminal`,
          label: `${host.name} · WebShell 终端`,
          group: "主机直达",
          hint: "直达该主机交互式终端（支持切换文件与 Docker）",
          badge: statusBadge,
          icon: icons.terminal,
          keywords: `${baseKeywords} ssh terminal shell 终端 文件 docker`,
          run: () =>
            navigate({
              path: "/monitor/workspace",
              query: { id: String(host.id), tab: "terminal" },
            }),
        }
      );
    }
  }

  const systemCommands: CommandItem[] = [
    {
      id: "sys:theme",
      label: isDark ? "切换到浅色主题" : "切换到深色主题",
      group: "账号与界面",
      hint: "切换全局浅色 / 深色外观",
      icon: icons.theme,
      keywords: "theme dark light appearance 主题 浅色 深色 夜间 模式",
      run: toggleTheme,
    },
    ...(isAdmin
      ? [
          {
            id: "sys:tasks",
            label: "查看测试任务",
            group: "账号与界面",
            hint: "打开后台节点测速与诊断任务队列",
            icon: icons.tasks,
            keywords: "tasks queue speedtest 测速 任务 队列 进度",
            run: openTasks,
          },
        ]
      : []),
    {
      id: "sys:password",
      label: "修改密码",
      group: "账号与界面",
      hint: "更新当前登录账户密码",
      icon: icons.password,
      keywords: "password security 密码 安全 修改",
      run: () => navigate("/system/user/set"),
    },
    {
      id: "sys:logout",
      label: "退出登录",
      group: "账号与界面",
      hint: "退出当前账号并返回登录页",
      icon: icons.logout,
      keywords: "logout signout exit 退出 登出",
      run: logout,
    },
  ];

  return [
    ...quickActions,
    ...hostCommands,
    ...pageCommands,
    ...systemCommands,
  ];
}
