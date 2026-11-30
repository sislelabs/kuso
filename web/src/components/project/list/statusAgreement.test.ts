import { describe, expect, it } from "vitest";
import { buildPaletteIndex } from "@/components/command/paletteIndex";
import { railResources } from "@/components/service/workspace/railResources";
import { deriveServiceStatus } from "@/features/services";
import type { ProjectSummaryItem } from "@/features/projects";
import { tallyServices } from "@/lib/status";
import type { KusoEnvironment, KusoProject, KusoService } from "@/types/projects";
import { buildCardModel, projectStatusSummary } from "./projectCardModel";

const project = { metadata: { name: "shop" }, spec: {} } as unknown as KusoProject;
const service = { metadata: { name: "shop-web" }, spec: { runtime: "image" } } as unknown as KusoService;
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
  it.each(CASES)("$name", ({ env: e, label }) => {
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
  });
});
