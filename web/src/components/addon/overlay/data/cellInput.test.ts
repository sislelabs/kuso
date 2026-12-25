import { describe, expect, it } from "vitest";
import type { SQLColumn } from "@/features/projects";
import { toCellValue, validateCell } from "./cellInput";

const column = (over: Partial<SQLColumn>): SQLColumn => ({
  name: "active",
  dataType: "boolean",
  udtName: "bool",
  nullable: true,
  ordinal: 1,
  isEnum: false,
  ...over,
});

describe("a boolean with nothing chosen", () => {
  it("is refused instead of being saved as false", () => {
    expect(validateCell(column({}), "", false)).toBe("choose true, false or null");
    expect(validateCell(column({ nullable: false }), "", false)).toBe("choose true or false");
  });

  it("saves a chosen value or NULL as shown", () => {
    for (const raw of ["true", "false"]) {
      expect(validateCell(column({}), raw, false)).toBeNull();
      expect(toCellValue(column({}), raw, false)).toEqual({ value: raw === "true", isNull: false });
    }
    expect(validateCell(column({}), "", true)).toBeNull();
    expect(toCellValue(column({}), "", true)).toEqual({ value: null, isNull: true });
  });
});

describe("an enum", () => {
  const mood = column({ name: "mood", dataType: "USER-DEFINED", udtName: "mood", isEnum: true, enumValues: ["sad", "ok"] });

  it("only accepts one of its labels", () => {
    expect(validateCell(mood, "", false)).toBe("choose a value or null");
    expect(validateCell(mood, "ok", false)).toBeNull();
    expect(validateCell({ ...mood, enumValues: ["", "x"] }, "", false)).toBeNull();
  });
});
