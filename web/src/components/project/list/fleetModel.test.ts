import { describe, expect, it } from "vitest";
import { attentionItems, domainsRead, fleetChecks, lastDeployedProject, latestFleetDeploy, unprovenHealth, unreadNote, wallTitle } from "./fleetModel";
import { buildCardModel, type ProjectCardModel } from "./projectCardModel";
import type { ProjectDomains } from "@/features/projects/liveDomain";
import type { ProjectSummaryItem } from "@/features/projects";

function model(name: string, services: ProjectCardModel["services"], memBytes = 0): ProjectCardModel {
  return { name, services, badAddons: [], badDomains: [], unknownDomains: [], metrics: { project: name, cpuMillicores: 1, memBytes, pods: 1, envs: 1 } } as Partial<ProjectCardModel> as ProjectCardModel;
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
    expect(items.map((i) => `${i.project}/${i.name}`)).toEqual(["a/db", "a/worker", "b/web"]);
  });
  it("lists a dead addon with the services, linked to the addon", () => {
    const m = model("shop", [{ name: "web", status: "live" }]);
    const items = attentionItems([{ ...m, badAddons: [{ id: "shop-db", name: "db", label: "Failing", tone: "danger" }] }]);
    expect(items).toMatchObject([{ kind: "addon", name: "db", label: "Failing", href: "/projects/shop?addon=shop-db&tab=overview" }]);
    expect(wallTitle({ attention: items, running: 1, elsewhere: false, checks: "known" })).toBe("1 addon isn't healthy");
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
    expect(wallTitle({ attention, running: 3, elsewhere: false, checks: "known" })).toBe("1 service isn't healthy");
  });
  it("mentions deploys in progress on an otherwise healthy fleet", () => {
    const attention = attentionItems([model("a", [{ name: "web", status: "deploying" }])]);
    expect(wallTitle({ attention, running: 2, elsewhere: false, checks: "known" })).toBe("Everything is up, 1 deploy in progress");
  });
  it("names a failed build without calling the service unhealthy", () => {
    const attention = attentionItems([model("a", [{ name: "web", status: "live", failedBuild: { text: "Latest build failed; the previous version is still serving", buildId: "b1" } }])]);
    expect(attention).toMatchObject([{ kind: "build", tone: "warning", href: "/projects/a?service=web&tab=deployments&build=b1" }]);
    expect(wallTitle({ attention, running: 2, elsewhere: false, checks: "known" })).toBe("Everything is up, 1 build failed");
    expect(wallTitle({ attention, running: 2, elsewhere: false, checks: "unknown" })).toBe("1 build failed");
  });
  it("says so when nothing runs", () => {
    expect(wallTitle({ attention: [], running: 0, elsewhere: false, checks: "known" })).toBe("Nothing is running");
    expect(wallTitle({ attention: [], running: 0, elsewhere: true, checks: "known" })).toBe("Nothing runs in production");
  });
  it("doesn't call everything up when a check couldn't be read", () => {
    const read = (over: object, unproven: string[] = []) => fleetChecks({ data: { enabled: true, projects: {} }, isError: false, ...over }, false, unproven);
    const title = (checks: ReturnType<typeof fleetChecks>) => wallTitle({ attention: [], running: 2, elsewhere: false, checks });
    expect(title(read({}))).toBe("Everything is up");
    expect(title(read({ isError: true }))).toBe("No problems found");
    expect(title(read({}, ["Uptime checks are off."]))).toBe("No problems found");
    expect(title(read({ data: undefined }))).toBe("Projects");
    expect(title(fleetChecks({ data: { enabled: true, projects: {} }, isError: false }, true, []))).toBe("No problems found");
  });
});

