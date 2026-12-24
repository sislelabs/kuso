import { afterEach, describe, expect, it, vi } from "vitest";
import { getInsights } from "./api";

afterEach(() => vi.unstubAllGlobals());

describe("getInsights", () => {
  it("reads a series the server couldn't fill as empty", async () => {
    const service = { project: "p", service: "web", env: "production", requests: null, p95: null, errorRate: null, cpu: [[1, 2]], memory: [[1, 2]], pods: 1 };
    vi.stubGlobal("fetch", async () => Response.json({ requestsAvailable: false, services: [service] }));
    const [s] = (await getInsights("24h")).services;
    expect(s).toMatchObject({ requests: [], p95: [], errorRate: [], cpu: [[1, 2]] });
  });
});
