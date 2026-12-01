import { describe, expect, it } from "vitest";
import type { KusoEnvironment } from "@/types/projects";
import { promotableFrom } from "./promote";

function env(group: string, over: Partial<KusoEnvironment["spec"]> = {}, annotations: Record<string, string> = {}): KusoEnvironment {
  return {
    metadata: { name: `shop-web-${group}`, labels: { "kuso.sislelabs.com/env": group }, annotations },
    spec: { project: "shop", service: "shop-web", kind: "production", image: { repository: "r", tag: "v2" }, ...over },
  } as KusoEnvironment;
}

describe("promotableFrom", () => {
  it("offers a named environment's image", () => {
    expect(promotableFrom("shop", "web", env("staging"))).toEqual({ service: "web", from: "staging", tag: "v2" });
  });
  it("promotes an env-group clone to the service it was cloned from", () => {
    const e = env("staging", { service: "shop-web-staging" }, { "kuso.sislelabs.com/env-group-source-service": "shop-web" });
    expect(promotableFrom("shop", "web-staging", e)?.service).toBe("web");
  });
  it("offers nothing from production, a preview or an environment with no image", () => {
    expect(promotableFrom("shop", "web", env("production"))).toBeUndefined();
    expect(promotableFrom("shop", "web", env("preview-pr-7", { kind: "preview" }))).toBeUndefined();
    expect(promotableFrom("shop", "web", env("staging", { image: undefined }))).toBeUndefined();
    expect(promotableFrom("shop", "web", undefined)).toBeUndefined();
  });
});
