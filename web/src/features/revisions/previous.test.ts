import { describe, expect, it } from "vitest";
import { holdsEarlierValue, isConfigChange, isCurrentValue, mergeVarSets, revertedChange, settingMoves } from "./previous";
import type { Revision } from "./api";

const when = (minutesAgo: number) => new Date(Date.UTC(2026, 10, 9, 12, 0) - minutesAgo * 60_000).toISOString();
const rev = (id: string, minutesAgo: number, snapshot: unknown, extra: Partial<Revision> = {}): Revision => ({
  id,
  project: "shop",
  kind: "service",
  name: "api",
  snapshot,
  createdAt: when(minutesAgo),
  ...extra,
});
const vars = (id: string, minutesAgo: number, undo?: string, revertOf?: string) =>
  rev(id, minutesAgo, { op: "service.envVars", envVars: [], undo, revertOf }, { undoable: !!undo });
const secret = (id: string, minutesAgo: number, undo?: string, revertOf?: string) =>
  rev(id, minutesAgo, { op: "service.envSecret", informational: true, keys: ["FOO"], undo, revertOf }, { undoable: !!undo, changedKeys: ["FOO"] });

describe("row actions", () => {
  const port = (id: string, minutesAgo: number, before?: number) =>
    rev(id, minutesAgo, { patch: { port: 80 }, ...(before ? { before: { port: before } } : {}) });

  it("the change in force is current, an older one to the same setting is not", () => {
    const list = [port("new", 1), port("old", 9), rev("files", 0.5, { patch: { files: [] } })];
    expect(isCurrentValue(list[0], list)).toBe(true);
    expect(isCurrentValue(list[1], list)).toBe(false);
  });

  it("a change elsewhere doesn't count", () => {
    const other = { ...port("other", 1), name: "web" };
    expect(isCurrentValue(port("mine", 5), [other])).toBe(true);
  });

  it("only a change that stored what it replaced can be undone", () => {
    expect(holdsEarlierValue(port("a", 1, 79))).toBe(true);
    expect(holdsEarlierValue(port("b", 1))).toBe(false);
  });
});

describe("variable changes", () => {
  it("shows a set deployed together as one row naming all of it", () => {
    const b2 = { ...secret("b2", 2, "u2"), changedKeys: ["TOKEN"] };
    const b1 = { ...vars("b1", 2.1, "u2"), changedKeys: ["FOO", "BAR"] };
    const list = [secret("c", 1, "u3"), b2, b1, vars("a", 9, "u1")];
    const merged = mergeVarSets(list);
    expect(merged.map((r) => r.id)).toEqual(["c", "b2", "a"]);
    expect(merged[1].changedKeys).toEqual(["BAR", "FOO", "TOKEN"]);
  });

  it("sees a secret write as a config change", () => {
    expect(isConfigChange(secret("s", 1))).toBe(true);
    expect(isConfigChange(rev("r", 1, { op: "service.rename", informational: true }))).toBe(false);
  });
});

// r5 ux L12: the settings undo dialog names the values it writes.
describe("settingMoves", () => {
  const snap = { patch: { port: 9090, image: { repository: "x" }, healthcheck: { path: "/up" } }, before: { port: 8080 } };
  it("lists each field the undo puts back, from and to", () => {
    expect(settingMoves(snap, true)).toEqual([
      { field: "healthcheck", from: "path: /up", to: "unset" },
      { field: "port", from: "9090", to: "8080" },
    ]);
  });
  it("lists the saved values for a revert", () => {
    expect(settingMoves(snap, false).map((m) => [m.field, m.to])).toEqual([
      ["healthcheck", "path: /up"],
      ["port", "9090"],
    ]);
  });
  // r9h UX-4: the dialog showed the files' raw JSON, contents included.
  it("names lists by their entries, not as JSON", () => {
    const files = { patch: { files: [{ path: "/hello.txt", content: "hi" }], command: ["sh", "-c", "run"] }, before: { files: [] } };
    expect(settingMoves(files, true)).toEqual([
      { field: "command", from: "sh -c run", to: "unset" },
      { field: "files", from: "/hello.txt", to: "none" },
    ]);
  });
});

describe("revertedChange", () => {
  it("names the change an undo took back, so undoing it reads as re-applying", () => {
    const bad = rev("bad-cmd", 5, { patch: { command: ["sh", "-c", "exit 1"] }, before: { command: [] } });
    const fix = rev("fix", 1, { patch: { command: [] }, before: { command: ["sh", "-c", "exit 1"] }, revertOf: "bad-cmd" });
    expect(revertedChange(fix, [fix, bad])).toEqual({ what: "the command change", at: bad.createdAt });
    expect(revertedChange(fix, [fix])).toEqual({ what: "revision bad-cmd" });
    expect(revertedChange(bad, [fix, bad])).toBeUndefined();
  });
});
