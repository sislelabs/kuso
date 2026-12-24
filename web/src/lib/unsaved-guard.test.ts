import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  changedFields,
  keepEdits,
  discardGuarded,
  guardLeave,
  hasGuardedEdits,
  leavesPage,
  registerGuarded,
  setDraftOwner,
  setLeavePrompt,
  stashDrafts,
  takeStashedDraft,
} from "./unsaved-guard";

const at = "https://kuso.example.com/projects/shop/settings?env=staging";
let store: Map<string, string>;

beforeEach(() => {
  store = new Map();
  vi.stubGlobal("window", {
    location: { href: at },
    sessionStorage: {
      getItem: (k: string) => store.get(k) ?? null,
      setItem: (k: string, v: string) => void store.set(k, v),
      removeItem: (k: string) => void store.delete(k),
    },
  });
  setDraftOwner("u1");
});
afterEach(() => {
  setLeavePrompt(null);
  discardGuarded();
  vi.unstubAllGlobals();
});

describe("leavesPage", () => {
  it("is true only for another page of the app", () => {
    expect(leavesPage(at, "/projects/shop")).toBe(true);
    expect(leavesPage(at, "/projects/shop/settings#previews")).toBe(false);
    expect(leavesPage(at, "/projects/shop/settings/")).toBe(false);
    expect(leavesPage(at, "/api/projects/shop/export")).toBeNull();
    expect(leavesPage(at, "https://docs.example.com/")).toBeNull();
  });
});

describe("guardLeave", () => {
  it("asks only while a form is dirty, and goes on after Discard", () => {
    const go = vi.fn();
    const ask = vi.fn();
    const reset = vi.fn();
    setLeavePrompt(ask);
    guardLeave("/projects", go);
    expect(go).toHaveBeenCalledTimes(1);

    const saved = registerGuarded("general", { label: "Project settings", onDiscard: reset });
    guardLeave("/projects/shop/settings?env=production", go);
    expect(go).toHaveBeenCalledTimes(2);
    guardLeave("/projects", go);
    expect(go).toHaveBeenCalledTimes(2);
    expect(ask).toHaveBeenCalledTimes(1);
    discardGuarded();
    expect(reset).toHaveBeenCalled();
    ask.mock.calls[0][0]();
    expect(go).toHaveBeenCalledTimes(3);
    saved();
    expect(hasGuardedEdits()).toBe(false);
  });
});

describe("drafts across a new login", () => {
  it("come back once, to the same account only", () => {
    const stash = () => {
      registerGuarded("general", { label: "Project settings", draft: () => ({ description: "mine" }) });
      stashDrafts();
    };
    stash();
    expect(hasGuardedEdits()).toBe(false);
    expect(takeStashedDraft("general")).toEqual({ description: "mine" });
    expect(takeStashedDraft("general")).toBeNull();

    stash();
    setDraftOwner("u2");
    expect(takeStashedDraft("general")).toBeNull();
  });

  it("keeps a form without a draft guarded", () => {
    registerGuarded("cluster-config", { label: "Cluster config" });
    stashDrafts();
    expect(hasGuardedEdits()).toBe(true);
    expect(store.size).toBe(0);
  });

  it("stashes only what was changed", () => {
    expect(changedFields({ a: "1", b: "2" }, { a: "1", b: "x" })).toEqual({ b: "2" });
  });
});

describe("keepEdits", () => {
  it("keeps edited and removed fields and follows the rest", () => {
    const was = { a: 1, b: 1, gone: 1 } as Record<string, number>;
    expect(keepEdits({ a: 9, b: 1 }, was, { a: 2, b: 2, gone: 2, added: 3 })).toEqual({ a: 9, b: 2, added: 3 });
  });
});
