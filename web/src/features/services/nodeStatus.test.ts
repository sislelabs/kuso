import { describe, expect, it } from "vitest";
import type { KusoAddon, KusoEnvironment } from "@/types/projects";
import type { BuildSummary } from "./api";
import { deriveAddonStatus, deriveCronStatus, deriveServiceStatus, failedBuildNote, lastDeployAt, podServingSplit, rolloutInFlight, serviceBucketOf } from "./nodeStatus";

function env(status: NonNullable<KusoEnvironment["status"]> = {}, annotations?: Record<string, string>): KusoEnvironment {
  return {
    metadata: { name: "p-web-production", annotations },
    spec: { service: "p-web" } as KusoEnvironment["spec"],
    status,
  };
}

function build(status: string, finishedAt = "2026-11-01T10:00:00Z"): BuildSummary {
  return { id: "b1", serviceName: "web", status, finishedAt, imageTag: "abc" };
}

const kind = (input: Parameters<typeof deriveServiceStatus>[0]) => deriveServiceStatus(input).kind;

// env.status.rollout mid-rollout, as server-go/internal/projects/rollout.go sends it.
const inFlight = {
  failing: false,
  previousServing: true,
  newImage: "traefik/whoami:v9.9.9-nope",
  previousImage: "traefik/whoami:v1.11.0",
};

describe("deriveServiceStatus", () => {
  it("stopped wins over a live env and a running build", () => {
    expect(kind({ stopped: true, env: env({ state: "running", ready: true }), latestBuild: build("running") })).toBe(
      "stopped",
    );
  });

  it("an unread environment list is not proof of anything", () => {
    expect(kind({ envUnread: "pending" })).toBe("unknown");
    expect(kind({ envUnread: "error" })).toBe("unknown");
    expect(kind({})).toBe("not_deployed");
    expect(kind({ envUnread: "pending", stopped: true })).toBe("stopped");
  });

  it("an in-flight build wins over the server rollup", () => {
    for (const s of ["pending", "queued", "running"]) {
      expect(kind({ env: env({ state: "running" }), latestBuild: build(s) })).toBe("building");
    }
    expect(kind({ env: env({ state: "running" }), latestBuild: build("deploying") })).toBe("deploying");
  });

  it("maps every server state", () => {
    const cases: [string, string, string][] = [
      ["running", "live", "Live"],
      ["degraded", "degraded", "Degraded"],
      ["release_failed", "degraded", "Degraded"],
      ["crashlooping", "crashing", "Failing"],
      ["deploying", "deploying", "Deploying"],
      ["building", "building", "Building"],
      ["build_failed", "build_failed", "Failing"],
      ["sleeping", "sleeping", "Sleeping"],
      ["stopped", "stopped", "Stopped"],
      ["no_image", "not_deployed", "Not deployed"],
    ];
    for (const [state, k, label] of cases) {
      const s = deriveServiceStatus({ env: env({ state }), latestBuild: build("succeeded") });
      expect([state, s.kind, s.label]).toEqual([state, k, label]);
    }
  });

  it("server state beats a stale ready flag", () => {
    expect(kind({ env: env({ state: "crashlooping", ready: true }) })).toBe("crashing");
  });

  it("keeps the specific cause in the detail, not the label", () => {
    const s = deriveServiceStatus({ env: env({ state: "crashlooping", stateDetail: "OOMKilled" }) });
    expect([s.label, s.detail]).toEqual(["Failing", "Crashing: OOMKilled"]);
  });

  it("carries the server's stateDetail", () => {
    expect(deriveServiceStatus({ env: env({ state: "degraded", stateDetail: "1/2 ready" }) }).detail).toBe("1/2 ready");
  });

  it("falls back to heuristics when the server sends no state", () => {
    expect(kind({})).toBe("not_deployed");
    expect(kind({ env: env({ ready: true }) })).toBe("live");
    expect(kind({ env: env({ imageTag: "x" }), latestBuild: build("failed") })).toBe("build_failed");
    expect(kind({ env: env({}) })).toBe("not_deployed");
    expect(kind({ env: env({ imageTag: "x", replicas: { ready: 0, desired: 1 } }) })).toBe("crashing");
    expect(kind({ env: env({ imageTag: "x", replicas: { ready: 1, desired: 1 }, phase: "Sleeping" }) })).toBe("sleeping");
    expect(kind({ env: env({ imageTag: "x", replicas: { ready: 1, desired: 1 } }) })).toBe("unknown");
  });

  it("a succeeded build without an image tag is not 'not deployed'", () => {
    expect(kind({ env: env({ replicas: { ready: 0, desired: 1 } }), latestBuild: build("succeeded") })).toBe("crashing");
  });

  it("each kind has exactly one tone", () => {
    expect(deriveServiceStatus({ env: env({ state: "running" }) }).tone).toBe("success");
    expect(deriveServiceStatus({ env: env({ state: "crashlooping" }) }).tone).toBe("error");
    expect(deriveServiceStatus({ env: env({ state: "degraded" }) }).tone).toBe("warning");
    expect(deriveServiceStatus({ latestBuild: build("queued") }).tone).toBe("progress");
    expect(deriveServiceStatus({ stopped: true }).tone).toBe("muted");
  });
});

