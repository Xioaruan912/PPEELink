import request from "@/utils/request";
import type { ServerUnlockReport } from "@/api/proxy";

export interface MonitorMetric {
  id: number;
  monitorId: number;
  collectedAt: string;
  cpuPercent: number;
  memUsed: number;
  memTotal: number;
  swapUsed: number;
  swapTotal: number;
  diskUsed: number;
  diskTotal: number;
  load1: number;
  load5: number;
  load15: number;
  uptime: number;
  netInSpeed: number;
  netOutSpeed: number;
  transferIn: number;
  transferOut: number;
  tcpConns: number;
  udpConns: number;
  processCount: number;
}

export interface MonitorItem {
  id: number;
  name: string;
  group: string;
  note: string;
  enabled: boolean;
  hidden: boolean;
  os: string;
  arch: string;
  version: string;
  /** 完整性校验值，仅用于升级确认，不作为展示版本号。 */
  agentHash?: string;
  agentVersion?: string;
  latestAgentVersion?: string;
  agentUpdateRequested?: boolean;
  agentUpdateError?: string;
  agentUpdateAvailable?: boolean;
  agentUpdateConfirmed?: boolean;
  agentUpgradeable?: boolean;
  ownsAgent?: boolean;
  removing?: boolean;
  lastSeenAt?: string | null;
  createdAt: string;
  online: boolean;
  sshConfigured: boolean;
  proxyServerId?: number | null;
  linked?: boolean;
  terminalEnabled?: boolean;
  filesEnabled?: boolean;
  dockerEnabled?: boolean;
  allowAutoUpdate?: boolean;
  autoFirewall?: boolean;
  websiteTrafficEnabled?: boolean;
  unlock?: ServerUnlockReport;
  sshHost: string;
  sshPort: number;
  sshUser: string;
  latest?: MonitorMetric;
  check?: { total: number; success: number; checkedAt?: string | null };
}

export interface MonitorDetail {
  monitor: {
    id: number;
    name: string;
    group: string;
    note: string;
    os: string;
    arch: string;
    version: string;
    lastSeenAt?: string | null;
    sshHost: string;
    sshPort: number;
    sshUser: string;
  };
  online: boolean;
  sshConfigured: boolean;
  latest?: MonitorMetric;
  metrics: MonitorMetric[];
  range: string;
}

export function getMonitors() {
  return request<{
    items: MonitorItem[];
    agentVersion: string;
    summary: { total: number; online: number; offline: number };
  }>({ url: "/api/v1/monitors/list", method: "get" });
}

export function addMonitor(data: {
  name: string;
  group: string;
  note: string;
}) {
  return request<{ id: number; name: string; token: string; install: string }>({
    url: "/api/v1/monitors/add",
    method: "post",
    data,
  });
}

export function updateMonitorAgent(id: number, cancel = false) {
  return request({
    url: "/api/v1/monitors/update-agent",
    method: "post",
    data: { id, cancel },
  });
}

export function deleteMonitor(id: number) {
  return request<{ pending?: boolean }>({
    url: "/api/v1/monitors/delete",
    method: "post",
    data: { id },
  });
}

export function resetMonitorToken(id: number) {
  return request<{ token: string; install: string }>({
    url: "/api/v1/monitors/reset-token",
    method: "post",
    data: { id },
  });
}

export function getMonitorDetail(id: number, range = "24h") {
  return request<MonitorDetail>({
    url: "/api/v1/monitors/detail",
    method: "get",
    params: { id, range },
  });
}

export function saveMonitorSSH(data: {
  id: number;
  host: string;
  port: number;
  user: string;
  password: string;
}) {
  return request({
    url: "/api/v1/monitors/ssh/save",
    method: "post",
    data,
  });
}

export function getMonitorSSHTicket(id: number, sessionId: string) {
  return request<{ ticket: string; expiresIn: number }>({
    url: "/api/v1/monitors/ssh/ticket",
    method: "post",
    data: { id, sessionId },
  });
}

export interface TerminalSession {
  id: string;
  name: string;
  createdAt: number;
  attached: number;
}
export const getTerminalSessions = (id: number) =>
  request<{
    supported: boolean;
    ready: boolean;
    error?: string;
    sessions: TerminalSession[];
  }>({
    url: "/api/v1/monitors/ssh/sessions",
    method: "get",
    params: { id },
    timeout: 15000,
  });
export const createTerminalSession = (id: number, name: string) =>
  request<TerminalSession>({
    url: "/api/v1/monitors/ssh/sessions",
    method: "post",
    params: { id },
    data: { name },
  });
export const endTerminalSession = (id: number, sessionId: string) =>
  request({
    url: "/api/v1/monitors/ssh/sessions",
    method: "delete",
    params: { id, sessionId },
  });
export const prepareTerminal = (id: number) =>
  request({
    url: "/api/v1/monitors/ssh/prepare",
    method: "post",
    params: { id },
    timeout: 250000,
  });

export interface RemoteAgentReleaseInfo {
  repo: string;
  localVersion: string;
  remoteVersion: string;
  remoteTag?: string;
  releaseUrl?: string;
  publishedAt?: string;
  hasUpdate: boolean;
  signatureRequired: boolean;
  error?: string;
}

export interface SyncAgentReleaseResult {
  version: string;
  previousVersion: string;
  tag: string;
  syncedFiles: string[];
  syncedAt: string;
}

export function getRemoteAgentRelease(refresh = false) {
  return request<RemoteAgentReleaseInfo>({
    url: "/api/v1/monitors/agent-release/remote",
    method: "get",
    params: refresh ? { refresh: "1" } : undefined,
    timeout: 20000,
  });
}

export function syncRemoteAgentRelease() {
  return request<SyncAgentReleaseResult>({
    url: "/api/v1/monitors/agent-release/sync",
    method: "post",
    timeout: 150000,
  });
}
