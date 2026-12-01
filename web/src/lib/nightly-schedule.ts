// A nightly cron expression whose minute depends on key, so schedules people
// leave at the suggestion don't all start in the same second.
export function nightlySchedule(key: string, hour: number, spreadMinutes = 120): string {
  let h = 0x811c9dc5;
  for (const c of new TextEncoder().encode(key)) h = Math.imul(h ^ c, 0x01000193) >>> 0;
  const m = hour * 60 + (h % spreadMinutes);
  return `${m % 60} ${Math.floor(m / 60)} * * *`;
}
