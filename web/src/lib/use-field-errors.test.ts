import { describe, expect, it } from "vitest";
import { failingFields } from "./use-field-errors";

describe("failingFields", () => {
  it("keeps form order, so focus lands on the first failing field", () => {
    expect(failingFields({ name: "Enter a name", schedule: false, url: "Enter a URL" })).toEqual([
      ["name", "Enter a name"],
      ["url", "Enter a URL"],
    ]);
  });

  it("is empty when every check passed", () => {
    expect(failingFields({ name: false, url: "", dsn: undefined })).toEqual([]);
  });
});
