import { describe, expect, it } from "vitest";
import { plainReason } from "./plain-status";

describe("plainReason", () => {
  it("names the common kubelet reasons in plain words", () => {
    for (const raw of ["CrashLoopBackOff", "ImagePullBackOff", "OOMKilled", "Pending", "CreateContainerConfigError"]) {
      const p = plainReason(raw);
      expect(p, raw).not.toBeNull();
      expect(p?.sentence).not.toMatch(/\b(pods?|containers?|kube\w*|\w*BackOff|OOM\w*)\b/i);
    }
  });

  it("returns null for reasons it doesn't know", () => {
    expect(plainReason("SomethingNew")).toBeNull();
    expect(plainReason(undefined)).toBeNull();
  });
});
