// Phases the updater writes once it has stopped working on a rollout.
// rolled-back / rollback-failed come from the operator health gate.
const TERMINAL_PHASES = new Set(["", "done", "failed", "rolled-back", "rollback-failed"]);

export function isUpdateInFlight(phase: string | undefined): boolean {
  return !TERMINAL_PHASES.has(phase ?? "");
}

// The server rolls first, so an update can stop with the server on the latest
// version and the activator or operator behind. Update isn't offered then.
export function canRetryUpdate(needsUpdate: boolean, phase: string | undefined): boolean {
  return !needsUpdate && (phase === "failed" || phase === "rolled-back" || phase === "rollback-failed");
}

// The server holds a new release back for a day before it offers the Update
// button (waitUntil). waitLeft is how long that still runs ("23 h", "40 min"),
// "" once it is over, or null when nothing is waiting.
export function waitLeft(waitUntil: string | undefined, now: number = Date.now()): string | null {
  if (!waitUntil) return null;
  const ms = new Date(waitUntil).getTime() - now;
  if (Number.isNaN(ms)) return null;
  if (ms <= 0) return "";
  const min = Math.ceil(ms / 60_000);
  return min >= 90 ? `${Math.round(min / 60)} h` : `${min} min`;
}

export function updateHeadline(v: { latest: string; canAutoUpgrade: boolean; waitUntil?: string }, now: number = Date.now()): string {
  if (v.canAutoUpgrade) return `Update available: ${v.latest}`;
  const left = waitLeft(v.waitUntil, now);
  if (left === null) return `Update available: ${v.latest} (manual upgrade required)`;
  return `Update available: ${v.latest} (the Update button appears ${left ? `in ${left}` : "at the next check"})`;
}
