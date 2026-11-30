import { describe, expect, it } from "vitest";

import { assertScopeApplied, FULL_SCOPE, scopeLabel, scopeRequest } from "./token-scope";

describe("token scope", () => {
  it("sends nothing for an unrestricted token", () => {
    expect(scopeRequest(FULL_SCOPE)).toEqual({});
    expect(scopeRequest({ access: "full", projects: ["a"] })).toEqual({ access: "full", projects: ["a"] });
  });

  it("rejects a token an older server issued unscoped", () => {
    const asked = { access: "read" as const, projects: ["a"] };
    expect(() => assertScopeApplied(asked, {})).toThrow(/ignored the requested scope/);
    expect(() => assertScopeApplied(asked, { access: "read", projects: [] })).toThrow();
    expect(assertScopeApplied(asked, asked)).toBe(asked);
    expect(assertScopeApplied(FULL_SCOPE, {})).toEqual({});
  });

  it("labels rows", () => {
    expect(scopeLabel({})).toBe("Full access");
    expect(scopeLabel({ access: "deploy", projects: ["shop"] })).toBe("Deploy · shop");
    expect(scopeLabel({ access: "read", projects: ["a", "b", "c"] })).toBe("Read · 3 projects");
  });
});
