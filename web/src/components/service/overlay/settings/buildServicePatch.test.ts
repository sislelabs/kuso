import { describe, expect, it } from "vitest";
import type { KusoService } from "@/types/projects";
import { fromSvc } from "./_primitives";
import { buildServicePatch, fieldDiffValues } from "./buildServicePatch";

function load(spec: Record<string, unknown>) {
  const svc = { metadata: { name: "p-web" }, spec } as unknown as KusoService;
  return { base: fromSvc(svc), stored: svc.spec };
}

describe("resources", () => {
  it("keeps the quantities the form has no field for", () => {
    const { base, stored } = load({
      resources: { requests: { cpu: 1, memory: "1Gi", "ephemeral-storage": "2Gi" }, limits: { "nvidia.com/gpu": 1 } },
    });
    expect(base.cpuRequest).toBe("1");
    expect(buildServicePatch({ ...base, memRequest: "2Gi" }, base, stored)).toEqual({
      body: {
        resources: { requests: { cpu: "1", memory: "2Gi", "ephemeral-storage": "2Gi" }, limits: { "nvidia.com/gpu": "1" } },
      },
    });
  });
  it("refuses memory typed with the milli suffix", () => {
    const { base, stored } = load({ resources: { limits: { memory: "256Mi" } } });
    expect(buildServicePatch({ ...base, memLimit: "512m" }, base, stored)).toEqual({
      error: 'Memory limit "512m" means 512 thousandths of a byte. Did you mean 512Mi?',
    });
  });
  it("still clears a block that held nothing else", () => {
    const { base, stored } = load({ resources: { requests: { cpu: "1" } } });
    expect(buildServicePatch({ ...base, cpuRequest: "" }, base, stored)).toEqual({ body: { resources: {} } });
  });
});

describe("repo", () => {
  it("refuses a branch, path or token the server would drop for want of a URL", () => {
    const { base, stored } = load({});
    for (const edit of [{ repoBranch: "dev" }, { repoPath: "apps/web" }, { repoToken: "t" }]) {
      expect(buildServicePatch({ ...base, ...edit }, base, stored)).toHaveProperty("error");
    }
  });
  it("lets the URL be cleared to follow the project again", () => {
    const { base, stored } = load({ repo: { url: "https://github.com/a/b", defaultBranch: "main" } });
    expect(buildServicePatch({ ...base, repoURL: "" }, base, stored)).toHaveProperty("body.repo.url", "");
  });
});

describe("volumes", () => {
  it("checks only new and changed rows", () => {
    const long = "a".repeat(40);
    const { base, stored } = load({ volumes: [{ name: long, mountPath: "/data", sizeGi: 1 }] });
    const grown = { ...base, volumes: [{ ...base.volumes[0], sizeGi: 5 }] };
    expect(buildServicePatch(grown, base, stored)).toHaveProperty("body.volumes.0.sizeGi", 5);
    const added = { ...base, volumes: [...base.volumes, { name: `${long}b`, mountPath: "/x", sizeGi: 1 }] };
    expect(buildServicePatch(added, base, stored)).toHaveProperty("error");
  });
});

describe("fieldDiffValues", () => {
  it("shows what a deploy check edit changes", () => {
    const { base } = load({ verify: { checks: [{ path: "/" }] } });
    expect(fieldDiffValues("verify", base, { ...base, verifyChecks: "/a" })).toEqual(["watch 2m · checks: /", "watch 2m · checks: /a"]);
  });
});
