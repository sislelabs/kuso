import { describe, expect, it } from "vitest";
import { coversEnvironment, envLimitLabel, envLimitOptions, parseEnvLimit } from "./envLimit";

describe("environment limits", () => {
  it("offers no limit, all but production and each environment, never production", () => {
    expect(envLimitOptions(["production", "staging", "qa"], [])).toEqual([[], ["non-production"], ["staging"], ["qa"]]);
  });

  it("keeps a limit set elsewhere selectable", () => {
    expect(envLimitOptions(["staging"], ["qa", "staging"])).toContainEqual(["qa", "staging"]);
    expect(parseEnvLimit("qa,staging")).toEqual(["qa", "staging"]);
    expect(parseEnvLimit("")).toEqual([]);
    expect(envLimitLabel(["qa", "staging"])).toBe("Only qa, staging");
  });

  it("never covers production", () => {
    expect(coversEnvironment(["staging"], "staging")).toBe(true);
    expect(coversEnvironment(["staging"], "qa")).toBe(false);
    expect(coversEnvironment(["non-production"], "preview-pr-7")).toBe(true);
    for (const limit of [["non-production"], ["production"], []]) {
      expect(coversEnvironment(limit, "production")).toBe(false);
      expect(coversEnvironment(limit, "")).toBe(false);
    }
  });
});
