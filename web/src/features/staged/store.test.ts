import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  __resetStagedForTests,
  claimStaged,
  clearApplied,
  clearRequested,
  countServiceChanges,
  getStagedState,
  hasUnpersistedStaged,
  lostNames,
  markSending,
  persistable,
  recordHealthcheckTest,
  resetStaged,
  setStagedErrors,
  stageEnv,
  stageSettings,
} from "./store";

describe("staged store", () => {
  beforeEach(() => __resetStagedForTests());

  it("drops empty services and projects", () => {
    stageEnv("p", "api", { set: [{ name: "A", value: "1", before: null, sensitive: false }], unset: [] });
    expect(countServiceChanges(getStagedState().p?.api)).toBe(1);
    stageEnv("p", "api", undefined);
    expect(getStagedState().p).toBeUndefined();
  });

  it("clearRequested un-stages a requested change and its old errors", () => {
    stageEnv("p", "api", {
      set: [{ name: "A", value: "1", before: null, sensitive: false }],
      unset: [{ name: "B", before: "2", sensitive: false }],
    });
    stageSettings("p", "api", { fields: { scaleMax: "3" }, base: { scaleMax: "5" } });
    setStagedErrors("p", "api", { request: "an earlier attempt failed" });
    clearRequested("p", "api", getStagedState().p?.api ?? {});
    expect(getStagedState().p).toBeUndefined();
  });

  it("clearApplied keeps the items that failed", () => {
    stageEnv("p", "api", {
      set: [
        { name: "A", value: "1", before: null, sensitive: false },
        { name: "B", value: "2", before: null, sensitive: false },
      ],
      unset: [],
    });
    stageSettings("p", "api", { fields: { port: "9090" }, base: { port: "8080" } });
    clearApplied("p", "api", { sent: getStagedState().p?.api ?? {}, env: ["A"], settings: true });
    const svc = getStagedState().p?.api;
    expect(svc?.env?.set.map((e) => e.name)).toEqual(["B"]);
    expect(svc?.settings).toBeUndefined();
  });

  it("clearApplied keeps what was staged again while it applied", () => {
    const set = (name: string, value: string) => ({ name, value, before: null, sensitive: false });
    stageEnv("p", "api", { set: [set("A", "1"), set("B", "1")], unset: [{ name: "C", before: "x", sensitive: false }] });
    stageSettings("p", "api", { fields: { port: "9090", command: ["a"] }, base: { port: "8080", command: [] } });
    const sent = getStagedState().p?.api ?? {};
    stageEnv("p", "api", { set: [set("A", "2"), set("B", "1"), set("C", "back")], unset: [] });
    stageSettings("p", "api", { fields: { port: "9091", command: ["a"], replicas: 2 }, base: { port: "8080", command: [], replicas: 1 } });
    clearApplied("p", "api", { sent, env: ["A", "B", "C"], settings: true });
    const left = getStagedState().p?.api;
    expect(left?.env?.set).toEqual([{ ...set("A", "2"), before: "1" }, set("C", "back")]);
    expect(left?.env?.unset).toEqual([]);
    expect(left?.settings?.fields).toEqual({ port: "9091", replicas: 2 });
    expect(left?.settings?.base.port).toBe("9090");
  });

  it("keeps a rollout error after every change applied", () => {
    stageEnv("p", "api", { set: [{ name: "A", value: "1", before: null, sensitive: false }], unset: [] });
    clearApplied("p", "api", { sent: getStagedState().p?.api ?? {}, env: ["A"], settings: false });
    setStagedErrors("p", "api", { rollout: "Saved, but the rollout didn't start" });
    expect(getStagedState().p?.api?.errors?.rollout).toBeDefined();
    expect(countServiceChanges(getStagedState().p?.api)).toBe(0);
    setStagedErrors("p", "api", undefined);
    expect(getStagedState().p).toBeUndefined();
  });

  it("resetStaged drops everything, secret values included", () => {
    stageEnv("p", "api", { set: [{ name: "TOKEN", value: "s", before: null, sensitive: true }], unset: [] });
    resetStaged();
    expect(getStagedState()).toEqual({});
  });

  it("never persists secret values or the repo token", () => {
    stageEnv("p", "api", {
      set: [
        { name: "API_KEY", value: "sk_live", before: null, sensitive: true },
        { name: "LOG_LEVEL", value: "debug", before: "info", sensitive: false },
      ],
      unset: [{ name: "OLD_TOKEN", before: "t0k", sensitive: true }],
    });
    stageSettings("p", "api", { fields: { repoToken: "glpat-x", port: "9090" }, base: { port: "8080" } });
    const out = JSON.stringify(persistable(getStagedState()));
    expect(out).not.toContain("sk_live");
    expect(out).not.toContain("t0k");
    expect(out).not.toContain("glpat-x");
    expect(out).toContain("LOG_LEVEL");
    expect(out).toContain("9090");
  });

  it("keeps a health check test only alongside staged settings", () => {
    const test = { path: "/healthz", port: "", passed: false, summary: "404 Not Found", at: 1 };
    recordHealthcheckTest("p", "api", test);
    expect(getStagedState().p).toBeUndefined();
    stageSettings("p", "api", { fields: { hcPath: "/healthz" }, base: { hcPath: "" } });
    recordHealthcheckTest("p", "api", test);
    expect(getStagedState().p?.api?.healthcheckTest).toEqual(test);
    clearApplied("p", "api", { sent: getStagedState().p?.api ?? {}, env: [], settings: true });
    expect(getStagedState().p).toBeUndefined();
  });
});

