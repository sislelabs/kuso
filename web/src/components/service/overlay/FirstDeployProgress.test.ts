import { describe, expect, it } from "vitest";
import { firstDeployStep } from "./FirstDeployProgress";

describe("firstDeployStep", () => {
  it("follows the log when the build status still says pending", () => {
    expect(firstDeployStep("pending", "build", undefined)).toBe("build");
    expect(firstDeployStep("pending", "clone", undefined)).toBe("clone");
  });
  it("keeps queued builds at the clone and lets a stall or the rollout win", () => {
    expect(firstDeployStep("queued", "build", undefined)).toBe("clone");
    expect(firstDeployStep("running", "push", "build")).toBe("build");
    expect(firstDeployStep("start", "push", undefined)).toBe("start");
  });
});
