import { describe, expect, it } from "vitest";
import { customPublicHost, headersToText, parseHeaders, pathError, ruleLabels, rulesFor } from "./domainRules";

describe("customPublicHost", () => {
  it("skips redirects and prefers a whole host over a path", () => {
    const spec = {
      additionalHosts: ["www.shop.io", "x.io", "shop.io"],
      domainRoutes: [
        { host: "www.shop.io", redirectTo: "shop.io" },
        { host: "x.io", path: "/api" },
      ],
    };
    expect(customPublicHost(spec)).toEqual({ host: "shop.io", path: "" });
    expect(customPublicHost({ ...spec, additionalHosts: ["www.shop.io", "x.io"] })).toEqual({ host: "x.io", path: "/api" });
    expect(customPublicHost({ ...spec, additionalHosts: ["www.shop.io"] })).toBeUndefined();
    expect(customPublicHost(undefined)).toBeUndefined();
  });
});

describe("rules", () => {
  it("finds a host case-insensitively and labels its rules", () => {
    const r = rulesFor({ domainRoutes: [{ host: "Shop.io", path: "/api", stripPath: true, headers: { A: "b" } }] }, "shop.io");
    expect(ruleLabels(r)).toEqual(["Only /api, stripped", "1 response header"]);
    expect(ruleLabels(rulesFor({}, "shop.io"))).toEqual([]);
  });
  it("round-trips headers and refuses anything else", () => {
    const headers = { "X-Frame-Options": "DENY", "Cache-Control": "no-store, max-age=0" };
    expect(parseHeaders(headersToText(headers))).toEqual({ ok: true, headers });
    expect(parseHeaders("nope").ok).toBe(false);
    expect(parseHeaders("X Y: a").ok).toBe(false);
    expect(parseHeaders("X-A:").ok).toBe(false);
    expect(parseHeaders("\n\n")).toEqual({ ok: true, headers: {} });
  });
  it("checks paths", () => {
    for (const ok of ["", "/", "/api", "/api/v1/", "/a.b_c~d-e"]) expect(pathError(ok)).toBeNull();
    for (const bad of ["api", "/a b", "/a//b", "/a?b", "/a`"]) expect(pathError(bad)).not.toBeNull();
  });
});
