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
