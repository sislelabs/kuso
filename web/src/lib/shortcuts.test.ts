import { describe, expect, it } from "vitest";
import { afterEach, vi } from "vitest";
import {
  getShortcutGroups,
  isTypingTarget,
  registerShortcuts,
  setSingleKeyShortcuts,
  singleKeyShortcutsOn,
} from "./shortcuts";

describe("shortcut registry", () => {
  it("lists registered groups and drops them on cleanup", () => {
    const offA = registerShortcuts("Canvas", [{ keys: ["N"], description: "Add a service" }]);
    const offB = registerShortcuts("Logs", [{ keys: ["/"], description: "Search logs" }]);
    expect(getShortcutGroups().map((g) => g.title)).toEqual(["Canvas", "Logs"]);
    offA();
    expect(getShortcutGroups().map((g) => g.title)).toEqual(["Logs"]);
    offB();
    expect(getShortcutGroups()).toHaveLength(0);
  });

  afterEach(() => vi.unstubAllGlobals());

  it("remembers that single-key shortcuts are off", () => {
    const store = new Map<string, string>();
    vi.stubGlobal("window", {
      localStorage: {
        getItem: (k: string) => store.get(k) ?? null,
        setItem: (k: string, v: string) => store.set(k, v),
        removeItem: (k: string) => store.delete(k),
      },
    });
    expect(singleKeyShortcutsOn()).toBe(true);
    setSingleKeyShortcuts(false);
    expect(singleKeyShortcutsOn()).toBe(false);
    expect([...store.values()]).toEqual(["off"]);
    setSingleKeyShortcuts(true);
    expect(singleKeyShortcutsOn()).toBe(true);
    expect(store.size).toBe(0);
  });

  it("ignores non-element targets", () => {
    expect(isTypingTarget(null)).toBe(false);
  });
});
