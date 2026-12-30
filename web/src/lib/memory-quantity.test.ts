import { describe, expect, it } from "vitest";
import { memoryQuantityError } from "./memory-quantity";

describe("memoryQuantityError", () => {
  it("refuses the milli suffix and suggests Mi", () => {
    expect(memoryQuantityError("Memory limit", " 512m ")).toBe('Memory limit "512m" means 512 thousandths of a byte. Did you mean 512Mi?');
  });
  it("takes a field the server left out as empty", () => {
    expect(memoryQuantityError("Memory limit", undefined)).toBeNull();
    expect(memoryQuantityError("Memory limit", null)).toBeNull();
  });
  it("leaves real memory amounts alone", () => {
    for (const v of ["", "512Mi", "1Gi", "500M", "1073741824", "1.5Gi"]) expect(memoryQuantityError("Memory", v)).toBeNull();
  });
});