describe("deriveAddonStatus", () => {
  const addon = (conditions: { type: string; status: string; message?: string }[]): KusoAddon => ({
    metadata: { name: "p-db" },
    spec: { project: "p", kind: "postgres" },
    status: { conditions },
  });

  it("failure wins over a stale Deployed=True", () => {
    const s = deriveAddonStatus(
      addon([
        { type: "Deployed", status: "True" },
        { type: "ReleaseFailed", status: "True", message: "boom" },
      ]),
    );
    expect([s.kind, s.label, s.detail]).toEqual(["crashing", "Failing", "boom"]);
  });

  it("deployed is live, otherwise provisioning", () => {
    expect(deriveAddonStatus(addon([{ type: "Deployed", status: "True" }])).kind).toBe("live");
    expect(deriveAddonStatus(addon([{ type: "Deployed", status: "False" }])).kind).toBe("provisioning");
    expect(deriveAddonStatus(addon([{ type: "ReleaseFailed", status: "False" }, { type: "Deployed", status: "True" }])).kind).toBe(
      "live",
    );
  });
});

describe("deriveAddonStatus with the server rollup", () => {
  const withState = (status: Record<string, unknown>): KusoAddon => ({
    metadata: { name: "p-db" },
    spec: { project: "p", kind: "postgres" },
    status: { conditions: [{ type: "Deployed", status: "True" }], ...status },
  });

  it("a Deployed release whose pod can't schedule is stuck, not live", () => {
    const s = deriveAddonStatus(
      withState({
        state: "stuck",
        stateDetail: "The node is low on disk, so the pod can't be scheduled",
        pods: { ready: 0, total: 1 },
      }),
    );
    expect([s.kind, s.label, s.tone, s.detail]).toEqual([
      "stuck",
      "Stuck",
      "error",
      "The node is low on disk, so the pod can't be scheduled",
    ]);
  });

  it("server state beats the helm conditions", () => {
    expect(deriveAddonStatus(withState({ state: "degraded", stateDetail: "1/2 pods ready" })).kind).toBe("degraded");
    expect(deriveAddonStatus(withState({ state: "live" })).kind).toBe("live");
  });
});

describe("deriveServiceStatus maintenance", () => {
  const down = (state: string, enabled = true) => {
    const e = env({ state });
    return deriveServiceStatus({ env: { ...e, spec: { ...e.spec, maintenance: { enabled } } } });
  };
  it("replaces Live and nothing else", () => {
    expect(down("running")).toMatchObject({ kind: "maintenance", label: "Maintenance", tone: "info" });
    expect(down("running", false).kind).toBe("live");
    expect(down("sleeping").kind).toBe("sleeping");
    expect(down("crashlooping").kind).toBe("crashing");
    expect(down("stopped").kind).toBe("stopped");
  });
});

describe("deriveServiceStatus stuck", () => {
  it("maps the server's stuck state with its reason", () => {
    const env = {
      metadata: { name: "p-api-production" },
      spec: { service: "p-api" },
      status: { state: "stuck", stateDetail: "The image tag doesn't exist in the registry" },
    } as unknown as KusoEnvironment;
    const s = deriveServiceStatus({ env });
    expect([s.kind, s.label, s.tone, s.detail]).toEqual(["stuck", "Stuck", "error", "The image tag doesn't exist in the registry"]);
  });
});

