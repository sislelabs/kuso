// Turns the raw tail or archive lines into the rows the viewer renders.
// Pure (no React) so the reuse of unchanged rows can be tested.
import { foldBlocks } from "./logLevel";
import { detectLevel, isCollectorNote, parseJsonLine, sortByTime, splitLeadingTimestamp, stripAnsi } from "./logParse";
import type { LogLevel } from "./logParse";

// One row in the viewer, from either the live tail or the archive.
export interface ViewLine {
  key: string;
  id?: number; // archive id (absent for live lines)
  ts: string;
  pod: string;
  line: string;
  stream?: string;
  service?: string;
  env?: string;
  // ts is only the arrival time (live frame without a real timestamp).
  approx?: boolean;
  // Replayed from before the stream connected, with no time at all.
  backlog?: boolean;
  // The source object, used as the level-cache key.
  src: object;
}

export interface Row extends ViewLine {
  level: LogLevel;
  json: Record<string, unknown> | null;
  // Same pod + same instant as the previous row: a multi-line frame
  // (stack trace) split by the shipper. Inherits the head's level.
  cont: boolean;
}

// Level detection + JSON parsing is regex work; cache it per line
// object so a live flush only classifies the rows it added.
interface Parsed {
  level: LogLevel;
  json: Record<string, unknown> | null;
  // The app's own timestamp from a JSON line, when it parses.
  appTs?: string;
  // The line minus a leading ISO timestamp the app printed itself, and
  // that stamp's instant when it names its zone.
  lead?: { ts?: string; rest: string };
  // Written by the kubelet / log collector, not the app.
  note: boolean;
  plain: string;
}
const parseCache = new WeakMap<object, Parsed>();
function parsedOf(obj: object, line: string, rowHasTime: boolean): Parsed {
  let p = parseCache.get(obj);
  if (!p) {
    const json = parseJsonLine(line);
    const t = json ? (json.time ?? json.timestamp ?? json.ts ?? json["@timestamp"]) : undefined;
    const appTs = typeof t === "string" && !Number.isNaN(Date.parse(t)) ? t : undefined;
    const lead = json ? null : splitLeadingTimestamp(line, rowHasTime);
    p = {
      level: detectLevel(line),
      json,
      appTs,
      lead: lead ?? undefined,
      note: isCollectorNote(line),
      plain: stripAnsi(line),
    };
    parseCache.set(obj, p);
  }
  return p;
}

// The row built for a source line last time. Handing LogRow the same
// object keeps its memo, so a flush re-renders only the rows it changed
// rather than the whole buffer.
const rowCache = new WeakMap<object, Row>();

function sameRow(a: Row, b: Row): boolean {
  const ka = Object.keys(a) as (keyof Row)[];
  if (ka.length !== Object.keys(b).length) return false;
  return ka.every((k) => a[k] === b[k]);
}

export function buildRows(rawLines: readonly ViewLine[]): { rows: Row[]; notes: ViewLine[] } {
  const notes: ViewLine[] = [];
  const kept: { l: ViewLine; p: Parsed }[] = [];
  for (const l of rawLines) {
    const p = parsedOf(l.src, l.line, !l.approx && !l.backlog);
    // Collector notes go to their own strip, never between app lines.
    if (p.note) notes.push(l);
    else kept.push({ l, p });
  }
  // A continuation (stack frame, a printed object's fields) joins its
  // head, and the block shares its most severe level.
  const folded = foldBlocks(
    kept.map(({ l, p }) => ({ pod: l.pod, t: Date.parse(l.ts), backlog: l.backlog, level: p.level, json: !!p.json, text: p.plain })),
  );
  const built: Row[] = [];
  kept.forEach(({ l, p }, i) => {
    const f = folded[i];
    // The app's own time beats an arrival time; a precise collector
    // time is kept and the app's duplicate stamp just hidden.
    const ownTs = p.appTs ?? (l.approx || l.backlog ? p.lead?.ts : undefined);
    // A continuation takes its head's time (detail panel, copy, export
    // and sorting all read the head's instant, not a write a moment later).
    const head = f.cont ? built[f.head] : null;
    const row: Row = {
      ...l,
      line: p.lead?.rest ?? l.line,
      ts: head ? head.ts : (ownTs ?? l.ts),
      approx: head ? head.approx : ownTs ? false : l.approx,
      backlog: head ? head.backlog : ownTs ? false : l.backlog,
      level: f.level,
      cont: f.cont,
      json: p.json,
    };
    const prev = rowCache.get(l.src);
    if (prev && sameRow(prev, row)) {
      built.push(prev);
    } else {
      rowCache.set(l.src, row);
      built.push(row);
    }
  });
  return { rows: sortByTime(built), notes };
}

// Each flush of a live tail makes the browser look at every mounted row, so
// only the newest are mounted.
export const MOUNTED_ROWS = 2_000;

// firstMountedRow is the index the viewer mounts live rows from. A reader who
// scrolled up keeps the rows from `anchor` on, so nothing moves under them.
export function firstMountedRow(rows: readonly Pick<Row, "key">[], view: { follow: boolean; showAll: boolean; anchor: string | null }): number {
  const newest = Math.max(0, rows.length - MOUNTED_ROWS);
  if (view.follow || newest === 0) return newest;
  if (view.showAll) return 0;
  const at = view.anchor === null ? -1 : rows.findIndex((r) => r.key === view.anchor);
  return at === -1 ? newest : at;
}
