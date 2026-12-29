import { describe, expect, it } from "vitest";
import { buildRows, firstMountedRow, MOUNTED_ROWS } from "./logRows";
import type { ViewLine } from "./logRows";

interface Src {
  id: number;
  ts: string;
  pod: string;
  line: string;
}

// Mirrors LogViewer: every flush maps the stream's line objects to fresh
// ViewLines that point back at the same source object.
function view(src: readonly Src[]): ViewLine[] {
  return src.map((l) => ({ key: `l${l.id}`, ts: l.ts, pod: l.pod, line: l.line, src: l }));
}

function line(id: number, text: string, sec = id): Src {
  return { id, ts: new Date(Date.UTC(2026, 11, 25, 12, 0, sec)).toISOString(), pod: "api-1", line: text };
}

describe("buildRows", () => {
  it("hands back the same row object for a line that did not change", () => {
    const src = [line(1, "INFO started"), line(2, "INFO ready")];
    const first = buildRows(view(src)).rows;
    src.push(line(3, "WARN slow request"));
    const second = buildRows(view(src)).rows;

    expect(second).toHaveLength(3);
    expect(second[0]).toBe(first[0]);
    expect(second[1]).toBe(first[1]);
    expect(second[2].level).toBe("warn");
  });

  it("builds a new row when a later line changes it", () => {
    const src = [line(1, "INFO started", 1), line(2, "request failed {", 5)];
    const first = buildRows(view(src)).rows;
    expect(first[1].level).toBe("none");
    // A continuation whose severity raises the whole block to error.
    src.push({ ...line(3, "  severity: 'ERROR',", 5), ts: src[1].ts });
    const second = buildRows(view(src)).rows;

    expect(second[2].cont).toBe(true);
    expect(second[1].level).toBe("error");
    expect(second[1]).not.toBe(first[1]);
    expect(second[0]).toBe(first[0]);
  });
});

describe("firstMountedRow", () => {
  const rows = (from: number, n: number) => Array.from({ length: n }, (_, i) => ({ key: `l${from + i}` }));
  const view = { follow: false, showAll: false, anchor: null as string | null };

  it("mounts the newest rows while following", () => {
    expect(firstMountedRow(rows(0, 100), { ...view, follow: true })).toBe(0);
    expect(firstMountedRow(rows(0, MOUNTED_ROWS + 500), { ...view, follow: true, showAll: true })).toBe(500);
  });
  it("keeps a paused reader's rows as lines arrive and old ones drop out", () => {
    expect(firstMountedRow(rows(0, MOUNTED_ROWS + 900), { ...view, anchor: "l500" })).toBe(500);
    expect(firstMountedRow(rows(300, MOUNTED_ROWS + 900), { ...view, anchor: "l500" })).toBe(200);
    expect(firstMountedRow(rows(600, MOUNTED_ROWS + 900), { ...view, anchor: "l500" })).toBe(900);
  });
  it("mounts everything once asked", () => {
    expect(firstMountedRow(rows(0, MOUNTED_ROWS + 500), { ...view, showAll: true, anchor: "l500" })).toBe(0);
  });
});
