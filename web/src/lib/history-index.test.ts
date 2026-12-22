import { describe, expect, it } from "vitest";
import { trackHistoryIndex } from "./history-index";

function fakeHistory() {
  const entries: unknown[] = [{ tree: "home" }];
  let at = 0;
  const history = {
    get state() {
      return entries[at];
    },
    pushState: (data: unknown) => entries.splice(++at, entries.length, data),
    replaceState: (data: unknown) => void (entries[at] = data),
  } as unknown as History;
  const go = (n: number) => {
    at += n;
    return { state: entries[at] } as PopStateEvent;
  };
  return { history, go };
}

describe("trackHistoryIndex", () => {
  it("tells Back from Forward, and how far, keeping the page's own state", () => {
    const { history, go } = fakeHistory();
    const moved = trackHistoryIndex(history);
    history.pushState({ tree: "a" }, "");
    history.pushState({ tree: "b" }, "");
    history.replaceState({ tree: "b2" }, "");
    expect(moved(go(-2))).toBe(-2);
    expect(history.state).toMatchObject({ tree: "home" });
    expect(moved(go(1))).toBe(1);
    expect(moved(go(1))).toBe(1);
    expect(history.state).toMatchObject({ tree: "b2" });
    // After a reload the numbers are still in the entries.
    const again = trackHistoryIndex(history);
    expect(again(go(-1))).toBe(-1);
  });
});
