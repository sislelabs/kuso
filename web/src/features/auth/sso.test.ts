import { describe, expect, it } from "vitest";
import { ssoErrorMessage, ssoStartPath } from "./sso";

describe("ssoStartPath", () => {
  it("passes on the page the user was going to", () => {
    expect(ssoStartPath("oauth2", "https://k.io/login?next=%2Fprojects%2Fshop%3Ftab%3Dlogs")).toBe(
      "/api/auth/oauth2?next=%2Fprojects%2Fshop%3Ftab%3Dlogs",
    );
  });

  it("drops a page on another site", () => {
    for (const next of ["https://evil.io/", "//evil.io", "/\t/evil.io"]) {
      expect(ssoStartPath("github", `https://k.io/login?next=${encodeURIComponent(next)}`)).toBe("/api/auth/github");
    }
    expect(ssoStartPath("github", "https://k.io/login")).toBe("/api/auth/github");
  });
});

describe("ssoErrorMessage", () => {
  it("words a known reason and never echoes an unknown one", () => {
    expect(ssoErrorMessage("?error=denied")).toMatch(/cancelled/);
    expect(ssoErrorMessage("?error=no_email")).toMatch(/verify one.*Email addresses/);
    expect(ssoErrorMessage("?error=<b>hi</b>")).toMatch(/didn't work/);
    expect(ssoErrorMessage("?error=constructor")).toMatch(/didn't work/);
    expect(ssoErrorMessage("?next=/projects")).toBeNull();
  });
});
