import { describe, expect, it } from "vitest";
import type { ProjectSummaryItem } from "@/features/projects";
import type { KusoAddon, KusoEnvironment, KusoService } from "@/types/projects";
import { buildAppRollup, verdict, type ProjectProbe } from "./appRollup";

function svc(project: string, short: string, extra: Partial<KusoService["spec"]> = {}): KusoService {
  return {
    metadata: { name: `${project}-${short}`, labels: { "kuso.sislelabs.com/service": short } },
    spec: { project, ...extra },
  } as KusoService;
}

function env(project: string, short: string, state: string, group = "production", detail?: string): KusoEnvironment {
  return {
    metadata: { name: `${project}-${short}-${group}`, labels: { "kuso.sislelabs.com/env": group } },
    spec: { project, service: `${project}-${short}`, kind: group.startsWith("preview") ? "preview" : "production" },
    status: { state, stateDetail: detail },
  } as KusoEnvironment;
}

function item(project: string, services: KusoService[], environments: KusoEnvironment[]): ProjectSummaryItem {
  return {
    project: { metadata: { name: project }, spec: {} },
    services,
    environments,
    metrics: { project, cpuMillicores: 0, memBytes: 0, pods: 0, envs: 0 },
  } as ProjectSummaryItem;
}

function addon(project: string, name: string, conditions: Array<{ type: string; status: string; message?: string }>, external = false): KusoAddon {
  return {
    metadata: { name: `${project}-${name}` },
    spec: { project, kind: "postgres", ...(external ? { external: { secretName: "x" } } : {}) },
    status: { conditions },
  } as KusoAddon;
}

const deployed = [{ type: "Deployed", status: "True" }];

describe("buildAppRollup", () => {
  it("counts production like the project cards and links each problem to the tab that fixes it", () => {
    const items = [
      item(
        "shop",
        [svc("shop", "api"), svc("shop", "web"), svc("shop", "worker", { stopped: true }), svc("shop", "jobs"), svc("shop", "cart")],
        [
          env("shop", "cart", "stuck", "production", "The node is low on disk, so the pod can't be scheduled"),
          env("shop", "api", "crashlooping", "production", "back-off restarting"),
          env("shop", "web", "build_failed"),
          env("shop", "worker", "running"),
          env("shop", "jobs", "running"),
          env("shop", "jobs", "release_failed", "staging"),
          env("shop", "api", "crashlooping", "preview-pr-4"),
          env("shop", "web", "sleeping", "staging"),
        ],
      ),
    ];
    const r = buildAppRollup(items, []);
    // Staging and preview envs are not counted: cards sum production only.
    expect(r.services).toMatchObject({ total: 5, running: 1, sleeping: 0, stopped: 1, attention: 3 });
    expect(r.services.problems.map((p) => [p.service, p.group, p.status.label, p.href])).toEqual([
      ["api", "production", "Failing", "/projects/shop?service=api&tab=logs"],
      ["cart", "production", "Stuck", "/projects/shop?service=cart&tab=logs"],
      ["web", "production", "Failing", "/projects/shop?service=web&tab=deployments"],
      ["jobs", "staging", "Degraded", "/projects/shop?env=staging&service=jobs&tab=deployments"],
    ]);
    expect(r.services.problems[0]).toMatchObject({ cause: "Crashing on start", detail: "back-off restarting" });
  });

  it("lists a failing rollout with the same label the canvas card shows", () => {
    const r = buildAppRollup(
      [item("shop", [svc("shop", "api")], [env("shop", "api", "rollout_failing", "production", "the new version fails its health check (GET /health → 404)")])],
      [],
    );
    expect(r.services.attention).toBe(1);
    expect(r.services.problems.map((p) => [p.status.label, p.status.tone, p.href])).toEqual([
      ["Rollout failing", "warning", "/projects/shop?service=api&tab=deployments"],
    ]);
  });

  it("folds probes: uptime, errors (404 = unsupported), addons by release condition", () => {
    const probes: ProjectProbe[] = [
      {
        project: "shop",
        addons: [
          addon("shop", "db", deployed),
          addon("shop", "cache", [{ type: "ReleaseFailed", status: "True", message: "upgrade failed" }]),
          addon("shop", "queue", []),
          addon("shop", "ext", [], true),
        ],
        uptime: {
          enabled: true,
          services: [
            { service: "api", env: "shop-api-production", state: "down", url: "", statusCode: 502 },
            { service: "web", env: "shop-web-production", state: "up", url: "" },
            { service: "cron", env: "shop-cron-production", state: "paused", url: "" },
          ],
        },
        errors: {
          since: "24h",
          services: {
            api: { occurrences: 12, groups: 2, lastSeen: "2026-11-08T10:00:00Z" },
            web: { occurrences: 40, groups: 1, lastSeen: "2026-11-08T10:00:00Z" },
          },
        },
      },
      { project: "old", addons: [], uptime: null, errors: "unsupported" },
    ];
    const r = buildAppRollup([], probes);
    expect(r.uptime).toMatchObject({ enabled: true, checks: 3, up: 1, paused: 1, unavailable: ["old"] });
    expect(r.uptime.problems[0]).toMatchObject({ service: "api", detail: "Its uptime check fails (HTTP 502)", href: "/projects/shop?service=api&tab=logs" });
    expect(r.errors).toMatchObject({ supported: true, occurrences: 52, groups: 3, unavailable: [] });
    expect(r.errors.hotspots.map((h) => h.service)).toEqual(["web", "api"]);
    expect(r.addons).toMatchObject({ total: 4, live: 1, external: 1 });
    expect(r.addons.problems.map((p) => [p.addon, p.status.label, p.href])).toEqual([
      ["cache", "Failing", "/projects/shop?addon=shop-cache&tab=overview"],
      ["queue", "Provisioning", "/projects/shop?addon=shop-queue&tab=overview"],
    ]);
  });

  it("doesn't link errors of a service that no longer exists", () => {
    const r = buildAppRollup(
      [item("shop", [svc("shop", "api")], [env("shop", "api", "running")])],
      [
        {
          project: "shop",
          addons: [],
          uptime: null,
          errors: {
            since: "24h",
            services: {
              api: { occurrences: 1, groups: 1, lastSeen: "" },
              gone: { occurrences: 3, groups: 1, lastSeen: "" },
            },
          },
        },
      ],
    );
    expect(r.errors.occurrences).toBe(4);
    expect(r.errors.hotspots.map((h) => [h.service, h.href])).toEqual([
      ["gone", undefined],
      ["api", "/projects/shop?service=api&tab=errors"],
    ]);
  });

  it("marks errors unsupported only when every server 404s", () => {
    const r = buildAppRollup([], [{ project: "a", addons: [], uptime: null, errors: "unsupported" }]);
    expect(r.errors.supported).toBe(false);
  });
});

