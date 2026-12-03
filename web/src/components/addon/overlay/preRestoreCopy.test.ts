import { describe, expect, it } from "vitest";
import type { KusoAddon } from "@/types/projects";
import { noPreRestoreCopy } from "./preRestoreCopy";

const addon = (spec: Partial<KusoAddon["spec"]>) => ({ spec: { kind: "postgres", ...spec } }) as Pick<KusoAddon, "spec">;

// The restore dialog promised a "Before a restore" copy into a staging
// database with backups off; the server took none.
describe("noPreRestoreCopy", () => {
  it("is null only when the server runs the addon's backup first", () => {
    expect(noPreRestoreCopy(addon({ backup: { schedule: "0 3 * * *" } } as Partial<KusoAddon["spec"]>))).toBeNull();
  });
  it("names why no copy is taken", () => {
    expect(noPreRestoreCopy(addon({}))).toBe("it has no backup schedule");
    expect(noPreRestoreCopy(addon({ useInstanceAddon: "pg", backup: { schedule: "0 3 * * *" } } as Partial<KusoAddon["spec"]>))).toMatch(
      /shared instance database pg/,
    );
    expect(noPreRestoreCopy(addon({ kind: "s3", backup: { schedule: "0 3 * * *" } } as Partial<KusoAddon["spec"]>))).toMatch(/s3/);
    expect(noPreRestoreCopy(undefined)).not.toBeNull();
  });
});