describe("deriveServiceStatus rollout", () => {
  it("reads a failing rollout with the previous version serving as degraded, not down", () => {
    const s = deriveServiceStatus({
      env: env({ state: "rollout_failing", stateDetail: "the new version fails its health check (GET /health → 404); the previous version is still serving" }),
    });
    expect([s.kind, s.label, s.tone]).toEqual(["rollout_failing", "Rollout failing", "warning"]);
    expect(s.detail).toContain("→ 404");
  });

  it("shows a deletion, and a stuck one as a warning", () => {
    const going = deriveServiceStatus({ env: env({ state: "deleting", stateDetail: "being deleted" }) });
    expect([going.kind, going.label, going.tone]).toEqual(["deleting", "Deleting", "progress"]);
    const held = deriveServiceStatus({
      env: env({ state: "deleting", stateDetail: "deletion blocked by finalizer example.com/hold for 7m0s" }),
    });
    expect([held.kind, held.label, held.tone]).toEqual(["deleting", "Deletion stuck", "warning"]);
    expect(serviceBucketOf(held)).toBe("attention");
    expect(serviceBucketOf(going)).toBe("in_flight");
  });

  it("names an image pull failure instead of a bare Stuck", () => {
    const s = deriveServiceStatus({
      env: env({ state: "stuck", stateDetail: "The image can't be pulled", stuck: { reason: "image_pull", summary: "The image can't be pulled" } }),
    });
    expect([s.kind, s.label, s.tone]).toEqual(["stuck", "Image pull failed", "error"]);
  });

  it("doesn't call a never-served promotion a deploy", () => {
    expect(lastDeployAt(env({ state: "stuck" }, { "kuso.sislelabs.com/promoted-at": "2026-11-09T10:00:00Z" }))).toBeUndefined();
  });

  it("says what is rolling out over what until the new pods are ready", () => {
    const s = deriveServiceStatus({ env: env({ state: "deploying", rollout: inFlight }) });
    expect([s.kind, s.label, s.tone, s.detail]).toEqual([
      "deploying",
      "Rolling out",
      "progress",
      "v9.9.9-nope · v1.11.0 still serving",
    ]);
  });

  // r5 ux L8: a config rollout keeps the image; "9e7f · 9e7f still serving".
  it("says a config rollout is one, not the same tag twice", () => {
    const s = deriveServiceStatus({
      env: env({ state: "deploying", rollout: { ...inFlight, newImage: "r:9e7f", previousImage: "r:9e7f" } }),
    });
    expect(s.detail).toBe("New config · previous pods still serving");
  });

  it("names a stuck pull by the registry's answer while the old version serves", () => {
    const failing = { ...inFlight, failing: true, kind: "image_pull" };
    const notFound = deriveServiceStatus({ env: env({ state: "rollout_failing", rollout: { ...failing, pullCause: "not_found" } }) });
    expect([notFound.kind, notFound.label, notFound.tone, notFound.detail]).toEqual([
      "rollout_failing",
      "Rollout stuck",
      "warning",
      "Tag v9.9.9-nope not found (v1.11.0 still serving)",
    ]);
    const denied = deriveServiceStatus({ env: env({ state: "rollout_failing", rollout: { ...failing, pullCause: "unauthorized" } }) });
    expect(denied.detail).toBe("Registry denied access (v1.11.0 still serving)");
  });

  it("names a stuck pull's cause when nothing else serves", () => {
    const e = env({ state: "stuck", stuck: { reason: "image_pull", summary: "The image can't be pulled", pullCause: "not_found" } });
    e.spec = { ...e.spec, image: { repository: "traefik/whoami", tag: "v9" } } as KusoEnvironment["spec"];
    expect(deriveServiceStatus({ env: e }).detail).toBe("Tag v9 not found");
  });

  it("doesn't count the in-flight promotion as the last deploy", () => {
    const e = env(
      { state: "deploying", rollout: inFlight, rolloutCompletedAt: "2026-11-09T08:00:00Z" },
      { "kuso.sislelabs.com/promoted-at": "2026-11-09T10:00:00Z" },
    );
    e.metadata.uid = "rolling-out-test";
    expect(lastDeployAt(e)).toBe("2026-11-09T08:00:00Z");
  });
});

describe("podServingSplit", () => {
  it("separates the previous version's serving pods from the new ones", () => {
    const pods = [
      { current: false, ready: true, phase: "Running" },
      { current: true, ready: false, phase: "Pending" },
    ];
    expect(podServingSplit(pods, 1)).toBe("1 serving (previous) · 0/1 new");
  });

  it("counts every pod as previous before the change is applied", () => {
    expect(podServingSplit([{ current: true, ready: true, phase: "Running" }], 1)).toBe("1 serving (previous) · 0/1 new");
  });

  it("knows which env is mid-rollout", () => {
    expect(rolloutInFlight(env({ state: "deploying", rollout: inFlight }))).toBeTruthy();
    expect(rolloutInFlight(env({ state: "running", rollout: inFlight }))).toBeUndefined();
    expect(rolloutInFlight(env({ state: "deploying" }))).toBeUndefined();
  });
});

