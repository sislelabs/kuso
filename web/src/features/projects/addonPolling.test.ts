import { describe, expect, it } from "vitest";
import type { AddonStatus } from "@/lib/status";
import { addonSettling } from "./hooks";

// r5 ux L7: the addon list is polled while any addon is still settling.
describe("addonSettling", () => {
  it("is every state but live and external", () => {
    const settling: AddonStatus[] = ["provisioning", "degraded", "failing", "stuck", "unknown"];
    expect(settling.every(addonSettling)).toBe(true);
    expect(addonSettling("live")).toBe(false);
    expect(addonSettling("external")).toBe(false);
  });
});
