import { describe, expect, it } from "vitest";
import { focusIsLoose } from "./focus-return";

const body = { isConnected: true };

describe("focusIsLoose", () => {
  it("is loose on the body, nowhere, or on a removed element", () => {
    expect(focusIsLoose(body, body, null)).toBe(true);
    expect(focusIsLoose(null, body, null)).toBe(true);
    expect(focusIsLoose({ isConnected: false }, body, null)).toBe(true);
  });

  it("is loose inside a panel that is still animating out", () => {
    const inside = { isConnected: true };
    expect(focusIsLoose(inside, body, { contains: (n) => n === inside })).toBe(true);
  });

  it("is not loose where the caller deliberately put it", () => {
    expect(focusIsLoose({ isConnected: true }, body, { contains: () => false })).toBe(false);
  });
});
