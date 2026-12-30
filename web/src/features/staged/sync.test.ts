import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const calls: { path: string; method: string; body?: unknown }[] = [];
vi.mock("@/lib/api-client", () => ({
  api: vi.fn(async (path: string, opts?: { method?: string; body?: unknown }) => {
    calls.push({ path, method: opts?.method ?? "GET", body: opts?.body });
    return answers.shift() ?? {};
  }),
}));
// What the server answers the next writes with.
const answers: unknown[] = [];

import { __resetStagedForTests, discardService, getStagedState, lostNames, stageEnv } from "./store";
import type { StagedService } from "./types";
import { __resetStagedSyncForTests, startSync, takeRemote } from "./sync";

function fakeSession() {
  const kept = new Map<string, string>();
  vi.stubGlobal("window", {
    history: { pushState() {}, replaceState() {} },
    addEventListener() {},
    sessionStorage: {
      getItem: (k: string) => kept.get(k) ?? null,
      setItem: (k: string, v: string) => void kept.set(k, v),
      removeItem: (k: string) => void kept.delete(k),
    },
  });
}

async function reload() {
  vi.resetModules();
  return { store: await import("./store"), sync: await import("./sync") };
}

describe("staged sync", () => {
  let stop: () => void = () => {};
  beforeEach(() => {
    vi.useFakeTimers();
    calls.length = 0;
    answers.length = 0;
    __resetStagedForTests();
    __resetStagedSyncForTests();
    stop = startSync("shop");
  });
  afterEach(() => {
    stop();
    vi.useRealTimers();
  });

  it("sends staged edits to the server without the secret values", async () => {
    stageEnv("shop", "web", {
      set: [
        { name: "LOG_LEVEL", value: "debug", before: "info", sensitive: false },
        { name: "API_TOKEN", value: "tok_live", before: null, sensitive: true },
      ],
      unset: [],
    });
    await vi.advanceTimersByTimeAsync(1000);
    expect(calls).toHaveLength(1);
    expect(calls[0]).toMatchObject({ path: "/api/projects/shop/staged/web", method: "PUT" });
    expect(JSON.stringify(calls[0].body)).not.toContain("tok_live");
    expect(JSON.stringify(calls[0].body)).toContain("debug");
    // The author's tab keeps the value to deploy with.
    expect(getStagedState().shop?.web?.env?.set[1].value).toBe("tok_live");
  });

  it("brings back my edits in a new tab and doesn't echo them", async () => {
    const data = { env: { set: [{ name: "A", value: "1", before: null, sensitive: false }], unset: [] } };
    takeRemote("shop", [{ service: "web", userId: "u", username: "ana", mine: true, data, updatedAt: "" }]);
    expect(getStagedState().shop?.web?.env?.set[0].name).toBe("A");
    await vi.advanceTimersByTimeAsync(1000);
    expect(calls).toHaveLength(0);
  });

  it("a deploy or discard clears the server copy, and a stale refetch can't bring it back", async () => {
    const data = { env: { set: [{ name: "A", value: "1", before: null, sensitive: false }], unset: [] } };
    const row = { service: "web", userId: "u", username: "ana", mine: true, data, updatedAt: "" };
    takeRemote("shop", [row]);
    discardService("shop", "web");
    takeRemote("shop", [row]);
    expect(getStagedState().shop).toBeUndefined();
    await vi.advanceTimersByTimeAsync(1000);
    expect(calls).toEqual([{ path: "/api/projects/shop/staged/web", method: "DELETE", body: undefined }]);
  });

  it("drops my edit once another session deployed or discarded it", async () => {
    const data = { env: { set: [{ name: "A", value: "1", before: null, sensitive: false }], unset: [] } };
    takeRemote("shop", [{ service: "web", userId: "u", username: "ana", mine: true, data, updatedAt: "" }]);
    expect(getStagedState().shop?.web).toBeDefined();
    takeRemote("shop", [], Date.now() + 1);
    expect(getStagedState().shop).toBeUndefined();
    await vi.advanceTimersByTimeAsync(1000);
    expect(calls).toHaveLength(0);
  });

  it("keeps an edit the server list predates", async () => {
    const set = (v: string) => [{ name: "A", value: v, before: null, sensitive: false }];
    stageEnv("shop", "web", { set: set("1"), unset: [] });
    const before = Date.now() - 1;
    // Not yet written: a list without it says nothing.
    takeRemote("shop", [], before);
    await vi.advanceTimersByTimeAsync(1000);
    expect(calls.map((c) => c.method)).toEqual(["PUT"]);
    takeRemote("shop", [], before);
    expect(getStagedState().shop?.web).toBeDefined();
  });

  const row = (value: string) => ({
    service: "web",
    userId: "u",
    username: "ana",
    mine: true,
    // The server hands keys back in its own order.
    data: { env: { unset: [], set: [{ sensitive: false, value, name: "A", before: null }] } },
    updatedAt: "",
  });
  const stageA = (value: string) => stageEnv("shop", "web", { set: [{ name: "A", value, before: null, sensitive: false }], unset: [] });
  const stagedA = () => getStagedState().shop?.web?.env?.set[0].value;

  it("follows an edit another tab changed, but not over one made here", async () => {
    stageA("1");
    await vi.advanceTimersByTimeAsync(1000);
    takeRemote("shop", [row("1")], Date.now() + 1);
    takeRemote("shop", [row("2")], Date.now() + 1);
    expect(stagedA()).toBe("2");
    await vi.advanceTimersByTimeAsync(1000);
    expect(calls).toHaveLength(1);
    stageA("mine");
    takeRemote("shop", [row("3")], Date.now() + 1);
    expect(stagedA()).toBe("mine");
  });

  // What staged.Sanitize stores for a name the server calls secret.
  const blanked = (name: string) => ({ name, value: "", before: null, sensitive: true, lost: true });
  const mineRow = (set: unknown[]) => ({
    service: "web",
    userId: "u",
    username: "ana",
    mine: true,
    data: { env: { set, unset: [] } } as StagedService,
    updatedAt: "",
  });

  it("keeps a value the server blanked as a secret the editor took for plain", async () => {
    const key = { name: "VITE_MAPS_API_KEY", value: "AIza-typed", before: null, sensitive: false };
    const level = { name: "LOG_LEVEL", value: "debug", before: null, sensitive: false };
    answers.push({ data: { env: { set: [blanked(key.name), level], unset: [] } } });
    stageEnv("shop", "web", { set: [key, level], unset: [] });
    await vi.advanceTimersByTimeAsync(1000);
    takeRemote("shop", [mineRow([blanked(key.name), level])], Date.now() + 1);
    expect(getStagedState().shop?.web?.env?.set[0]).toMatchObject({ value: "AIza-typed", sensitive: true });
    expect(lostNames(getStagedState().shop?.web)).toEqual([]);
    await vi.advanceTimersByTimeAsync(1000);
    expect(calls.map((c) => c.method)).toEqual(["PUT"]);
  });

  it("keeps a typed value when the server copy changed around its blank one", async () => {
    const key = { name: "VITE_MAPS_API_KEY", value: "AIza-typed", before: null, sensitive: false };
    // A server that doesn't say what it stored.
    stageEnv("shop", "web", { set: [key, { name: "LOG_LEVEL", value: "debug", before: null, sensitive: false }], unset: [] });
    await vi.advanceTimersByTimeAsync(1000);
    takeRemote("shop", [mineRow([blanked(key.name), { name: "LOG_LEVEL", value: "warn", before: null, sensitive: false }])], Date.now() + 1);
    const set = getStagedState().shop?.web?.env?.set ?? [];
    expect(set.map((e) => e.value)).toEqual(["AIza-typed", "warn"]);
  });

  it("leaves teammates' edits to them", async () => {
    const data = { env: { set: [{ name: "A", value: "1", before: null, sensitive: false }], unset: [] } };
    takeRemote("shop", [{ service: "web", userId: "u2", username: "bo", mine: false, data, updatedAt: "" }]);
    expect(getStagedState().shop).toBeUndefined();
    await vi.advanceTimersByTimeAsync(1000);
    expect(calls).toHaveLength(0);
  });
});

