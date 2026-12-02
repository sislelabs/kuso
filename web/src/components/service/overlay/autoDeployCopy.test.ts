import { describe, expect, it } from "vitest";
import type { KusoServiceSpec } from "@/types/projects";
import { autoDeploySwitchCopy, pushDeployState } from "./AutoDeployBanner";

const spec = { runtime: "dockerfile", repo: { url: "https://github.com/acme/api", defaultBranch: "main" } } as KusoServiceSpec;

describe("autoDeploySwitchCopy", () => {
  it("says blocked, not plain Enabled, when the GitHub App is missing", () => {
    const state = pushDeployState({ spec, githubConfigured: false, repoAccess: "unknown" })!;
    const copy = autoDeploySwitchCopy(state);
    expect(copy.label).toBe("Enabled · blocked");
    expect(copy.blocked).toMatch(/connect the GitHub App/);
  });
  it("is Enabled when pushes really deploy, Paused when paused", () => {
    expect(autoDeploySwitchCopy(pushDeployState({ spec, githubConfigured: true, repoAccess: "ok" })!)).toEqual({ label: "Enabled" });
    expect(autoDeploySwitchCopy(pushDeployState({ spec: { ...spec, autoDeployPaused: true }, githubConfigured: false, repoAccess: "unknown" })!).label).toBe("Paused");
  });
  it("never says pushes deploy when the App can't see the repository", () => {
    const state = pushDeployState({ spec, githubConfigured: true, repoAccess: "none" })!;
    expect(state).toMatchObject({ on: false, reason: expect.stringContaining("acme/api") });
    expect(autoDeploySwitchCopy(state).label).toBe("Enabled · blocked");
    expect(pushDeployState({ spec, githubConfigured: true, repoAccess: "pending" })).toEqual({ on: false, checking: true });
  });
  // Only a confirmed App + repo access may claim pushes deploy. A failed or
  // forbidden check is unknown, not on.
  it("never says pushes deploy when the check failed or hasn't answered", () => {
    for (const githubConfigured of [true, undefined] as const) {
      const state = pushDeployState({ spec, githubConfigured, repoAccess: "unknown" })!;
      expect(state).toEqual({ on: false, unknown: true, repo: "acme/api", branch: "main" });
      expect(autoDeploySwitchCopy(state)).toEqual({ label: "Enabled", unverified: expect.stringMatching(/Couldn't check/) });
    }
    const checking = pushDeployState({ spec, githubConfigured: undefined, repoAccess: "pending" })!;
    expect(checking).toEqual({ on: false, checking: true });
    expect(autoDeploySwitchCopy(checking)).toEqual({ label: "Enabled", unverified: expect.stringMatching(/^Checking/) });
  });
  // Editors and viewers can't read the GitHub setup (403), so it's unknown:
  // that must not read as "pushes deploy automatically".
  it("claims nothing when the GitHub setup or repo access can't be read", () => {
    expect(pushDeployState({ spec, githubConfigured: undefined, repoAccess: "unknown" })).toBeNull();
    expect(pushDeployState({ spec, githubConfigured: true, repoAccess: "unknown" })).toBeNull();
  });
});
