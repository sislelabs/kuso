import { describe, expect, it } from "vitest";
import { ApiError } from "@/lib/api-client";
import { isCopiesRefusal } from "./CopiesNotice";

describe("isCopiesRefusal", () => {
  // Taken for a copies refusal, a busy service's 409 showed nothing at all:
  // the dialog already listed the copies.
  it("is only the 409 for copies the delete didn't mention", () => {
    const err = (code: string) => new ApiError(409, { error: "x", code }, "409");
    expect(isCopiesRefusal(err("has_environments"))).toBe(true);
    expect(isCopiesRefusal(err("conflict"))).toBe(false);
    expect(isCopiesRefusal(new Error("x"))).toBe(false);
  });
});
