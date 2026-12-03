import { afterEach, describe, expect, it, vi } from "vitest";
import { api } from "./api-client";
import { ChangeRequested, __resetRequestModeForTests, setRequestMode } from "./requestMode";
import { describeError } from "./errors";

afterEach(() => {
  vi.unstubAllGlobals();
  __resetRequestModeForTests();
});

function reply(status: number, body: unknown) {
  return new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
}

// The Change requests card told editors to use "Request this change", which
// only a refused request offered, and the web disabled every production
// control first. In request mode an editor's change is sent with propose=1.
describe("request mode", () => {
  it("sends a project's changes as proposals and reports the change request", async () => {
    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce(reply(202, { changeRequest: { id: "c1" }, message: "now change request c1" }))
      .mockResolvedValueOnce(reply(200, { ok: true }))
      .mockResolvedValueOnce(reply(200, { ok: true }));
    vi.stubGlobal("fetch", fetchMock);
    setRequestMode("shop", true);

    const err = await api("/api/projects/shop/services/web", { method: "PATCH", body: { port: 9090 } }).catch((e: unknown) => e);
    expect(err).toBeInstanceOf(ChangeRequested);
    expect((err as ChangeRequested).id).toBe("c1");
    expect(describeError(err, "Couldn't save")).toMatch(/change request/);
    expect((fetchMock.mock.calls[0] as [string])[0]).toContain("/api/projects/shop/services/web?propose=1");

    await api("/api/projects/shop/services/web", {});
    await api("/api/projects/other/services/web", { method: "PATCH", body: {} });
    expect((fetchMock.mock.calls[1] as [string])[0]).not.toContain("propose");
    expect((fetchMock.mock.calls[2] as [string])[0]).not.toContain("propose");
  });

  it("leaves changes alone when off", async () => {
    const fetchMock = vi.fn().mockResolvedValue(reply(200, {}));
    vi.stubGlobal("fetch", fetchMock);
    await api("/api/projects/shop/services/web", { method: "PATCH", body: {} });
    expect((fetchMock.mock.calls[0] as [string])[0]).not.toContain("propose");
  });
});
