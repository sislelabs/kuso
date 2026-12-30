import { describe, expect, it } from "vitest";
import { ApiError } from "@/lib/api-client";
import { friendlyApiError, projectNameError, projectSlugFromRepo, serviceNameError, serviceSlugError } from "./names";

describe("projectNameError", () => {
  it("rejects names the server reserves, including summary", () => {
    expect(projectNameError("summary")).toMatch(/reserved/);
    expect(projectNameError("pulse")).toMatch(/reserved/);
    expect(projectNameError("new")).toMatch(/reserved/);
    expect(projectNameError("kuso-x")).toMatch(/kuso-/);
  });

  it("caps length at the server's 31, which leaves room for a service name", () => {
    expect(projectNameError("a".repeat(31))).toBeNull();
    expect(projectNameError("a".repeat(32))).toMatch(/at most 31/);
    expect(projectNameError("import")).toMatch(/reserved/);
  });
});

describe("projectSlugFromRepo", () => {
  it("produces names the server accepts for awkward repos", () => {
    for (const repo of ["2048-game", "kuso-site", "x".repeat(70), "new", "Foo_Bar.js", "---"]) {
      const slug = projectSlugFromRepo(repo);
      expect(projectNameError(slug), `${repo} → ${slug}`).toBeNull();
    }
  });

  it("avoids existing project names", () => {
    expect(projectSlugFromRepo("site", new Set(["site", "site-2"]))).toBe("site-3");
  });
});

describe("serviceSlugError", () => {
  it("keeps <project>-<svc>-production within helm's 53 chars", () => {
    const project = "p".repeat(30);
    // 30 + 1 + 10 + 11 = 52
    expect(serviceSlugError(project, "s".repeat(10))).toBeNull();
    expect(serviceSlugError(project, "s".repeat(11))).toBeNull();
    expect(serviceSlugError(project, "s".repeat(12))).toMatch(/at most 11/);
  });
});

describe("friendlyApiError", () => {
  it("strips the wrapped sentinel prefix", () => {
    const e = new ApiError(400, { error: "projects: invalid: name must be 40 characters or fewer" }, "Bad Request");
    expect(friendlyApiError(e, "Failed")).toBe("Name must be 40 characters or fewer");
  });

  it("explains a bare internal error", () => {
    const e = new ApiError(500, { error: "internal" }, "Internal Server Error");
    expect(friendlyApiError(e, "Failed to add service")).toMatch(/^Failed to add service: .*HTTP 500/);
  });
});

describe("serviceNameError", () => {
  it("refuses on rename what create refuses", () => {
    expect(serviceNameError("shop", "new")).toMatch(/reserved/);
    expect(serviceNameError("shop", "abcdefghijklmnopqrstuvwxyz01234")).toMatch(/at most 30/);
    expect(serviceNameError("shop", "Web_1")).toMatch(/lowercase/);
    expect(serviceNameError("a-really-long-project-name-layout-check0", "ab")).toMatch(/too long/);
    expect(serviceNameError("shop", "books")).toBeNull();
    expect(serviceNameError("shop", "abcdefghijklmnopqrstuvwxyz0123")).toBeNull();
  });
});