describe("verdict", () => {
  it("is one success line when nothing needs attention, even with reconcile clean", () => {
    const r = buildAppRollup(
      [item("shop", [svc("shop", "api"), svc("shop", "web")], [env("shop", "api", "running"), env("shop", "web", "running")])],
      [],
    );
    expect(verdict(r, { issues: 0, critical: 0 })).toEqual({ tone: "success", headline: "All 2 running services healthy" });
  });

  it("counts degraded addons, and doesn't call stale or missing checks healthy", () => {
    const items = [item("shop", [svc("shop", "api")], [env("shop", "api", "running")])];
    const probe = (over: Partial<ProjectProbe>): ProjectProbe[] => [{ project: "shop", addons: [], uptime: { enabled: true, services: [] }, errors: null, ...over }];
    const db = addon("shop", "db", deployed);
    db.status = { ...db.status, state: "degraded" };
    expect(verdict(buildAppRollup(items, probe({ addons: [db] })))).toEqual({ tone: "warning", headline: "1 addon degraded" });
    const stale = { service: "api", env: "shop-api-production", state: "up" as const, url: "", stale: true };
    expect(verdict(buildAppRollup(items, probe({ uptime: { enabled: true, services: [stale] } }))).tone).toBe("warning");
    expect(verdict(buildAppRollup(items, probe({ uptime: { enabled: false, services: [] } }))).headline).toBe(
      "No problems found in 1 running service, but uptime checks are off",
    );
  });

  it("lists every kind of problem and escalates to danger on hard failures", () => {
    const r = buildAppRollup(
      [item("shop", [svc("shop", "api")], [env("shop", "api", "degraded")])],
      [
        {
          project: "shop",
          addons: [],
          uptime: { enabled: true, services: [{ service: "api", env: "e", state: "failing", url: "" }] },
          errors: null,
        },
      ],
    );
    expect(r.services.problems).toMatchObject([{ status: { label: "Not responding" }, cause: undefined, detail: "Its uptime check fails" }]);
    expect(verdict(r, { issues: 2, critical: 0 })).toEqual({
      tone: "danger",
      headline: "1 service needs attention · 2 reconcile issues",
    });
    expect(verdict(buildAppRollup([], [{ project: "shop", addons: [], uptime: null, errors: null }]))).toEqual({
      tone: "warning",
      headline: "No problems found, but not everything could be checked",
    });
    const hard = buildAppRollup([item("shop", [svc("shop", "api")], [env("shop", "api", "crashlooping")])], []);
    expect(verdict(hard).tone).toBe("danger");
    expect(verdict(buildAppRollup([], []), { issues: 1, critical: 1 })).toEqual({
      tone: "danger",
      headline: "1 reconcile issue",
    });
  });
});
