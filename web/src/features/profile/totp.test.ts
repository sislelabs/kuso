import { describe, expect, it } from "vitest";
import { ApiError } from "@/lib/api-client";
import { isCodeRequired, loginErrorMessage } from "@/features/auth/loginError";
import { groupSecret } from "./totp";

describe("two-factor login", () => {
  it("groups the secret for typing", () => {
    expect(groupSecret("ABCDEFGHIJ")).toBe("ABCD EFGH IJ");
    expect(groupSecret("ABCD")).toBe("ABCD");
  });

  it("tells a missing code from a wrong password", () => {
    const missing = new ApiError(401, { error: "two-factor code required", code: "totp_required" }, "");
    const wrong = new ApiError(401, { error: "x", code: "totp_invalid" }, "");
    const password = new ApiError(401, { error: "unauthorized", code: "unauthorized" }, "");
    expect(isCodeRequired(missing)).toBe(true);
    expect(isCodeRequired(wrong)).toBe(false);
    expect(isCodeRequired(password)).toBe(false);
    expect(loginErrorMessage(wrong)).toMatch(/code/);
    expect(loginErrorMessage(password)).toBe("Wrong username or password.");
  });
});
