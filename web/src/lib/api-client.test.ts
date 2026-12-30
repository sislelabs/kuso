import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { api, ApiError, clearJwt, getControlPlaneDBDown, getUnreachableSince, isUnroutedEndpoint, onApiWarning, onControlPlaneDB, onUnreachable, type ApiWarning } from "./api-client";

describe("isUnroutedEndpoint", () => {
  it("is the router's fallback, not a handler's 404", () => {
    expect(isUnroutedEndpoint(new ApiError(404, { error: "no API route GET /api/x", code: "not_found" }, "404 Not Found"))).toBe(true);
    expect(isUnroutedEndpoint(new ApiError(405, { error: "method PUT not allowed on /api/x" }, "405"))).toBe(true);
    expect(isUnroutedEndpoint(new ApiError(404, "404 page not found", "404 Not Found"))).toBe(true);
    expect(isUnroutedEndpoint(new ApiError(404, undefined, "404 Not Found"))).toBe(true);
    expect(
      isUnroutedEndpoint(new ApiError(404, { error: 'service ux5-app/web-staging has no environment "staging"', code: "not_found" }, "404")),
    ).toBe(false);
    expect(isUnroutedEndpoint(new ApiError(500, undefined, "500 Internal Server Error"))).toBe(false);
  });
});

// ---------------------------------------------------------------------------
// ApiError — tiered friendly-message extraction.
//
// The server speaks three error shapes:
//   1. plain text body      → "addon foo/bar already exists" (409 conflicts)
//   2. JSON {error: "..."}  → handler fail() helpers
//   3. JSON {message: "..."}→ some upstream/proxy shapes
// The constructor must pick the most useful message, in that order, and
// fall back to the bare "<status> <statusText>" only when nothing better
// exists.
// ---------------------------------------------------------------------------

describe("ApiError message extraction", () => {
  it("never shows a proxy's HTML error page as the message", () => {
    expect(new ApiError(502, "<html><body>Bad Gateway</body></html>", "502 Bad Gateway").message).toBe("The server didn't answer (502)");
    expect(new ApiError(504, "<!DOCTYPE html>\n<html><head><title>504</title></head></html>", "504 ").message).toBe("The server didn't answer (504)");
    expect(new ApiError(500, "<html><body>oops</body></html>", "500 Internal Server Error").message).toBe("500 Internal Server Error");
    expect(new ApiError(502, "upstream closed the connection", "502 Bad Gateway").message).toBe("upstream closed the connection");
  });

  it("skips a non-string .error and uses a string .message", () => {
    const e = new ApiError(
      500,
      { error: { code: 12 }, message: "the real text" },
      "500 Internal Server Error"
    );
    expect(e.message).toBe("the real text");
  });

  it("falls back to statusText for shapes with nothing usable", () => {
    for (const body of [
      null,
      undefined,
      42,
      true,
      [],
      ["not", "an", "object with error"],
      {},
      { error: 123 },
      { message: null },
      { detail: "unrecognized key" },
    ]) {
      const e = new ApiError(503, body, "503 Service Unavailable");
      expect(e.message).toBe("503 Service Unavailable");
      expect(e.body).toBe(body); // raw body always preserved for callers
    }
  });
});

// ---------------------------------------------------------------------------
// api() — response handling around the extraction (fetch stubbed).
// ---------------------------------------------------------------------------

function stubFetch(
  status: number,
  body: string,
  contentType = "application/json",
  statusText = ""
) {
  const fn = vi.fn(async () =>
    new Response(status === 204 ? null : body, {
      status,
      statusText,
      headers: { "Content-Type": contentType },
    })
  );
  vi.stubGlobal("fetch", fn);
  return fn;
}

afterEach(() => {
  vi.unstubAllGlobals();
});

