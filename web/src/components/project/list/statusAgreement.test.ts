import { describe, expect, it } from "vitest";
import { cases } from "@/test/cases";
import { buildPaletteIndex } from "@/components/command/paletteIndex";
import { railResources } from "@/components/service/workspace/railResources";
import { deriveServiceStatus } from "@/features/services";
import type { ProjectSummaryItem } from "@/features/projects";
import { tallyServices } from "@/lib/status";
import type { KusoEnvironment, KusoProject, KusoService } from "@/types/projects";
import { buildAppRollup, verdict } from "@/components/health/appRollup";
import { projectHealthLine } from "@/features/projects/facts";
import { uptimeCheckOf } from "@/features/uptime";
import { attentionItems, wallTitle } from "./fleetModel";
import { buildCardModel, projectStatusSummary } from "./projectCardModel";

const project = { metadata: { name: "shop" }, spec: {} } as unknown as KusoProject;
const service = { metadata: { name: "shop-web", labels: { "kuso.sislelabs.com/service": "web" } }, spec: { project: "shop", runtime: "image" } } as unknown as KusoService;
const env = (status: Record<string, unknown>, spec: Record<string, unknown> = {}) =>
  ({
    metadata: { name: "shop-web-production", labels: { "kuso.sislelabs.com/env": "production" } },
    spec: { service: "shop-web", kind: "production", ...spec },
    status,
  }) as unknown as KusoEnvironment;

const CASES: { name: string; env: KusoEnvironment; label: string }[] = [
  { name: "maintenance", env: env({ state: "running" }, { maintenance: { enabled: true } }), label: "Maintenance" },
  { name: "failing rollout", env: env({ state: "rollout_failing" }), label: "Rollout failing" },
  { name: "stuck", env: env({ state: "stuck" }), label: "Stuck" },
  { name: "sleeping", env: env({ state: "sleeping" }), label: "Sleeping" },
  { name: "live", env: env({ state: "running" }), label: "Live" },
  { name: "never deployed", env: env({ state: "no_image" }), label: "Not deployed" },
];

describe("a service reads the same everywhere", () => {
  it("says the same everywhere", () => cases(CASES, ({ env: e, label }) => {
    const item = { project, services: [service], environments: [e] } as unknown as ProjectSummaryItem;
    expect(deriveServiceStatus({ env: e }).label).toBe(label);
    const palette = buildPaletteIndex([item]);
    expect(palette.services[0].statusLabel).toBe(label);
    expect(palette.projects[0].status).toBe(palette.services[0].status);
    expect(railResources("shop", "production", [service], [e], []).services[0].status.label).toBe(label);
    const card = buildCardModel(project, item);
    expect(projectStatusSummary(card.counts, 1)).toBe(label);
    expect(card.services[0].status).toBe(palette.services[0].status);
    const stopped = tallyServices([service], [e]).stopped;
    expect(stopped).toBe(0);
    expect(card.stoppedCount).toBe(0);
    expect(card.status).not.toBe("stopped");
  }));

  it("notes a failed build on production's branch only", () => {
    const e = env({ state: "running" });
    e.spec.branch = "main";
    const built = (branch: string) => ({ ...service, failedBuild: { id: "b1", branch, status: "failed" } });
    const note = (branch: string) =>
      buildCardModel(project, { project, services: [built(branch)], environments: [e] } as unknown as ProjectSummaryItem).services[0].failedBuild;
    expect(note("main")).toEqual({ text: "Latest build failed; the previous version is still serving", buildId: "b1" });
    expect(note("feature")).toBeUndefined();
  });

  it("isn't live anywhere while its uptime check is down", () => {
    const e = env({ state: "running" });
    const item = { project, services: [service], environments: [e], addons: [] } as unknown as ProjectSummaryItem;
    const uptime = { enabled: true, services: [{ service: "web", env: e.metadata.name, state: "down", statusCode: 502, url: "" }] };
    const check = uptimeCheckOf(uptime, "web", e);
    const status = deriveServiceStatus({ env: e, uptime: check });
    expect(status).toMatchObject({ label: "Not responding", tone: "error", detail: "Its uptime check fails (HTTP 502)" });
    expect(buildPaletteIndex([item], { enabled: true, projects: { shop: uptime.services } }).services[0].statusLabel).toBe("Not responding");
    expect(railResources("shop", "production", [service], [e], [], undefined, uptime).services[0].status.label).toBe("Not responding");
    const card = buildCardModel(project, item, uptime);
    expect(card).toMatchObject({ status: "failing", liveCount: 0 });
    expect(wallTitle({ attention: attentionItems([card]), running: 1, elsewhere: false, checks: "known" })).toBe("1 service isn't healthy");
    expect(tallyServices([service], [e], uptime)).toMatchObject({ running: 0, attention: 1 });
    expect(projectHealthLine([{ short: "web", status }], uptime.services).issues).toBe("1 failing");
    const health = buildAppRollup([item], [{ project: "shop", addons: null, uptime, errors: null }]);
    expect(health.services.problems).toMatchObject([{ service: "web", status: { label: "Not responding" } }]);
    expect(verdict(health)).toEqual({ tone: "danger", headline: "1 service needs attention" });
  });
});