describe("deriveCronStatus", () => {
  it("suspended crons are paused", () => {
    expect(deriveCronStatus({ spec: { suspend: true } }).kind).toBe("paused");
    expect(deriveCronStatus({ spec: {} })).toMatchObject({ kind: "live", tone: "muted" });
  });

  it("is never green while the last run failed", () => {
    const ran = (phase: string) => ({ spec: {}, status: { lastRun: { name: "r", phase } } });
    expect(deriveCronStatus(ran("Failed"))).toMatchObject({ kind: "crashing", tone: "error" });
    expect(deriveCronStatus(ran("Running")).label).toBe("Running");
    expect(deriveCronStatus(ran("Succeeded")).tone).toBe("success");
  });
});

describe("lastDeployAt", () => {
  it("takes the newest of promotion, lastDeployedAt and a succeeded build", () => {
    const e = env({ lastDeployedAt: "2026-11-01T08:00:00Z" }, { "kuso.sislelabs.com/promoted-at": "2026-11-01T09:00:00Z" });
    expect(lastDeployAt(e)).toBe("2026-11-01T09:00:00Z");
    expect(lastDeployAt(e, build("succeeded", "2026-11-02T00:00:00Z"))).toBe("2026-11-02T00:00:00Z");
  });

  it("ignores a newer failed build", () => {
    const e = env({ lastDeployedAt: "2026-11-01T08:00:00Z" });
    expect(lastDeployAt(e, build("failed", "2026-11-05T00:00:00Z"))).toBe("2026-11-01T08:00:00Z");
  });

  it("is undefined with nothing to go on, and skips unparseable stamps", () => {
    expect(lastDeployAt(undefined)).toBeUndefined();
    expect(lastDeployAt(env({ lastDeployedAt: "garbage" }))).toBeUndefined();
  });
});

it("names the port when nothing listens on it", () => {
  const status = {
    state: "stuck",
    stateDetail: "The app is running but nothing is listening on port 8080",
    stuck: { reason: "not_listening", summary: "s" },
    notListening: { port: 8080, summary: "s" },
  };
  const e = { metadata: { name: "e" }, spec: {}, status } as unknown as Parameters<typeof deriveServiceStatus>[0]["env"];
  expect(deriveServiceStatus({ env: e })).toMatchObject({ kind: "stuck", label: "Nothing on port 8080", tone: "error" });
});

describe("the uptime check in a service's status", () => {
  const rolledAt = "2026-11-01T10:00:00Z";
  const check = (over: object) => ({ service: "web", env: "p-web-production", state: "down", url: "", lastCheckedAt: "2026-11-01T11:00:00Z", ...over });
  const at = (state: string, over: object) =>
    kind({ env: env({ state, rolloutCompletedAt: rolledAt }), uptime: check(over) });

  it("turns a status that says the app is up into Not responding, and nothing else", () => {
    expect(at("running", {})).toBe("not_responding");
    expect(at("running", { state: "failing", reason: "confirming" })).toBe("degraded");
    expect(at("running", { stale: true })).toBe("unknown");
    expect(at("running", { state: "failing", reason: "rolling-out" })).toBe("live");
    expect(at("running", { lastCheckedAt: "2026-11-01T09:59:00Z" })).toBe("live");
    expect(at("running", { state: "paused" })).toBe("live");
    expect(at("sleeping", {})).toBe("sleeping");
    expect(at("deploying", {})).toBe("not_responding");
    expect(at("deploying", { reason: "rolling-out" })).toBe("deploying");
    expect(at("degraded", {})).toBe("not_responding");
    expect(at("degraded", { state: "failing", reason: "confirming" })).toBe("degraded");
    expect(kind({ stopped: true, env: env({ state: "running" }), uptime: check({}) })).toBe("stopped");
  });
});

describe("failedBuildNote", () => {
  const live = env({ state: "running" });
  live.spec.branch = "main";
  const failed = { ...build("failed"), branch: "main" };
  const note = (e: KusoEnvironment, b?: BuildSummary) => failedBuildNote(deriveServiceStatus({ env: e, latestBuild: b }), e, b);

  it("names a failed production build next to the version still serving", () => {
    expect(note(live, failed)).toEqual({ text: "Latest build failed; the previous version is still serving", buildId: "b1" });
  });
  it("ignores other branches, passing builds and services that never ran", () => {
    expect(note(live, { ...failed, branch: "kuso/bump-next" })).toBeUndefined();
    expect(note(live, build("succeeded"))).toBeUndefined();
    expect(note(env({ state: "build_failed" }), failed)).toBeUndefined();
  });
});
