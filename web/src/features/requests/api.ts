import { api } from "@/lib/api-client";

// One stored HTTP request (GET .../services/{s}/requests).
export interface HTTPRequest {
  id: number;
  ts: string;
  service: string;
  env: string;
  host: string;
  method: string;
  path: string;
  status: number;
  durationMs: number;
  bytes: number;
  sampled?: boolean;
}

export interface RequestCollection {
  enabled: boolean;
  reason?: "disabled" | "access-log-off" | "unknown";
  errorsOnly?: boolean;
  slowMs: number;
  sampleEvery: number;
  maxPerMin: number;
}

export interface RequestPage {
  requests: HTTPRequest[];
  // Only on the newest page.
  collection?: RequestCollection;
  nextBeforeId?: number;
}

export interface RequestFilters {
  since: string;
  env: string;
  status: string;
  method: string;
  path: string;
  minMs: number;
}

export function requestQuery(f: RequestFilters, beforeId?: number): string {
  const sp = new URLSearchParams({ since: f.since, limit: "100" });
  if (f.env) sp.set("env", f.env);
  if (f.status) sp.set("status", f.status);
  if (f.method) sp.set("method", f.method);
  if (f.path.trim()) sp.set("path", f.path.trim());
  if (f.minMs > 0) sp.set("minMs", String(f.minMs));
  if (beforeId) sp.set("beforeId", String(beforeId));
  return sp.toString();
}

export async function listRequests(
  project: string,
  service: string,
  f: RequestFilters,
  beforeId?: number,
): Promise<RequestPage> {
  const res = await api<RequestPage>(
    `/api/projects/${encodeURIComponent(project)}/services/${encodeURIComponent(service)}/requests?${requestQuery(f, beforeId)}`,
  );
  return { ...res, requests: res.requests ?? [] };
}

// Where an operator reads how to turn recording on.
export const REQUEST_LOG_DOC = "https://github.com/sislelabs/kuso/blob/main/docs/REQUEST_LOG.md";

// collectionNote explains a list that is empty or partial by design.
export function collectionNote(c: RequestCollection | undefined): string | null {
  if (!c) return null;
  if (c.enabled) {
    return c.errorsOnly
      ? "Traefik logs only errors and slow requests, so successful ones aren't recorded."
      : null;
  }
  switch (c.reason) {
    case "disabled":
      return "Request recording is off on this instance (KUSO_REQUEST_LOG=off on kuso-server).";
    case "access-log-off":
      return "No new requests are recorded: Traefik's access log is off. Turning it on restarts the Traefik pods once.";
    default:
      return "Couldn't tell whether requests are being recorded on this instance.";
  }
}
