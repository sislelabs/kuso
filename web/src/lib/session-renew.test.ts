import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const HOUR = 60 * 60 * 1000;

describe("api() session renewal", () => {
  let fetchMock: ReturnType<typeof vi.fn>;
  const store = new Map<string, string>();

  beforeEach(() => {
    vi.resetModules();
    vi.useFakeTimers();
    vi.setSystemTime(new Date("2026-12-02T10:00:00Z"));
    store.clear();
    vi.stubGlobal("window", {
      localStorage: {
        getItem: (k: string) => store.get(k) ?? null,
        setItem: (k: string, v: string) => void store.set(k, v),
      },
    });
    fetchMock = vi.fn(async () => new Response("{}", { status: 200 }));
    vi.stubGlobal("fetch", fetchMock);
  });

  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  const renewCalls = () => fetchMock.mock.calls.filter(([url]) => String(url).endsWith("/api/auth/session/renew"));

  it("asks at most once an hour while the app is in use", async () => {
    const { api } = await import("./api-client");
    await api("/api/projects");
    await api("/api/projects");
    expect(renewCalls()).toHaveLength(1);
    expect(renewCalls()[0][1]).toMatchObject({ method: "POST", credentials: "include" });

    vi.advanceTimersByTime(HOUR - 1000);
    await api("/api/projects");
    expect(renewCalls()).toHaveLength(1);

    vi.advanceTimersByTime(2000);
    await api("/api/projects");
    expect(renewCalls()).toHaveLength(2);
  });

  it("shares the hour with other tabs", async () => {
    store.set("kuso.sessionRenewAt", String(Date.now() - 10 * 60 * 1000));
    const { api } = await import("./api-client");
    await api("/api/projects");
    expect(renewCalls()).toHaveLength(0);
  });

  it("does not ask after a refused call or on the auth routes", async () => {
    const { api } = await import("./api-client");
    fetchMock.mockImplementation(async () => new Response('{"error":"unauthorized"}', { status: 401 }));
    await expect(api("/api/projects")).rejects.toThrow();
    fetchMock.mockImplementation(async () => new Response("{}", { status: 200 }));
    await api("/api/auth/session");
    expect(renewCalls()).toHaveLength(0);
  });
});
