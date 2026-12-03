import { describe, expect, it } from "vitest";

import { assertScopeApplied, FULL_SCOPE, scopeLabel, scopeRequest } from "./token-scope";

describe("token scope", () => {
  it("sends nothing for an unrestricted token", () => {
    expect(scopeRequest(FULL_SCOPE)).toEqual({});
    const limited = { access: "full" as const, projects: ["a"], environments: [] };
    expect(scopeRequest(limited)).toEqual(limited);
    const envs = { access: "full" as const, projects: [], environments: ["staging"] };
    expect(scopeRequest(envs)).toEqual(envs);
  });

  it("rejects a token an older server issued unscoped", () => {
    const asked = { access: "read" as const, projects: ["a"], environments: [] };
    expect(() => assertScopeApplied(asked, {})).toThrow(/ignored the requested scope/);
    expect(() => assertScopeApplied(asked, { access: "read", projects: [] })).toThrow();
    expect(assertScopeApplied(asked, asked)).toBe(asked);
    expect(assertScopeApplied(FULL_SCOPE, {})).toEqual({});
  });

  it("rejects a token a server without environments issued", () => {
    const asked = { access: "full" as const, projects: ["a"], environments: ["staging"] };
    expect(() => assertScopeApplied(asked, { access: "full", projects: ["a"] })).toThrow(/ignored/);
    expect(() => assertScopeApplied(asked, { ...asked, environments: ["qa"] })).toThrow();
    expect(assertScopeApplied(asked, asked)).toBe(asked);
  });

  it("asks for data access only on a read token", () => {
    const read = { access: "read" as const, projects: [], environments: [], data: true };
    expect(scopeRequest(read)).toEqual(read);
    expect(scopeRequest({ ...read, access: "deploy" })).toEqual({ access: "deploy", projects: [], environments: [] });
    expect(() => assertScopeApplied(read, { access: "read", projects: [], environments: [] })).toThrow(/ignored/);
    expect(assertScopeApplied(read, read)).toBe(read);
    expect(scopeLabel(read)).toBe("Read · with data");
  });

  it("labels rows", () => {
    expect(scopeLabel({})).toBe("Full access");
    expect(scopeLabel({ access: "deploy", projects: ["shop"] })).toBe("Deploy · shop");
    expect(scopeLabel({ access: "read", projects: ["a", "b", "c"] })).toBe("Read · 3 projects");
    expect(scopeLabel({ access: "full", projects: ["shop"], environments: ["staging"] })).toBe("Full access · shop · staging");
    expect(scopeLabel({ access: "deploy", environments: ["a", "b", "c"] })).toBe("Deploy · 3 environments");
  });
});
