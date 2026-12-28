// Next run times of a cron schedule, in UTC. Reads what the server's
// cronsched package reads: 5 fields with lists, ranges and steps, month and
// weekday names, and the @hourly..@yearly macros. An expression it can't
// parse gives no runs, so callers can show it as it is.

import { expandMacro } from "./cron-macros";
import { formatAbsoluteTime } from "./format-time";

interface Field {
  min: number;
  max: number;
  names?: readonly string[];
}

const MONTHS = ["jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec"];
const WEEKDAYS = ["sun", "mon", "tue", "wed", "thu", "fri", "sat"];

const FIELDS: readonly Field[] = [
  { min: 0, max: 59 },
  { min: 0, max: 23 },
  { min: 1, max: 31 },
  { min: 1, max: 12, names: MONTHS },
  // 0 and 7 are both Sunday.
  { min: 0, max: 7, names: WEEKDAYS },
];

function parseValue(raw: string, { min, max, names }: Field): number | null {
  const named = names?.indexOf(raw.toLowerCase()) ?? -1;
  const n = named >= 0 ? named + min : /^\d+$/.test(raw) ? Number(raw) : NaN;
  return n >= min && n <= max ? n : null;
}

function parseField(spec: string, field: Field): { values: Set<number>; star: boolean } | null {
  const values = new Set<number>();
  let star = false;
  for (const part of spec.split(",")) {
    const [range, stepRaw, ...rest] = part.split("/");
    if (rest.length > 0 || (stepRaw !== undefined && !/^\d+$/.test(stepRaw))) return null;
    const step = stepRaw === undefined ? 1 : Number(stepRaw);
    if (step < 1) return null;
    let lo: number | null = field.min;
    let hi: number | null = field.max;
    if (range === "*" || range === "?") {
      if (step === 1) star = true;
    } else {
      const [from, to, ...more] = range.split("-");
      if (more.length > 0) return null;
      lo = parseValue(from, field);
      if (to !== undefined) hi = parseValue(to, field);
      // "5/20" runs from 5 to the end of the field; Kubernetes ends an open
      // weekday range at Saturday.
      else if (stepRaw === undefined || (field.names === WEEKDAYS && lo === 7)) hi = lo;
      else if (field.names === WEEKDAYS) hi = 6;
    }
    if (lo === null || hi === null || lo > hi) return null;
    for (let v = lo; v <= hi; v += step) values.add(v);
  }
  return { values, star };
}

interface Cron {
  minute: Set<number>;
  hour: Set<number>;
  dom: Set<number>;
  month: Set<number>;
  dow: Set<number>;
  domRestricted: boolean;
  dowRestricted: boolean;
}

export function parseCron(expr: string): Cron | null {
  const parts = expandMacro(expr).split(/\s+/);
  if (parts.length !== 5) return null;
  const fields = parts.map((p, i) => parseField(p, FIELDS[i]));
  const [minute, hour, dom, month, dow] = fields;
  if (!minute || !hour || !dom || !month || !dow) return null;
  if (dow.values.has(7)) dow.values.add(0);
  return {
    minute: minute.values,
    hour: hour.values,
    dom: dom.values,
    month: month.values,
    dow: dow.values,
    // When both day fields are restricted a run fires if either matches.
    domRestricted: !dom.star,
    dowRestricted: !dow.star,
  };
}

// Far enough to meet a Feb 29 on either side of a skipped leap year.
const SEARCH_DAYS = 8 * 366;

// Next `count` fire times strictly after `from` (default now), in UTC.
export function nextRuns(expr: string, count = 3, from: Date = new Date()): Date[] {
  const c = parseCron(expr);
  if (!c) return [];
  const out: Date[] = [];
  const hours = [...c.hour].sort((a, b) => a - b);
  const minutes = [...c.minute].sort((a, b) => a - b);
  for (let i = 0; i < SEARCH_DAYS && out.length < count; i++) {
    const day = new Date(Date.UTC(from.getUTCFullYear(), from.getUTCMonth(), from.getUTCDate() + i));
    const dom = c.dom.has(day.getUTCDate());
    const dow = c.dow.has(day.getUTCDay());
    const dayOk = c.domRestricted && c.dowRestricted ? dom || dow : dom && dow;
    if (!dayOk || !c.month.has(day.getUTCMonth() + 1)) continue;
    for (const h of hours) {
      for (const m of minutes) {
        const t = new Date(day.getTime() + (h * 60 + m) * 60_000);
        if (t > from && out.length < count) out.push(t);
      }
    }
  }
  return out;
}

// scheduleTitle is a tooltip: the raw expression and the next run in both zones.
export function scheduleTitle(cron: string): string {
  const next = nextRuns(cron, 1)[0];
  if (!next) return cron;
  return `${cron} · next run ${formatAbsoluteTime(next, { timeZone: "UTC" })} (${formatAbsoluteTime(next)} your time)`;
}
