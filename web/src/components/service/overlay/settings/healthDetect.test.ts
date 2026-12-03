import { describe, expect, it, vi } from "vitest";
import { QueryClient, QueryObserver } from "@tanstack/react-query";
import { healthPathQuery } from "./healthDetect";

// Opening a service's settings probed /healthz and /api/health on its pod;
// an app without them logged 404s that kuso then counted as its errors.
describe("healthPathQuery", () => {
  it("probes only when asked", async () => {
    const probe = vi.fn(async (_p: string, _s: string, { path }: { path: string }) => ({
      url: path,
      latencyMs: 1,
      pod: "web-1",
      status: path === "/health" ? 200 : 404,
    }));
    const client = new QueryClient();
    const observer = new QueryObserver(client, healthPathQuery("p", "web", "production", probe));
    const unsubscribe = observer.subscribe(() => {});
    await new Promise((r) => setTimeout(r, 0));
    expect(probe).not.toHaveBeenCalled();
    const res = await observer.refetch();
    expect(res.data).toBe("/health");
    expect(probe.mock.calls.map((c) => c[2].path)).toEqual(["/healthz", "/health"]);
    unsubscribe();
  });
});
