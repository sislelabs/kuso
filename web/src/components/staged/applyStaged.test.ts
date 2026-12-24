import { beforeEach, describe, expect, it, vi } from "vitest";
import type { KusoService } from "@/types/projects";

const api = vi.hoisted(() => ({
  getService: vi.fn(),
  patchService: vi.fn(),
  setServiceEnvValue: vi.fn(),
  unsetServiceEnvVar: vi.fn(),
  triggerBuild: vi.fn(),
  applyServiceChanges: vi.fn(),
}));
vi.mock("@/features/services/api", () => api);
vi.mock("@/features/staged", () => ({ applyServiceChanges: api.applyServiceChanges }));

import { ApiError } from "@/lib/api-client";
import { ChangeRequested } from "@/lib/requestMode";
import { applyStagedService } from "./applyStaged";
import { fromSvc } from "@/components/service/overlay/settings/_primitives";
import { currentOf, envConflicts, envSeenOf, liveEnv } from "./liveEnv";

const svc = {
  spec: { port: 8080, runtime: "dockerfile", repo: { url: "https://github.com/a/b", defaultBranch: "main" } },
} as unknown as KusoService;

describe("applyStagedService", () => {
  beforeEach(() => {
    vi.resetAllMocks();
    api.getService.mockResolvedValue(svc);
    api.applyServiceChanges.mockResolvedValue({ results: [{ kind: "patch", ok: true }], rolledOut: true });
    api.triggerBuild.mockResolvedValue({ id: "b1" });
  });

  it("starts a build after applying a branch change", async () => {
    const out = await applyStagedService("p", "api", { settings: { fields: { repoBranch: "dev" }, base: { repoBranch: "main" } } }, "");
    expect(api.applyServiceChanges).toHaveBeenCalledOnce();
    expect(api.triggerBuild).toHaveBeenCalledWith("p", "api");
    expect(out.build).toEqual({ ok: true, result: { id: "b1" } });
  });

  it("doesn't build a change that only restarts pods", async () => {
    const out = await applyStagedService("p", "api", { settings: { fields: { port: "9090" }, base: { port: "8080" } } }, "");
    expect(api.triggerBuild).not.toHaveBeenCalled();
    expect(out.build).toBeUndefined();
  });

  it("doesn't build when the apply failed", async () => {
    api.applyServiceChanges.mockResolvedValue({ results: [{ kind: "patch", ok: false, error: "nope" }], rolledOut: false });
    await applyStagedService("p", "api", { settings: { fields: { repoBranch: "dev" }, base: { repoBranch: "main" } } }, "");
    expect(api.triggerBuild).not.toHaveBeenCalled();
  });

  it("reports a change request as requested, not failed, and builds nothing", async () => {
    api.applyServiceChanges.mockRejectedValue(new ChangeRequested("cr1"));
    const out = await applyStagedService("p", "api", { settings: { fields: { repoBranch: "dev" }, base: { repoBranch: "main" } } }, "");
    expect(out.requested?.id).toBe("cr1");
    expect(out.errors).toEqual({});
    expect(api.triggerBuild).not.toHaveBeenCalled();
    expect(api.patchService).not.toHaveBeenCalled();
  });

  it("sends what the review showed and applies nothing when it changed since", async () => {
    api.applyServiceChanges.mockRejectedValue(new ApiError(409, { error: "FLAG changed", code: "env_changed" }, "conflict"));
    const envSeen = { FLAG: { name: "FLAG", value: "a" } };
    const env = { set: [{ name: "FLAG", value: "b", before: "a", sensitive: false }], unset: [] };
    const out = await applyStagedService("p", "api", { env }, "", { envSeen });
    expect(api.applyServiceChanges.mock.calls[0]![2]).toMatchObject({ envSeen });
    expect(out.appliedEnv).toEqual([]);
    expect(Object.keys(out.errors)).toEqual(["request"]);
    expect(api.setServiceEnvValue).not.toHaveBeenCalled();
  });
});

describe("a setting changed after the review showed it", () => {
  const settings = { fields: { port: "9090" }, base: { port: "8080" } };
  const live = (port: number) => ({ spec: { ...svc.spec, port } }) as KusoService;
  const deploy = (seen?: number) => applyStagedService("p", "api", { settings }, "", seen === undefined ? {} : { settingsSeen: fromSvc(live(seen)) });
  beforeEach(() => {
    vi.resetAllMocks();
    api.getService.mockResolvedValue(live(7070));
    api.applyServiceChanges.mockResolvedValue({ results: [{ kind: "patch", ok: true }], rolledOut: true });
  });

  it("applies nothing", async () => {
    for (const seen of [8080, undefined]) {
      const out = await deploy(seen);
      expect(Object.keys(out.errors)).toEqual(["request"]);
      expect(out.settingsApplied).toBe(false);
    }
    expect(api.applyServiceChanges).not.toHaveBeenCalled();
  });

  it("applies once the review has shown it", async () => {
    expect((await deploy(7070)).errors).toEqual({});
    expect(api.applyServiceChanges).toHaveBeenCalledOnce();
  });
});

describe("live variables in the review", () => {
  const live = liveEnv([{ name: "FLAG", value: "theirs" }, { name: "TOKEN", value: "••••••••" }, { name: "SAME", value: "s" }], "p", new Map(), []);
  const set = (name: string, before: string | null | undefined, value = "mine") => ({ name, value, before, sensitive: false });

  it("names variables changed, added or removed since they were staged", () => {
    const staged = { set: [set("FLAG", "old"), set("SAME", "s"), set("TOKEN", "old"), set("GONE", "x"), set("NEW", null)], unset: [] };
    expect(envConflicts(staged, live)).toEqual(["FLAG", "GONE"]);
    expect(envConflicts({ set: [set("SAME", null)], unset: [{ name: "FLAG", before: "old", sensitive: false }] }, live)).toEqual(["SAME", "FLAG"]);
    expect(envConflicts({ set: [set("FLAG", "old", "theirs")], unset: [{ name: "GONE", before: "x", sensitive: false }] }, live)).toEqual([]);
  });

  it("shows the value deployed now, not the one it was staged against", () => {
    expect(currentOf(live, set("FLAG", "old"))).toBe("theirs");
    expect(currentOf(live, set("TOKEN", "old"))).toBeUndefined();
    expect(currentOf(live, set("GONE", "x"))).toBeNull();
  });

  it("sends null for a variable that wasn't there", () => {
    expect(envSeenOf({ set: [set("NEW", null)], unset: [{ name: "FLAG", before: "old", sensitive: false }] }, live)).toEqual({
      NEW: null,
      FLAG: { name: "FLAG", value: "theirs" },
    });
  });
});