describe("staged sync after a reload", () => {
  const env = (value: string) => ({ set: [{ name: "A", value, before: null, sensitive: false }], unset: [] });
  beforeEach(() => {
    vi.useFakeTimers();
    calls.length = 0;
    fakeSession();
  });
  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  it("drops an edit another tab deployed meanwhile", async () => {
    const before = await reload();
    before.sync.startSync("shop");
    before.store.stageEnv("shop", "web", env("one"));
    await vi.advanceTimersByTimeAsync(1000);
    const after = await reload();
    expect(after.store.getStagedState().shop?.web).toBeDefined();
    after.sync.startSync("shop");
    after.sync.takeRemote("shop", []);
    expect(after.store.getStagedState().shop).toBeUndefined();
  });

  it("doesn't take the last user's server copy for the next user's", async () => {
    const row = (value: string) => ({ service: "web", userId: "u", username: "u", mine: true, data: { env: env(value) }, updatedAt: "" });
    const ana = await reload();
    ana.store.claimStaged("ana");
    ana.sync.startSync("shop");
    ana.sync.takeRemote("shop", [row("ana")], Date.now() + 1);
    // The login page never loads sync.ts.
    vi.resetModules();
    const store = await import("./store");
    store.claimStaged("bo");
    const sync = await import("./sync");
    sync.startSync("shop");
    sync.takeRemote("shop", [row("bo")], Date.now() + 1);
    expect(store.getStagedState().shop?.web?.env?.set[0].value).toBe("bo");
  });

  it("sends an edit the reload cut off", async () => {
    const before = await reload();
    before.sync.startSync("shop");
    before.store.stageEnv("shop", "web", env("one"));
    vi.clearAllTimers();
    const after = await reload();
    after.sync.startSync("shop");
    after.sync.takeRemote("shop", []);
    expect(after.store.getStagedState().shop?.web).toBeDefined();
    await vi.advanceTimersByTimeAsync(1000);
    expect(calls.map((c) => c.method)).toEqual(["PUT"]);
  });
});
