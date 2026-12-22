import { beforeEach, describe, expect, it, vi } from "vitest";
import { api, ApiError } from "@/lib/api-client";
import { probeAll } from "./useAppRollup";

vi.mock("@/lib/api-client", async (orig) => ({ ...(await orig<typeof import("@/lib/api-client")>()), api: vi.fn() }));

const apiMock = vi.mocked(api);

describe("probeAll", () => {
  beforeEach(() => {
    apiMock.mockReset();
  });

  it("asks per project only for addons the summary didn't carry", async () => {
    const calls: string[] = [];
    apiMock.mockImplementation(async (path: string) => {
      calls.push(path);
      if (path.startsWith("/api/errors/summary")) return { since: "s", projects: { a: {} }, failed: ["b"] };
      if (path === "/api/uptime") return { enabled: true, projects: { a: [], b: [] } };
      return [];
    });
    const [a, b] = await probeAll(["a", "b"], new Set(["b"]));
    expect(calls.filter((c) => c.includes("errors") || c.includes("uptime"))).toHaveLength(2);
    expect(calls.filter((c) => c.endsWith("/addons"))).toEqual(["/api/projects/b/addons"]);
    expect(a).toMatchObject({ project: "a", errors: { since: "s", services: {} }, uptime: { enabled: true, services: [] } });
    expect(b.errors).toBeNull();
  });

  it("tells a server without the errors endpoint from a failed read", async () => {
    apiMock.mockImplementation(async (path: string) => {
      if (path.startsWith("/api/errors/summary")) throw new ApiError(404, null, "no");
      if (path === "/api/uptime") throw new ApiError(503, null, "busy");
      return [];
    });
    const [a] = await probeAll(["a"], new Set());
    expect(a.errors).toBe("unsupported");
    expect(a.uptime).toBeNull();
  });
});
