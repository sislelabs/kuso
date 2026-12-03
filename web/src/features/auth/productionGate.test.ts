import { describe, expect, it } from "vitest";
import { NEEDS_EDITOR, PRODUCTION_GATE, PRODUCTION_NEEDS_ADMIN, noWriteReason, productionGate } from "./hooks";

describe("productionGate", () => {
  it("holds editors on production and what it shares", () => {
    expect(productionGate("editor", "production", false)).toBe(PRODUCTION_GATE);
    expect(productionGate("editor", undefined, false)).toBe(PRODUCTION_GATE);
    expect(productionGate("editor", "", false)).toBe(PRODUCTION_GATE);
  });
  it("holds nobody else, nowhere else, and not with the setting on", () => {
    expect(productionGate("editor", "staging", false)).toBeUndefined();
    expect(productionGate("editor", "preview-pr-7", false)).toBeUndefined();
    expect(productionGate("admin", "production", false)).toBeUndefined();
    expect(productionGate("viewer", "production", false)).toBeUndefined();
    expect(productionGate("editor", "production", true)).toBeUndefined();
  });
});

describe("noWriteReason", () => {
  it("says production takes an admin, for editors and viewers alike", () => {
    expect(noWriteReason("editor", "production", false)).toBe(PRODUCTION_GATE);
    expect(noWriteReason("viewer", "production", false)).toBe(PRODUCTION_NEEDS_ADMIN);
    expect(noWriteReason("viewer", undefined, false)).toBe(PRODUCTION_NEEDS_ADMIN);
  });
  it("asks for an editor elsewhere, or when editors may change production", () => {
    expect(noWriteReason("viewer", "staging", false)).toBe(NEEDS_EDITOR);
    expect(noWriteReason("viewer", "production", true)).toBe(NEEDS_EDITOR);
  });
});