describe("unprovenHealth", () => {
  const live = model("shop", [{ name: "web", status: "live" }]);
  const checked = (over: object) => ({ enabled: true, projects: { shop: [{ service: "web", env: "shop-web-production", url: "", state: "up" as const, ...over }] } });

  it("is empty when every service has a status and a fresh check", () => {
    expect(unprovenHealth([live], checked({}))).toEqual([]);
  });
  it("says which state isn't known and why", () => {
    expect(unprovenHealth([model("shop", [{ name: "web", status: "unknown", detail: "No status has been reported for it yet" }])], checked({}))).toEqual([
      "The state of shop / web isn't known: no status has been reported for it yet.",
    ]);
  });
  it("names stale checks, and checks that are off", () => {
    expect(unprovenHealth([live], checked({ stale: true }))).toEqual(["The uptime check of shop / web hasn't run lately, so it may no longer answer."]);
    expect(unprovenHealth([live], { enabled: false, projects: {} })).toEqual(["Uptime checks are off, so an app that runs but doesn't answer wouldn't show here."]);
    expect(unprovenHealth([model("shop", [{ name: "web", status: "stopped" }])], { enabled: false, projects: {} })).toEqual([]);
  });
  it("names projects that run only outside production", () => {
    const preview = { ...model("shop", [{ name: "web", status: "not_deployed" }]), runsOutsideProduction: true };
    expect(unprovenHealth([preview], checked({}))).toEqual(["shop runs only in staging or previews, which aren't checked here."]);
    expect(unprovenHealth([{ ...live, runsOutsideProduction: true }], checked({}))).toEqual([]);
  });
});

describe("custom domains in the fleet verdict", () => {
  const project = { metadata: { name: "shop" }, spec: {} };
  const item = {
    project,
    services: [{ metadata: { name: "shop-web", labels: { "kuso.sislelabs.com/service": "web" } }, spec: {} }],
    environments: [
      {
        metadata: { name: "shop-web-production" },
        spec: { project: "shop", service: "shop-web", kind: "production", host: "web.example.com", additionalHosts: ["www.shop.test"] },
        status: { state: "running", ready: true },
      },
    ],
    addons: [],
  } as unknown as ProjectSummaryItem;
  const answer = (dns: object, tls: object): ProjectDomains =>
    [{ service: "web", env: "shop-web-production", domains: [{ host: "www.shop.test", dns, tls }] }] as ProjectDomains;
  const uptime = { data: { enabled: true, projects: {} }, isError: false };
  const home = (domains: ProjectDomains | undefined, isError = false) => {
    const card = buildCardModel(item.project, item, undefined, domains);
    const attention = attentionItems([card]);
    const read = domainsRead([card], isError);
    const unproven = unprovenHealth([card], uptime.data);
    return { card, attention, unproven, note: unreadNote(uptime, false, read), title: wallTitle({ attention, running: 1, elsewhere: false, checks: fleetChecks(uptime, false, unproven, read) }) };
  };

  it.each([
    ["DNS points elsewhere", answer({ status: "mismatch" }, { status: "ready" })],
    ["Certificate expired", answer({ status: "ok" }, { status: "failed", cause: "expired" })],
  ])("says a domain isn't working: %s", (label, domains) => {
    const { card, attention, title } = home(domains);
    expect(card).toMatchObject({ status: "failing", tone: "warning", liveCount: 1 });
    expect(attention).toMatchObject([{ kind: "domain", name: "www.shop.test", label, href: "/projects/shop/services/web?tab=settings#domains" }]);
    expect(title).toBe("1 custom domain isn't working");
  });
  it("is all clear once every domain answers", () => {
    expect(home(answer({ status: "ok" }, { status: "ready" }))).toMatchObject({ card: { status: "live" }, attention: [], unproven: [], note: null, title: "Everything is up" });
  });
  it("claims nothing while the status is unread, failed or left open", () => {
    expect(home(undefined)).toMatchObject({ attention: [], title: "Projects" });
    expect(home(undefined, true)).toMatchObject({
      attention: [],
      title: "No problems found",
      note: "Couldn't read custom domain status, so a problem there wouldn't show here.",
    });
    const open = [
      [],
      answer({ status: "ok" }, { status: "unknown" }),
      answer({ status: "ok" }, { status: "issuing", cause: "issuing" }),
      answer({ status: "skipped", message: "the DNS lookup timed out" }, { status: "ready" }),
    ];
    for (const domains of open) {
      const got = home(domains);
      expect(got).toMatchObject({ attention: [], title: "No problems found" });
      expect(got.unproven).toEqual(["It isn't known whether www.shop.test answers: the DNS or certificate check has no result yet."]);
    }
  });
  it("counts services, addons and domains in one sentence", () => {
    const { card } = home(answer({ status: "unresolved" }, { status: "missing" }));
    const mixed = { ...card, services: [{ name: "web", status: "failing" as const }], badAddons: [{ id: "shop-db", name: "db", label: "Failing", tone: "danger" as const }] };
    expect(wallTitle({ attention: attentionItems([mixed]), running: 1, elsewhere: false, checks: "known" })).toBe("1 service, 1 addon and 1 custom domain aren't healthy");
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
