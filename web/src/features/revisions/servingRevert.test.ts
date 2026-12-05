import { describe, expect, it } from "vitest";
import { describeServingChange, withoutRegistry } from "./servingRevert";

describe("withoutRegistry", () => {
  it("drops kuso's in-cluster registry and keeps others", () => {
    expect(withoutRegistry("kuso-registry.kuso.svc.cluster.local:5000/shop/web:abc")).toBe("shop/web:abc");
    expect(withoutRegistry("ghcr.io/acme/web:1.2")).toBe("ghcr.io/acme/web:1.2");
    expect(withoutRegistry("nginx:1.27")).toBe("nginx:1.27");
  });

  it("applies to image changes in the revert plan", () => {
    expect(
      describeServingChange({
        field: "image",
        action: "change",
        from: "kuso-registry.kuso.svc.cluster.local:5000/shop/web:b",
        to: "kuso-registry.kuso.svc.cluster.local:5000/shop/web:a",
        scope: "environment",
      }),
    ).toBe("shop/web:b → shop/web:a");
  });
});
