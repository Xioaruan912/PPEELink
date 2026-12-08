import type { Probe, ProbeUpgradeReceipt } from "@/api/subcription/probe";

export interface FleetRuntimeDraft {
  autoProbe: boolean | null;
  reportPublicIp: boolean | null;
  allowClash: boolean | null;
  concurrency: number | null;
}

export function fleetTargets(probes: Probe[], selected: Set<number>) {
  return probes.filter(p => p.enabled && p.online && (!selected.size || selected.has(p.id)));
}

export function commonFleetValue<T extends boolean | number>(
  devices: Probe[], read: (device: Probe) => T
): T | null {
  const first = devices[0];
  if (!first) return null;
  const value = read(first);
  return devices.every(p => read(p) === value) ? value : null;
}

/** Omit all untouched fields. Explicit false must survive serialization. */
export function fleetRuntimePatch(draft: FleetRuntimeDraft) {
  return {
    ...(draft.autoProbe !== null && { autoProbe: draft.autoProbe }),
    ...(draft.reportPublicIp !== null && { reportPublicIp: draft.reportPublicIp }),
    ...(draft.allowClash !== null && { allowClash: draft.allowClash }),
    ...(draft.concurrency !== null && { concurrency: draft.concurrency }),
  };
}

export function pendingUpgrade(receipt?: ProbeUpgradeReceipt | null) {
  return receipt?.status === "queued" || receipt?.status === "waiting-version";
}

export function describeUpgrade(receipt?: ProbeUpgradeReceipt | null): string {
  if (!receipt) return "";
  const target = `v${receipt.targetVersion}`;
  switch (receipt.status) {
    case "queued": return "升级请求已受理，等待设备取走";
    case "waiting-version": return `已下发，等待设备上报 ${target}`;
    case "verified": return `设备已回报 ${target}`;
    case "restart-unverified": return `设备仍报告 ${target}，无法确认同版本重装`;
    case "unconfirmed":
      return receipt.deliveredAt ? "未收到目标版本回报" : "未确认设备收到升级指令";
    case "failed": return receipt.error ? `设备报告升级失败：${receipt.error}` : "设备报告升级失败";
    default: return "";
  }
}