describe("hasUnpersistedStaged", () => {
  it("is true only when a reload would drop something", () => {
    __resetStagedForTests();
    stageEnv("p", "api", { set: [{ name: "PORT_HINT", value: "1", before: null, sensitive: false }], unset: [] });
    expect(hasUnpersistedStaged("p")).toBe(false);
    stageEnv("p", "api", {
      set: [
        { name: "PORT_HINT", value: "1", before: null, sensitive: false },
        { name: "API_TOKEN", value: "s3cret", before: null, sensitive: true },
      ],
      unset: [],
    });
    expect(hasUnpersistedStaged("p")).toBe(true);
    expect(hasUnpersistedStaged("other")).toBe(false);
  });
});

describe("a reload", () => {
  it("keeps the names of secrets it can't keep, so the rest isn't deployed without them", () => {
    __resetStagedForTests();
    stageEnv("p", "api", {
      set: [
        { name: "FOO", value: "1", before: null, sensitive: false },
        { name: "DB_PASSWORD", value: "s3cret", before: null, sensitive: true },
      ],
      unset: [],
    });
    stageSettings("p", "api", { fields: { repoToken: "glpat-x" }, base: {} });
    const kept = persistable(getStagedState()).p?.api;
    expect(kept?.env?.set.map((e) => [e.name, e.value, !!e.lost])).toEqual([
      ["FOO", "1", false],
      ["DB_PASSWORD", "", true],
    ]);
    expect(lostNames(kept)).toEqual(["DB_PASSWORD", "repoToken"]);
    expect(countServiceChanges(kept)).toBe(3);
  });

  it("keeps a lost field while other settings are edited", () => {
    __resetStagedForTests();
    stageSettings("p", "api", { fields: { port: "1" }, base: {} });
    const lost = { fields: { port: "1" }, base: {}, lost: ["repoToken"] };
    const svc = getStagedState().p?.api;
    if (svc) svc.settings = lost;
    stageSettings("p", "api", { fields: { port: "2" }, base: {} });
    expect(lostNames(getStagedState().p?.api)).toEqual(["repoToken"]);
    stageSettings("p", "api", { fields: { repoToken: "x" }, base: {} });
    expect(lostNames(getStagedState().p?.api)).toEqual([]);
  });
});

// r5 ux L2: a reload in the middle of a deploy must not bring back what was
// sent: it applied, and after a later revert it read as staged again.
describe("edits being sent", () => {
  const store = new Map<string, string>();
  beforeEach(() => {
    __resetStagedForTests();
    store.clear();
    vi.stubGlobal("window", {
      sessionStorage: {
        getItem: (k: string) => store.get(k) ?? null,
        setItem: (k: string, v: string) => void store.set(k, v),
        removeItem: (k: string) => void store.delete(k),
      },
    });
  });
  afterEach(() => vi.unstubAllGlobals());

  it("stay out of storage until the outcome is in", () => {
    stageSettings("p", "api", { fields: { port: "9090" }, base: { port: "8080" } });
    expect(store.get("kuso.staged.v1")).toContain("9090");
    markSending("p", "api", true);
    expect(store.has("kuso.staged.v1")).toBe(false);
    expect(getStagedState().p?.api?.settings).toBeDefined();
    markSending("p", "api", false);
    expect(store.get("kuso.staged.v1")).toContain("9090");
  });
});

describe("edits left in the tab by a session that ended", () => {
  const store = new Map<string, string>();
  beforeEach(() => {
    __resetStagedForTests();
    store.clear();
    vi.stubGlobal("window", {
      sessionStorage: {
        getItem: (k: string) => store.get(k) ?? null,
        setItem: (k: string, v: string) => void store.set(k, v),
        removeItem: (k: string) => void store.delete(k),
      },
    });
    claimStaged("admin");
    stageSettings("p", "web", { fields: { port: "9292" }, base: { port: "8080" } });
    __resetStagedForTests(); // the page is reloaded
  });
  afterEach(() => vi.unstubAllGlobals());

  it("come back for the same user", () => {
    claimStaged("admin");
    expect(getStagedState().p?.web?.settings?.fields).toEqual({ port: "9292" });
  });

  it("are dropped when someone else signs in", () => {
    claimStaged("padmin");
    expect(getStagedState()).toEqual({});
    expect(store.has("kuso.staged.v1")).toBe(false);
  });
});
