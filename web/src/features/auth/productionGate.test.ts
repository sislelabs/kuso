import { describe, expect, it } from "vitest";
import { PRODUCTION_GATE, productionGate } from "./hooks";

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
