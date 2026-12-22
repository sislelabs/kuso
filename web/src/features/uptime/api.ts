import { api } from "@/lib/api-client";
import { isProductionGroup } from "@/lib/env-group";
import { formatLatency } from "@/lib/format";
import type { KusoEnvironmentSummary } from "@/types/projects";

// Mirrors uptime.ServiceStatus (server-go/internal/uptime/status.go).
export type UptimeState = "up" | "failing" | "down" | "paused" | "disabled" | "pending";

export interface UptimeServiceStatus {
  // Short service name (project prefix stripped server-side).
  service: string;
  env: string;
  state: UptimeState | string;
  reason?: string;
  since?: string;
  lastCheckedAt?: string;
  latencyMs?: number;
  statusCode?: number;
  error?: string;
  url: string;
  // Last check is old: state is last-known, not current.
  stale?: boolean;
}

export interface ProjectUptime {
  // false = the checker is switched off instance-wide.
  enabled: boolean;
  services: UptimeServiceStatus[] | null;
}

export async function getProjectUptime(project: string): Promise<ProjectUptime> {
  return api<ProjectUptime>(`/api/projects/${encodeURIComponent(project)}/uptime`);
}

// Every project the caller can see, in one request.
export interface FleetUptimeResponse {
  enabled: boolean;
  projects: Record<string, UptimeServiceStatus[]>;
}

export async function getFleetUptime(): Promise<FleetUptimeResponse> {
  return api<FleetUptimeResponse>("/api/uptime");
}

// projectUptimeOf is one project's slice of the fleet read.
export function projectUptimeOf(fleet: FleetUptimeResponse | undefined, project: string): ProjectUptime | undefined {
  const services = fleet?.projects[project];
  return fleet && services ? { enabled: fleet.enabled, services } : undefined;
}

export interface UptimeSummary {
  up: number;
  failing: number;
  down: number;
  // Paused, disabled or not checked yet: not counted in `checked`.
  other: number;
  // Checks that are enabled and have a result: the "N/M up" denominator.
  checked: number;
}

export function summarizeUptime(services: UptimeServiceStatus[]): UptimeSummary {
  const out: UptimeSummary = { up: 0, failing: 0, down: 0, other: 0, checked: 0 };
  for (const s of services) {
    if (s.state === "up") out.up++;
    else if (s.state === "failing") out.failing++;
    else if (s.state === "down") out.down++;
    else out.other++;
  }
  out.checked = out.up + out.failing + out.down;
  return out;
}

export type UptimeViewState = "up" | "failing" | "down" | "paused" | "not_set_up" | "unknown";

// One reading of a service's uptime ping (not the pod health-check probe), shared by the overlay strip,
// the Deployments badge and the canvas summary.
export interface UptimeView {
  state: UptimeViewState;
  latencyMs?: number;
  // "OK · 4 ms", "Failing", "Down", "Paused", "Not set up", …
  label: string;
  stale: boolean;
}

// The server pauses the ping when there's nothing meant to answer it; a
// service that never deployed isn't "paused", it's not deployed.
function pausedLabel(reason: string | undefined): string {
  switch (reason) {
    case "no-image":
    case "no-deployment":
      return "Not deployed";
    case "stopped":
      return "Stopped";
    case "maintenance":
      return "Maintenance";
    case "asleep":
      return "Asleep";
    default:
      return "Paused";
  }
}

export function uptimeView(s: UptimeServiceStatus | undefined): UptimeView {
  if (!s) return { state: "not_set_up", label: "Not set up", stale: false };
  const stale = !!s.stale;
  const suffix = "";
  switch (s.state) {
    case "up":
      return {
        state: "up",
        latencyMs: s.latencyMs,
        label: `OK${s.latencyMs ? ` · ${formatLatency(s.latencyMs)}` : ""}${suffix}`,
        stale,
      };
    case "failing":
      return { state: "failing", label: `Failing${suffix}`, stale };
    case "down":
      return { state: "down", label: `Down${suffix}`, stale };
    case "paused":
      return { state: "paused", label: pausedLabel(s.reason), stale };
    case "disabled":
      return { state: "paused", label: "Off", stale };
    case "pending":
      return { state: "unknown", label: "Waiting for first check", stale };
    default:
      return { state: "unknown", label: "Unknown", stale };
  }
}

// settledUptime drops a failing answer from before the current pods were
// ready: "down" next to "Live" is the last check of the version they
// replaced, and the next check is at most a minute away.
export function settledUptime(
  s: UptimeServiceStatus | undefined,
  rolloutCompletedAt: string | undefined,
): UptimeServiceStatus | undefined {
  if (!s || (s.state !== "down" && s.state !== "failing")) return s;
  const checked = Date.parse(s.lastCheckedAt ?? "");
  const rolled = Date.parse(rolloutCompletedAt ?? "");
  return Number.isFinite(checked) && Number.isFinite(rolled) && checked < rolled ? undefined : s;
}

// uptimeCheckOf finds the check that pings this env. Only production envs are
// checked. undefined = nothing is known: no check, the checker is off, or the
// read failed.
export function uptimeCheckOf(
  uptime: ProjectUptime | null | undefined,
  service: string,
  env: KusoEnvironmentSummary | undefined,
): UptimeServiceStatus | undefined {
  if (!uptime?.enabled || !env) return undefined;
  const checks = uptime.services ?? [];
  return (
    checks.find((c) => c.env === env.metadata.name) ??
    (isProductionGroup(env) ? checks.find((c) => c.service === service) : undefined)
  );
}

export interface UptimeProblem {
  // down: it doesn't answer. confirming: a check just failed and is being
  // repeated. unknown: it didn't answer last time, and nothing has asked since.
  kind: "down" | "confirming" | "unknown";
  detail: string;
}

// uptimeProblem is what a check says against a service that otherwise looks
// up. undefined when it says nothing: passing, paused, off, never run, about
// the version before this one, or failing only while new pods start.
export function uptimeProblem(
  check: UptimeServiceStatus | undefined,
  rolloutCompletedAt: string | undefined,
): UptimeProblem | undefined {
  const c = settledUptime(check, rolloutCompletedAt);
  if (!c || (c.state !== "down" && c.state !== "failing") || c.reason === "rolling-out") return undefined;
  const why = c.error || (c.statusCode ? `HTTP ${c.statusCode}` : "");
  const because = why ? ` (${why})` : "";
  if (c.stale) return { kind: "unknown", detail: `Its last uptime check failed${because} and it hasn't been checked since` };
  if (c.state === "failing" && c.reason === "confirming") {
    return { kind: "confirming", detail: `An uptime check just failed${because}; checking again` };
  }
  return { kind: "down", detail: `Its uptime check fails${because}` };
}
