import { afterEach, describe, expect, it, vi } from "vitest";
import { api, ApiError, canPropose, proposeChange } from "./api-client";

afterEach(() => vi.unstubAllGlobals());

function reply(status: number, body: unknown) {
  return new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
}

describe("change requests from a refusal", () => {
  it("resends a refused production change with propose=1", async () => {
    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce(reply(403, { error: "forbidden: needs a project admin", code: "production_admin_required" }))
      .mockResolvedValueOnce(reply(202, { changeRequest: { id: "c1" }, message: "now change request c1" }));
    vi.stubGlobal("fetch", fetchMock);

    const err = await api("/api/projects/shop/services/web", { method: "PATCH", body: { port: 9090 } }).catch((e: unknown) => e);
    expect(canPropose(err)).toBe(true);
    if (!canPropose(err)) return;
    await expect(proposeChange(err, "new port")).resolves.toBe("now change request c1");

    const [url, init] = fetchMock.mock.calls[1] as [string, RequestInit];
    expect(url).toContain("/api/projects/shop/services/web?propose=1&proposeReason=new+port");
    expect(init.method).toBe("PATCH");
    expect(init.body).toBe(JSON.stringify({ port: 9090 }));
  });

  it("is not offered when the server says it can't be proposed, or for other refusals", () => {
    const refused = new ApiError(403, { code: "production_admin_required", proposable: false }, "403");
    refused.request = { method: "POST", path: "/x" };
    expect(canPropose(refused)).toBe(false);
    const other = new ApiError(403, { code: "forbidden" }, "403");
    other.request = { method: "POST", path: "/x" };
    expect(canPropose(other)).toBe(false);
  });
});
