import { describe, expect, it } from "vitest";
import type { VulnImageReport } from "@/features/vulns";
import { prodVerdict, summarizeFleetUptime, summarizeVulns } from "./fleetPanels";

const counts = (critical: number, high: number) => ({ critical, high, medium: 0, low: 0, unknown: 0, fixableCritical: critical, fixableHigh: 0 });
const img = (o: Partial<VulnImageReport> & { digest: string; c: [number, number]; status?: string }): VulnImageReport =>
  ({
    ownerKind: "service",
    imageRef: "x",
    ...o,
    scan: { status: o.status ?? "succeeded", counts: counts(...o.c) },
  }) as unknown as VulnImageReport;

describe("summarizeVulns", () => {
  it("splits production from staging and addons, counting a digest once", () => {
    const s = summarizeVulns([
      img({ project: "a", service: "web", env: "production", digest: "d1", c: [1, 5] }),
      // Same image in staging: already counted under production.
      img({ project: "a", service: "web", env: "staging", digest: "d1", c: [1, 5] }),
      img({ project: "b", service: "api", env: "production", digest: "d2", c: [2, 0] }),
      img({ project: "b", service: "api", env: "staging", digest: "d4", c: [8, 1] }),
      img({ ownerKind: "addon", project: "b", addon: "db", digest: "d5", c: [3, 2] }),
      img({ project: "c", service: "x", env: "production", digest: "d3", c: [9, 9], status: "failed" }),
    ]);
    expect(s.production).toEqual({ critical: 3, high: 5, images: 2, unscanned: 1 });
    expect(s.other).toEqual({ critical: 11, high: 3 });
    expect(s.worst?.label).toBe("b / api");
    expect(s.worst?.href).toBe("/projects/b?service=api&tab=vulnerabilities");
  });

  // Zero findings from zero scans is not a clean bill: scanning off, or
  // nothing scanned yet, must not read as "0 CVEs" anywhere.
  it("never calls unscanned production images clean", () => {
    const none = summarizeVulns([
      { ownerKind: "service", project: "a", service: "web", env: "production", imageRef: "x", digest: "d1", scan: null },
      img({ project: "a", service: "api", env: "production", digest: "d2", c: [0, 0], status: "running" }),
    ]);
    expect(none.production).toEqual({ critical: 0, high: 0, images: 0, unscanned: 2 });
    expect(prodVerdict(none.production)).toBe("unscanned");
    expect(none.byProject.get("a")).toMatchObject({ images: 0, unscanned: 2 });
    expect(prodVerdict(summarizeVulns([]).production)).toBe("unscanned");

    const partial = summarizeVulns([
      img({ project: "a", service: "web", env: "production", digest: "d1", c: [0, 0] }),
      { ownerKind: "service", project: "a", service: "api", env: "production", imageRef: "x", digest: "d2", scan: null },
    ]);
    expect(prodVerdict(partial.production)).toBe("partial");
    expect(prodVerdict(summarizeVulns([img({ project: "a", service: "web", env: "production", digest: "d1", c: [0, 0] })]).production)).toBe("clean");
    expect(prodVerdict(summarizeVulns([img({ project: "a", service: "web", env: "production", digest: "d1", c: [0, 2] })]).production)).toBe("findings");
  });
});

describe("summarizeFleetUptime", () => {
  it("adds up every project and names the failing checks", () => {
    const check = (service: string, state: string) => ({ service, env: "e", state, url: "" });
    expect(
      summarizeFleetUptime({ enabled: true, projects: { a: [check("web", "up")], b: [check("api", "down"), check("job", "paused")], c: [] } }, undefined),
    ).toEqual({ enabled: true, up: 1, checked: 2, bad: [{ project: "b", service: "api" }] });
  });
});
