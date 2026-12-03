import { describe, expect, it, vi } from "vitest";

const apiMock = vi.hoisted(() => vi.fn());
vi.mock("@/lib/api-client", () => ({ api: apiMock }));

import { launchPlanAddons } from "./api";

describe("launchPlanAddons", () => {
  it("suggests the addons kuso launch plans for a repo URL", async () => {
    apiMock.mockResolvedValue({ addons: [{ name: "db", kind: "postgres", why: "package.json depends on pg" }] });
    await expect(launchPlanAddons({ repoUrl: "https://github.com/a/b", branch: "main" })).resolves.toEqual([
      { kind: "postgres", reason: "package.json depends on pg" },
    ]);
    expect(apiMock).toHaveBeenCalledWith("/api/launch/plan", {
      method: "POST",
      body: { repoUrl: "https://github.com/a/b", branch: "main", path: undefined },
    });
  });

  it("asks nothing for a private repo", async () => {
    apiMock.mockClear();
    expect(await launchPlanAddons({ repoUrl: "https://github.com/a/b", token: "t" })).toEqual([]);
    expect(apiMock).not.toHaveBeenCalled();
  });

  it("suggests nothing when the read fails", async () => {
    apiMock.mockImplementation(() => Promise.reject(new Error("404")));
    expect(await launchPlanAddons({ repoUrl: "https://github.com/a/b" })).toEqual([]);
  });
});
