import type { QueryClient } from "@tanstack/react-query";

// Polling cadence for project and service views. Idle views refresh every
// 30s; while a build or rollout is in flight they refresh every 5s. Hidden
// tabs don't poll at all (TanStack's refetchIntervalInBackground is false).
export const IDLE_POLL_MS = 30_000;
export const BUSY_POLL_MS = 5_000;
// Lists that change only when someone edits them (env groups, crons,
// revisions, staged edits, an idle env's drift). An edit made here
// invalidates them at once; the poll only catches the CLI or another tab.
export const SLOW_POLL_MS = 120_000;
// Status that changes on its own but rarely matters to the second: uptime,
// "needs you", the notification bell, the node list.
export const STATUS_POLL_MS = 60_000;

const BUILD_IN_FLIGHT = new Set(["queued", "pending", "running", "deploying"]);
const ENV_TRANSITIONAL = new Set(["building", "deploying", "crashlooping", "degraded"]);

function field(v: unknown, key: string): unknown {
  return typeof v === "object" && v !== null && key in v ? (v as Record<string, unknown>)[key] : undefined;
}

function lower(v: unknown): string {
  return typeof v === "string" ? v.toLowerCase() : "";
}

function buildBusy(build: unknown): boolean {
  return BUILD_IN_FLIGHT.has(lower(field(build, "status")));
}

function envBusy(env: unknown): boolean {
  return ENV_TRANSITIONAL.has(lower(field(field(env, "status"), "state")));
}

// projectBusy reports whether anything already cached for the project says a
// build or rollout is in flight: the describe payload, the env list, a
// service's build list or the latest-builds map.
export function projectBusy(qc: QueryClient, project: string): boolean {
  if (!project) return false;
  for (const q of qc.getQueryCache().findAll({ queryKey: ["projects", project] })) {
    const key = q.queryKey;
    const data = q.state.data;
    if (key.length === 2) {
      const envs = field(data, "environments");
      if (Array.isArray(envs) && envs.some(envBusy)) return true;
    } else if (key.length === 3 && key[2] === "envs") {
      if (Array.isArray(data) && data.some(envBusy)) return true;
    } else if (key.length === 5 && key[2] === "services" && key[4] === "builds") {
      if (Array.isArray(data) && buildBusy(data[0])) return true;
    } else if (key[2] === "builds" && key[3] === "latest") {
      if (typeof data === "object" && data !== null && Object.values(data).some(buildBusy)) return true;
    }
  }
  return false;
}

export function projectPollMs(qc: QueryClient, project: string, busy = false): number {
  return busy || projectBusy(qc, project) ? BUSY_POLL_MS : IDLE_POLL_MS;
}

// projectSlowPollMs is projectPollMs for edit-only data: fast while work is
// in flight, SLOW_POLL_MS otherwise.
export function projectSlowPollMs(qc: QueryClient, project: string, busy = false): number {
  return busy || projectBusy(qc, project) ? BUSY_POLL_MS : SLOW_POLL_MS;
}
