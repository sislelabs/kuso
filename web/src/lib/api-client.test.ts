import { afterEach, describe, expect, it, vi } from "vitest";
import { api, ApiError, getControlPlaneDBDown, isUnroutedEndpoint, onApiWarning, onControlPlaneDB, type ApiWarning } from "./api-client";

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

  it("prefers a non-empty string body (conflict passthrough)", () => {
    const e = new ApiError(409, "addon foo/bar already exists", "409 Conflict");
    expect(e.message).toBe("addon foo/bar already exists");
    expect(e.status).toBe(409);
    expect(e.body).toBe("addon foo/bar already exists");
  });

  it("trims the string body", () => {
    const e = new ApiError(409, "  spaced out  \n", "409 Conflict");
    expect(e.message).toBe("spaced out");
  });

  it("falls back past an empty/whitespace-only string body", () => {
    expect(new ApiError(500, "", "500 Internal Server Error").message).toBe(
      "500 Internal Server Error"
    );
    expect(new ApiError(500, "   \n\t", "500 Internal Server Error").message).toBe(
      "500 Internal Server Error"
    );
  });

  it("unwraps {error: string}", () => {
    const e = new ApiError(400, { error: "name is required" }, "400 Bad Request");
    expect(e.message).toBe("name is required");
  });

  it("unwraps {message: string}", () => {
    const e = new ApiError(400, { message: "invalid spec" }, "400 Bad Request");
    expect(e.message).toBe("invalid spec");
  });

  it("prefers .error over .message when both are present", () => {
    const e = new ApiError(
      422,
      { error: "from error", message: "from message" },
      "422 Unprocessable Entity"
    );
    expect(e.message).toBe("from error");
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

  it("surfaces the envelope's machine code as .code", () => {
    const e = new ApiError(
      404,
      { error: "service not found", code: "not_found" },
      "404 Not Found"
    );
    expect(e.message).toBe("service not found");
    expect(e.code).toBe("not_found");
  });

  it("leaves .code undefined for non-envelope bodies", () => {
    expect(new ApiError(409, "plain text conflict", "409 Conflict").code).toBeUndefined();
    expect(new ApiError(400, { error: "x" }, "400 Bad Request").code).toBeUndefined();
    expect(new ApiError(400, { error: "x", code: 42 }, "400 Bad Request").code).toBeUndefined();
  });

  it("is an Error with the status attached", () => {
    const e = new ApiError(404, "not found", "404 Not Found");
    expect(e).toBeInstanceOf(Error);
    expect(e).toBeInstanceOf(ApiError);
    expect(e.status).toBe(404);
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
  it("returns parsed JSON on success", async () => {
    stubFetch(200, JSON.stringify({ ok: true, n: 3 }));
    await expect(api("/api/x")).resolves.toEqual({ ok: true, n: 3 });
  });

  it("returns undefined on 204", async () => {
    stubFetch(204, "");
    await expect(api("/api/x")).resolves.toBeUndefined();
  });

  it("throws ApiError carrying the text body on a text/plain 409", async () => {
    stubFetch(409, "addon foo/bar already exists", "text/plain");
    const err = (await api("/api/x").catch((e: unknown) => e)) as ApiError;
    expect(err).toBeInstanceOf(ApiError);
    expect(err.status).toBe(409);
    expect(err.message).toBe("addon foo/bar already exists");
  });

  it("throws ApiError with the JSON error field unwrapped", async () => {
    stubFetch(400, JSON.stringify({ error: "branch must not contain slashes" }));
    const err = (await api("/api/x").catch((e: unknown) => e)) as ApiError;
    expect(err).toBeInstanceOf(ApiError);
    expect(err.message).toBe("branch must not contain slashes");
    expect(err.body).toEqual({ error: "branch must not contain slashes" });
  });

  it("treats a non-JSON error body as text, not a parse crash", async () => {
    stubFetch(502, "<html>bad gateway</html>", "text/html");
    const err = (await api("/api/x").catch((e: unknown) => e)) as ApiError;
    expect(err).toBeInstanceOf(ApiError);
    expect(err.body).toBe("<html>bad gateway</html>");
    expect(err.message).toBe("The server didn't answer (502)");
  });

  it("parses the full server envelope {error, code} end to end", async () => {
    stubFetch(
      409,
      JSON.stringify({ error: "addon foo/bar already exists", code: "conflict" })
    );
    const err = (await api("/api/x").catch((e: unknown) => e)) as ApiError;
    expect(err).toBeInstanceOf(ApiError);
    expect(err.status).toBe(409);
    expect(err.message).toBe("addon foo/bar already exists");
    expect(err.code).toBe("conflict");
    expect(err.body).toEqual({
      error: "addon foo/bar already exists",
      code: "conflict",
    });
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

  it("falls back to '<status> <statusText>' when the error body is empty", async () => {
    stubFetch(500, "", "application/json", "Internal Server Error");
    const err = (await api("/api/x").catch((e: unknown) => e)) as ApiError;
    expect(err).toBeInstanceOf(ApiError);
    expect(err.message).toBe("500 Internal Server Error");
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

  it("reports the warning on a successful write, 204 included", async () => {
    const { seen, off } = stubWarning(204);
    await api("/api/projects/p/addons/db", { method: "DELETE" });
    off();
    expect(seen).toEqual([{ method: "DELETE", path: "/api/projects/p/addons/db", message: "env refresh failed" }]);
  });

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
