import request from "@/utils/request";

export type ImportStatus =
  | "waiting"
  | "served"
  | "served_fallback"
  | "incompatible"
  | "failed"
  | "unavailable";

export interface ImportDiagnostic {
  id: string;
  status: ImportStatus;
  expiresAt: string;
}

const url = "/api/v1/subcription/import-diagnostic";

export function startImportDiagnostic(
  subscriptionId: number,
  client: string,
  signal: AbortSignal
): Promise<{ data: ImportDiagnostic }> {
  return request({ url, method: "post", data: { subscriptionId, client }, signal });
}

export function checkImportDiagnostic(
  subscriptionId: number,
  id: string,
  signal: AbortSignal,
  method: "get" | "delete" = "get"
): Promise<{ data: ImportDiagnostic }> {
  return request({
    url,
    method,
    headers: {
      "X-PPEELink-Subscription-ID": String(subscriptionId),
      "X-PPEELink-Import-Check": id,
    },
    signal,
  });
}
