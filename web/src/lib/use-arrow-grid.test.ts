import { describe, expect, it } from "vitest";
import { nearestInRow } from "./use-arrow-grid";

// Three columns, two rows; the last row has one card.
const box = (col: number, row: number) => ({
  getBoundingClientRect: () => ({ left: col * 100, top: row * 60, bottom: row * 60 + 50, width: 90 }),
});
const grid = [box(0, 0), box(1, 0), box(2, 0), box(0, 1)];

describe("nearestInRow", () => {
  it("goes to the card straight below and above", () => {
    expect(nearestInRow(grid, 0, 1)).toBe(3);
    expect(nearestInRow(grid, 3, -1)).toBe(0);
  });

  it("falls to the nearest card when the row below is short", () => {
    expect(nearestInRow(grid, 2, 1)).toBe(3);
  });

  it("stays put at the edge", () => {
    expect(nearestInRow(grid, 1, -1)).toBe(-1);
    expect(nearestInRow(grid, 3, 1)).toBe(-1);
  });
});
