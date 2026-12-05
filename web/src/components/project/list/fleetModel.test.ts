import { describe, expect, it } from "vitest";
import { attentionItems, lastDeployedProject, latestFleetDeploy, wallTitle } from "./fleetModel";
import type { ProjectCardModel } from "./projectCardModel";

function model(name: string, services: ProjectCardModel["services"], memBytes = 0): ProjectCardModel {
  return { name, services, metrics: { project: name, cpuMillicores: 1, memBytes, pods: 1, envs: 1 } } as ProjectCardModel;
}

describe("attentionItems", () => {
  it("lists only failing, degraded and in-flight services, worst first", () => {
    const items = attentionItems([
      model("b", [
        { name: "web", status: "deploying" },
        { name: "api", status: "live" },
      ]),
      model("a", [
        { name: "worker", status: "degraded" },
        { name: "cron", status: "sleeping" },
        { name: "db", status: "failing" },
      ]),
    ]);
    expect(items.map((i) => `${i.project}/${i.service}`)).toEqual(["a/db", "a/worker", "b/web"]);
  });
});



describe("wallTitle", () => {
  it("names how many services need attention before anything else", () => {
    const attention = attentionItems([
      model("a", [
        { name: "db", status: "failing" },
        { name: "web", status: "deploying" },
      ]),
    ]);
    expect(wallTitle({ attention, running: 3 })).toBe("1 service isn't healthy");
  });
  it("mentions deploys in progress on an otherwise healthy fleet", () => {
    const attention = attentionItems([model("a", [{ name: "web", status: "deploying" }])]);
    expect(wallTitle({ attention, running: 2 })).toBe("Everything is up, 1 deploy in progress");
  });
  it("doesn't call everything up while a Now item waits", () => {
    expect(wallTitle({ attention: [], running: 2, urgent: 1 })).toBe("Services are up, 1 urgent item below");
  });
  it("says so when nothing runs", () => {
    expect(wallTitle({ attention: [], running: 0 })).toBe("Nothing is running");
  });
});

describe("lastDeployedProject", () => {
  it("picks the single most recent production deploy", () => {
    expect(
      lastDeployedProject([
        { name: "a", lastDeployAt: "2026-11-09T10:00:00Z" },
        { name: "b", lastDeployAt: "2026-11-09T12:00:00Z" },
        { name: "c" },
      ]),
    ).toEqual({ name: "b", at: "2026-11-09T12:00:00Z" });
  });
});

describe("latestFleetDeploy", () => {
  const fallback = { name: "shop", at: "2026-11-09T06:00:00Z" };
  it("names the newest counted deploy once the pulse is loaded", () => {
    const deploys = [{ project: "api", service: "web", at: "2026-11-09T11:00:00Z" }];
    expect(latestFleetDeploy({ deploys }, fallback)).toEqual({ name: "api", at: "2026-11-09T11:00:00Z" });
  });
  it("names nothing when the pulse counted no deploys, so a restart isn't shown as the latest deploy", () => {
    expect(latestFleetDeploy({ deploys: [] }, fallback)).toBeUndefined();
  });
  it("uses the rollout fallback only while the pulse hasn't loaded", () => {
    expect(latestFleetDeploy(undefined, fallback)).toEqual(fallback);
  });
});
