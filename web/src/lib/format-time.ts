// Absolute times and schedules, always with the zone they're in, so a
// cron at "23:00" or a log window "09:00–10:00" can't be read in the
// wrong timezone. Relative times stay in lib/format.ts (relativeTime).

import { expandMacro } from "./cron-macros";

export interface AbsoluteTimeOptions {
  // "UTC" for things that run on server time (cron schedules); the
  // viewer's zone otherwise.
  timeZone?: "UTC" | "local";
  // Include the date (default true).
  date?: boolean;
  seconds?: boolean;
  // Append the zone name (default true). Off for the first half of a
  // range whose second half carries it.
  zone?: boolean;
}

function zoneName(d: Date, timeZone: string | undefined): string {
  if (timeZone === "UTC") return "UTC";
  const part = new Intl.DateTimeFormat("en-US", { timeZone, timeZoneName: "short" })
    .formatToParts(d)
    .find((p) => p.type === "timeZoneName");
  return part?.value ?? "";
}

// formatAbsoluteTime: "Nov 9, 23:00 UTC" / "Nov 9, 09:55 GMT+2".
export function formatAbsoluteTime(input: string | number | Date, opts: AbsoluteTimeOptions = {}): string {
  const d = input instanceof Date ? input : new Date(input);
  if (Number.isNaN(d.getTime())) return typeof input === "string" ? input : "";
  const timeZone = opts.timeZone === "UTC" ? "UTC" : undefined;
  const parts = new Intl.DateTimeFormat("en-US", {
    timeZone,
    month: opts.date === false ? undefined : "short",
    day: opts.date === false ? undefined : "numeric",
    hour: "2-digit",
    minute: "2-digit",
    second: opts.seconds ? "2-digit" : undefined,
    hourCycle: "h23",
  }).format(d);
  return opts.zone === false ? parts : `${parts} ${zoneName(d, timeZone)}`.trim();
}

// formatTimeRange: "Nov 9, 09:00 – 10:30 GMT+2", the zone named once.
export function formatTimeRange(from: string | Date, to: string | Date, opts: Omit<AbsoluteTimeOptions, "zone"> = {}): string {
  const a = new Date(from);
  const b = new Date(to);
  const day = new Intl.DateTimeFormat("en-US", { timeZone: opts.timeZone === "UTC" ? "UTC" : undefined, dateStyle: "short" });
  const sameDay = day.format(a) === day.format(b);
  // The end repeats the date only when the range crosses midnight.
  const endDate = opts.date === false ? false : !sameDay;
  return `${formatAbsoluteTime(a, { ...opts, zone: false })} – ${formatAbsoluteTime(b, { ...opts, date: endDate })}`;
}

const DAYS = ["Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"];

function ordinal(n: number): string {
  const s = n % 100 >= 11 && n % 100 <= 13 ? "th" : (["th", "st", "nd", "rd"][n % 10] ?? "th");
  return `${n}${s}`;
}

// describeCron turns a 5-field cron (kuso schedules run in UTC) into
// words: "Daily at 23:00 UTC", "Mondays at 09:30 UTC", "Every 15 minutes".
// Shapes it doesn't recognise come back as the expression plus "(UTC)".
export function describeCron(expr: string): string {
  const s = expr.trim();
  if (!s) return "—";
  const f = expandMacro(s).split(/\s+/);
  if (f.length !== 5) return s;
  const [mn, hr, dom, mo, dow] = f;
  const int = (v: string, lo: number, hi: number) => /^\d+$/.test(v) && +v >= lo && +v <= hi;
  const pad = (v: string) => v.padStart(2, "0");
  const at = () => `${pad(hr)}:${pad(mn)} UTC`;
  // Cron starts counting again every hour (or day), so only a step that
  // divides it evenly runs "every N".
  const step = (v: string, of: number) => {
    const n = Number(/^\*\/(\d+)$/.exec(v)?.[1]);
    return n >= 1 && of % n === 0 ? n : 0;
  };

  if (mo !== "*") return `${s} (UTC)`;
  if (step(mn, 60) && hr === "*" && dom === "*" && dow === "*") {
    const n = step(mn, 60);
    if (n === 60) return "Hourly at :00";
    return n === 1 ? "Every minute" : `Every ${n} minutes`;
  }
  if (mn === "*" && hr === "*" && dom === "*" && dow === "*") return "Every minute";
  if (int(mn, 0, 59) && hr === "*" && dom === "*" && dow === "*") return `Hourly at :${pad(mn)}`;
  if (int(mn, 0, 59) && step(hr, 24) && dom === "*" && dow === "*") {
    const n = step(hr, 24);
    if (n === 1) return `Hourly at :${pad(mn)}`;
    if (n === 24) return `Daily at 00:${pad(mn)} UTC`;
    return `Every ${n} hours at :${pad(mn)} (UTC)`;
  }
  if (!int(mn, 0, 59) || !int(hr, 0, 23)) return `${s} (UTC)`;
  if (dom === "*" && dow === "*") return `Daily at ${at()}`;
  if (dom === "*" && (dow === "1-5" || dow.toUpperCase() === "MON-FRI")) return `Weekdays at ${at()}`;
  if (dom === "*" && (dow === "0,6" || dow === "6,0")) return `Weekends at ${at()}`;
  if (dom === "*" && int(dow, 0, 7)) return `${DAYS[+dow % 7]}s at ${at()}`;
  if (int(dom, 1, 31) && dow === "*") return `Monthly on the ${ordinal(+dom)} at ${at()}`;
  return `${s} (UTC)`;
}

// formatUtcDay labels a server day bucket ("Dec 24"). Buckets start at UTC
// midnight, so the viewer's zone would name the day before west of UTC.
export function formatUtcDay(input: string | Date): string {
  return new Date(input).toLocaleDateString(undefined, { month: "short", day: "numeric", timeZone: "UTC" });
}
