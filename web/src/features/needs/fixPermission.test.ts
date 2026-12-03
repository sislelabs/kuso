import { describe, expect, it } from "vitest";
import { fixPermission } from "./api";

describe("fixPermission", () => {
  it("asks for the permission the production rule holds back from editors", () => {
    expect(fixPermission("rerun-backup")).toBe("addons:write");
    expect(fixPermission("grow-disk")).toBe("addons:write");
    expect(fixPermission("revert-config")).toBe("services:write");
    expect(fixPermission("restart")).toBe("services:deploy");
    expect(fixPermission("rollback")).toBe("services:deploy");
  });
});
