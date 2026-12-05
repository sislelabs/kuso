import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const calls: { path: string; method: string; body?: unknown }[] = [];
vi.mock("@/lib/api-client", () => ({
  api: vi.fn(async (path: string, opts?: { method?: string; body?: unknown }) => {
    calls.push({ path, method: opts?.method ?? "GET", body: opts?.body });
    return {};
  }),
}));

import { __resetStagedForTests, discardService, getStagedState, stageEnv } from "./store";
import { __resetStagedSyncForTests, startSync, takeRemote } from "./sync";

describe("staged sync", () => {
  let stop: () => void = () => {};
  beforeEach(() => {
    vi.useFakeTimers();
    calls.length = 0;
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

  it("leaves teammates' edits to them", async () => {
    const data = { env: { set: [{ name: "A", value: "1", before: null, sensitive: false }], unset: [] } };
    takeRemote("shop", [{ service: "web", userId: "u2", username: "bo", mine: false, data, updatedAt: "" }]);
    expect(getStagedState().shop).toBeUndefined();
    await vi.advanceTimersByTimeAsync(1000);
    expect(calls).toHaveLength(0);
  });
});
