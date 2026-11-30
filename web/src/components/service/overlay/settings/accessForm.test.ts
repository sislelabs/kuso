import { describe, expect, it } from "vitest";
import { accessStatus, maintenanceBody, messageError, minutesError, parseRanges, passwordError, rangesError, usernameError } from "./accessForm";

describe("access form", () => {
  it("matches the server's limits", () => {
    expect(passwordError("")).toBeNull();
    expect(passwordError("1234567")).not.toBeNull();
    expect(passwordError("12345678")).toBeNull();
    expect(passwordError("a".repeat(73))).not.toBeNull();
    expect(passwordError("я".repeat(37))).not.toBeNull();
    expect(usernameError("")).toBeNull();
    expect(usernameError("a:b")).not.toBeNull();
    expect(messageError("я".repeat(280))).toBeNull();
    expect(messageError("я".repeat(281))).not.toBeNull();
    expect(minutesError("")).toBeNull();
    expect(minutesError("0")).not.toBeNull();
    expect(minutesError("1.5")).not.toBeNull();
    expect(minutesError("1440")).toBeNull();
    expect(minutesError("1441")).not.toBeNull();
  });

  it("builds the request body", () => {
    expect(maintenanceBody(false, "x", "5")).toEqual({ enabled: false });
    expect(maintenanceBody(true, "  ", "")).toEqual({ enabled: true });
    expect(maintenanceBody(true, " back soon ", "30")).toEqual({ enabled: true, message: "back soon", retryAfterSeconds: 1800 });
  });

  it("reads an allowlist", () => {
    expect(parseRanges(" 203.0.113.7\n198.51.100.0/24, 2001:db8::/32 ")).toEqual(["203.0.113.7", "198.51.100.0/24", "2001:db8::/32"]);
    expect(rangesError("")).toBeNull();
    expect(rangesError("203.0.113.7\n2001:db8::1/128")).toBeNull();
    expect(rangesError("shop.com")).toContain("shop.com");
    expect(rangesError("0.0.0.0/0")).toContain("every address");
    expect(rangesError("::/0")).toContain("every address");
    expect(rangesError(Array.from({ length: 51 }, (_, i) => `10.0.0.${i}`).join("\n"))).toContain("51");
  });

  it("summarises the env", () => {
    const spec = { project: "p", service: "s", kind: "custom" as const };
    expect(accessStatus(undefined)).toBeUndefined();
    expect(accessStatus({ spec })).toBeUndefined();
    expect(accessStatus({ spec: { ...spec, basicAuthSecret: "x", maintenance: { enabled: true } } })).toBe("password · maintenance");
  });
});
