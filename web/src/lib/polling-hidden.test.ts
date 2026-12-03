import { afterEach, describe, expect, it, vi } from "vitest";

// TanStack decides at import time whether it runs in a browser and only
// starts interval timers there, so this file imports it under a stub window.
describe("interval polling on a hidden tab", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
    vi.useRealTimers();
  });

  it("does not fetch while the tab is hidden", async () => {
    vi.stubGlobal("window", { addEventListener: () => {}, removeEventListener: () => {} });
    vi.resetModules();
    const { focusManager, QueryClient, QueryObserver } = await import("@tanstack/react-query");
    vi.useFakeTimers();
    const qc = new QueryClient();
    const queryFn = vi.fn(async () => 1);
    const obs = new QueryObserver(qc, { queryKey: ["poll"], queryFn, refetchInterval: 1_000 });
    const unsub = obs.subscribe(() => {});
    await vi.advanceTimersByTimeAsync(10);
    expect(queryFn).toHaveBeenCalledTimes(1);

    focusManager.setFocused(false);
    await vi.advanceTimersByTimeAsync(5_000);
    expect(queryFn).toHaveBeenCalledTimes(1);

    focusManager.setFocused(true);
    await vi.advanceTimersByTimeAsync(2_500);
    expect(queryFn.mock.calls.length).toBeGreaterThan(1);
    unsub();
  });
});
