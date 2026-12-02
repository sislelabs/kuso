import type { FormState } from "./_primitives";

type SleepFields = Pick<FormState, "scaleMin" | "sleepEnabled">;

// Production sleeps with the sleep switch on, or with the older min=0.
export function sleepsWhenIdle(s: SleepFields): boolean {
  return Number(s.scaleMin) === 0 || s.sleepEnabled;
}

// Sleeping to zero and "always keep N >= 2 running" can't both hold; the
// server refuses the pair.
export function sleepConflict(s: SleepFields): boolean {
  return s.sleepEnabled && Number(s.scaleMin) >= 2;
}

// toggleSleep flips the one control. On: a floor of several instances
// drops to 1, the count it wakes with. Off: the legacy min=0 becomes 1.
export function toggleSleep<T extends SleepFields>(s: T, on: boolean): T {
  const min = Number(s.scaleMin);
  if (on) return { ...s, sleepEnabled: true, scaleMin: min >= 2 ? "1" : s.scaleMin };
  return { ...s, sleepEnabled: false, scaleMin: min === 0 ? "1" : s.scaleMin };
}
