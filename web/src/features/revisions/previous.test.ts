import { describe, expect, it } from "vitest";
import { isConfigChange, mergeVarSets, planRevert } from "./previous";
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

const step = (kind: string, change: string) => expect.objectContaining({ kind, change: expect.objectContaining({ id: change }) });
const replay = (target: string) => expect.objectContaining({ kind: "replay", target: expect.objectContaining({ id: target }) });

describe("planRevert", () => {
  it("undoes a whole applied set, secret-backed values included", () => {
    const plan = planRevert([secret("foo", 2, "u1"), vars("ref", 2.1, "u1"), vars("old", 60)], when(30));
    expect(plan?.change.id).toBe("foo");
    expect(plan?.steps).toEqual([step("undo-vars", "ref")]);
  });

  it("attributes the rollout to a secret change and never replays an older list for it", () => {
    const plan = planRevert([secret("port", 1), vars("revert", 5, "u2", "bad"), vars("bad", 10, "u1")], when(4));
    expect(plan?.change.id).toBe("port");
    expect(plan?.steps).toEqual([]);
    expect(plan?.kept.map((r) => r.id)).toEqual(["port"]);
  });

  it("does not bring back a change that was already reverted", () => {
    const list = [secret("port", 1, "u3"), vars("revert", 5, "u2", "bad"), vars("bad", 10, "u1")];
    // Same pods served throughout (the revert re-used their template).
    expect(planRevert(list, when(30))?.steps).toEqual([step("undo-vars", "port")]);
    expect(planRevert(list.slice(1), when(30))?.steps).toEqual([]);
  });

  it("replays the newest older revision that set the same fields", () => {
    const plan = planRevert(
      [
        rev("bad", 1, { patch: { healthcheck: { path: "/nope" } } }),
        rev("good", 3, { patch: { healthcheck: {} } }),
        rev("older", 9, { patch: { healthcheck: { path: "/health" } } }),
      ],
      when(2),
    );
    expect(plan?.steps).toEqual([replay("good")]);
  });

  it("goes past every unserved attempt to the last value that served", () => {
    const plan = planRevert(
      [
        rev("bad2", 1, { patch: { healthcheck: { path: "/worse" } } }),
        rev("bad1", 2, { patch: { healthcheck: { path: "/nope" } } }),
        rev("good", 9, { patch: { healthcheck: { path: "/health" } } }),
      ],
      when(8),
    );
    expect(plan?.steps).toEqual([replay("good")]);
  });

  it("keeps a field whose earlier value was saved along with others", () => {
    const plan = planRevert(
      [
        rev("bad", 1, { patch: { healthcheck: { path: "/nope" } } }),
        rev("mixed", 3, { patch: { healthcheck: {}, port: 3000 } }),
        rev("stale", 9, { patch: { healthcheck: { path: "/stale" } } }),
      ],
      when(2),
    );
    expect(plan?.steps).toEqual([]);
    expect(plan?.kept.map((r) => r.id)).toEqual(["bad"]);
  });

  it("resets a first-ever health check to its default", () => {
    const plan = planRevert([rev("hc", 1, { patch: { healthcheck: { path: "/x" } } }), rev("p", 9, { patch: { port: 80 } })], when(5));
    expect(plan?.steps).toEqual([
      expect.objectContaining({ kind: "default", patch: { healthcheck: { path: "" } }, label: "the default TCP port check" }),
    ]);
  });

  it("leaves settings that roll no pods alone", () => {
    const plan = planRevert(
      [rev("sleep", 1, { patch: { sleep: { enabled: true } } }), vars("v", 2, "u"), rev("dom", 3, { op: "service.domains", domains: [] })],
      when(5),
    );
    expect(plan?.change.id).toBe("v");
    expect(plan?.steps).toEqual([step("undo-vars", "v")]);
    expect(plan?.kept).toEqual([]);
    expect(planRevert([], undefined)).toBeNull();
  });

  it("takes only the newest change back when the serving pod is younger than it", () => {
    const plan = planRevert([vars("v2", 5, "u2"), vars("v1", 9, "u1")], when(1));
    expect(plan?.steps).toEqual([step("undo-vars", "v2")]);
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