describe("api()", () => {

  it("returns undefined on 204", async () => {
    stubFetch(204, "");
    await expect(api("/api/x")).resolves.toBeUndefined();
  });

  it("keeps extra envelope fields (shadowed-secret hint) on .body", async () => {
    stubFetch(
      409,
      JSON.stringify({
        error: "DATABASE_URL is shadowed by a project-scoped secret",
        code: "shadowed",
        key: "DATABASE_URL",
        scope: "project",
      })
    );
    const err = (await api("/api/x").catch((e: unknown) => e)) as ApiError;
    expect(err.code).toBe("shadowed");
    expect((err.body as { key: string }).key).toBe("DATABASE_URL");
  });
});

describe("X-Kuso-Warning", () => {
  function stubWarning(status: number) {
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => new Response(null, { status, headers: { "X-Kuso-Warning": "env refresh failed" } })),
    );
    const seen: ApiWarning[] = [];
    const off = onApiWarning((w) => seen.push(w));
    return { seen, off };
  }

  it("ignores it on reads", async () => {
    const { seen, off } = stubWarning(204);
    await api("/api/projects/p/addons");
    off();
    expect(seen).toEqual([]);
  });
});

// r5 M3: the control-plane database outage is a banner, and Traefik's bare
// 503 reads as the server not being ready.
describe("control-plane database state", () => {
  function stub(status: number, body: string | null, headers: Record<string, string>) {
    vi.stubGlobal("fetch", vi.fn(async () => new Response(body, { status, headers })));
  }

  it("turns on from any kuso answer and off only from kuso-server", async () => {
    const seen: boolean[] = [];
    const off = onControlPlaneDB((d) => seen.push(d));
    stub(200, "{}", { "X-Kuso-Db": "unavailable", "X-Kuso-Server-Version": "v1" });
    await api("/api/projects");
    expect(getControlPlaneDBDown()).toBe(true);
    stub(200, "{}", {});
    await api("/api/projects");
    expect(getControlPlaneDBDown()).toBe(true);
    stub(200, "{}", { "X-Kuso-Server-Version": "v1" });
    await api("/api/projects");
    off();
    expect(getControlPlaneDBDown()).toBe(false);
    expect(seen).toEqual([true, false]);
  });

  it("names Traefik's no available server", async () => {
    stub(503, "no available server", { "Content-Type": "text/plain" });
    const err = (await api("/api/projects").catch((e: unknown) => e)) as ApiError;
    expect(err.status).toBe(503);
    expect(err.code).toBe("server_not_ready");
    expect(err.message).toMatch(/not ready/);
  });
});

describe("unreachable server", () => {
  const answer = (status: number, headers: Record<string, string> = {}) =>
    vi.stubGlobal("fetch", vi.fn(async () => new Response("{}", { status, headers })));

  beforeEach(async () => {
    answer(200);
    await api("/api/projects");
  });

  it("starts when a proxy answers for kuso or nothing answers, and ends when kuso does", async () => {
    const seen: boolean[] = [];
    const off = onUnreachable((since) => seen.push(since !== null));
    answer(502);
    await api("/api/projects").catch(() => undefined);
    const since = getUnreachableSince();
    expect(since).not.toBeNull();
    vi.stubGlobal("fetch", vi.fn(async () => Promise.reject(new TypeError("Failed to fetch"))));
    await api("/api/projects").catch(() => undefined);
    expect(getUnreachableSince()).toBe(since);
    // kuso-server's own refusal is still an answer.
    answer(503, { "X-Kuso-Server-Version": "v1" });
    await api("/api/projects").catch(() => undefined);
    off();
    expect(getUnreachableSince()).toBeNull();
    expect(seen).toEqual([true, false]);
  });

  it("is not started by a request the page gave up on", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => Promise.reject(new DOMException("aborted", "AbortError"))));
    await api("/api/projects").catch(() => undefined);
    expect(getUnreachableSince()).toBeNull();
  });
});

describe("clearJwt", () => {
  it("says when the server could not revoke the session", async () => {
    vi.stubGlobal("window", {});
    vi.stubGlobal("fetch", vi.fn(async () => new Response("{}", { status: 503 })));
    expect(await clearJwt()).toBe(false);
    vi.stubGlobal("fetch", vi.fn(async () => new Response(null, { status: 204 })));
    expect(await clearJwt()).toBe(true);
    vi.unstubAllGlobals();
  });
});
