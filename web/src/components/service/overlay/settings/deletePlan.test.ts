import { describe, expect, it } from "vitest";
import type { KusoAddon, KusoEnvironment, KusoService } from "@/types/projects";
import { copyPlans, envGroupCopies, exclusiveAddons, serviceEnvs } from "./deletePlan";

const svc = (name: string, spec: Partial<KusoService["spec"]>) =>
  ({ metadata: { name: `p-${name}` }, spec: { project: "p", ...spec } }) as unknown as KusoService;
const addon = (name: string) => ({ metadata: { name: `p-${name}` }, spec: { kind: "postgres" } }) as unknown as KusoAddon;

describe("exclusiveAddons", () => {
  const addons = [addon("db"), addon("cache"), addon("queue")];
  it("returns addons only the deleted service uses", () => {
    const services = [
      svc("api", { subscribedAddons: ["db", "cache"] }),
      svc("web", { subscribedAddons: ["cache"] }),
      svc("worker", { subscribedAddons: [] }),
    ];
    expect(exclusiveAddons("p", "api", services, addons).map((a) => a.metadata.name)).toEqual(["p-db"]);
  });
  it("treats an unset subscription as using every addon", () => {
    const services = [svc("api", { subscribedAddons: ["db"] }), svc("web", {})];
    expect(exclusiveAddons("p", "api", services, addons)).toEqual([]);
  });
  it("counts another service's env-var reference as a use", () => {
    const services = [
      svc("api", { subscribedAddons: ["queue"] }),
      svc("web", {
        subscribedAddons: [],
        envVars: [{ name: "Q", valueFrom: { secretKeyRef: { name: "p-queue-conn", key: "URL" } } }],
      }),
    ];
    expect(exclusiveAddons("p", "api", services, addons)).toEqual([]);
  });
});

describe("envGroupCopies", () => {
  const copy = (name: string, group: string, source: string) =>
    ({
      metadata: {
        name: `p-${name}`,
        labels: { "kuso.sislelabs.com/env": group },
        annotations: { "kuso.sislelabs.com/env-group-source-service": `p-${source}` },
      },
      spec: { project: "p" },
    }) as unknown as KusoService;
  it("finds the env-group copies the server deletes with the service", () => {
    const services = [svc("api", {}), svc("web", {}), copy("api-staging", "staging", "api"), copy("web-staging", "staging", "web")];
    expect(envGroupCopies("p", "api", services).map((s) => s.metadata.name)).toEqual(["p-api-staging"]);
  });
  it("leaves out a copy older than the service, which the server keeps", () => {
    const at = (s: KusoService, creationTimestamp: string, annotations = {}): KusoService => ({
      ...s,
      metadata: { ...s.metadata, creationTimestamp, annotations: { ...s.metadata.annotations, ...annotations } },
    });
    const old = at(copy("api-staging", "staging", "api"), "2026-12-01T00:00:00Z");
    expect(envGroupCopies("p", "api", [at(svc("api", {}), "2026-12-20T00:00:00Z"), old])).toEqual([]);
    // Renamed since: its own creation is the rename's.
    const renamed = at(svc("api", {}), "2026-12-20T00:00:00Z", { "kuso.sislelabs.com/first-created-at": "2026-11-01T00:00:00Z" });
    expect(envGroupCopies("p", "api", [renamed, old])).toEqual([old]);
  });
  it("doesn't offer another environment's own addon", () => {
    const own = { ...addon("db-staging"), metadata: { name: "p-db-staging", labels: { "kuso.sislelabs.com/env": "staging" } } } as KusoAddon;
    const services = [svc("api", {}), copy("api-staging", "staging", "api")];
    expect(exclusiveAddons("p", "api", services, [addon("db"), own]).map((a) => a.metadata.name)).toEqual(["p-db"]);
    expect(exclusiveAddons("p", "api-staging", services.slice(1), [own])).toEqual([own]);
  });
  it("doesn't count a copy's addon use as another service's", () => {
    const services = [svc("api", { subscribedAddons: ["db"] }), { ...copy("api-staging", "staging", "api"), spec: { project: "p", subscribedAddons: ["db"] } } as KusoService];
    expect(exclusiveAddons("p", "api", services, [addon("db")]).map((a) => a.metadata.name)).toEqual(["p-db"]);
  });
});

describe("copyPlans", () => {
  const inEnv = (group: string) => ({ "kuso.sislelabs.com/env": group });
  const copy = (name: string, group: string, source: string) =>
    ({
      metadata: { name: `p-${name}`, labels: inEnv(group), annotations: { "kuso.sislelabs.com/env-group-source-service": `p-${source}` } },
      spec: { project: "p" },
    }) as unknown as KusoService;
  const env = (service: string, group: string) =>
    ({ metadata: { name: `p-${service}-x`, labels: inEnv(group) }, spec: { service: `p-${service}` } }) as unknown as KusoEnvironment;
  const db = { ...addon("db-staging"), metadata: { name: "p-db-staging", labels: inEnv("staging") } } as KusoAddon;
  const services = [svc("api", {}), svc("web", {}), copy("api-staging", "staging", "api"), copy("web-staging", "staging", "web")];

  it("takes the group's databases only with its last service", () => {
    const both = [env("api", "production"), env("api-staging", "staging"), env("web-staging", "staging")];
    expect(copyPlans("p", "api", services, both, [addon("db"), db])).toEqual([
      { env: "staging", service: "api-staging", databases: [], keptDatabases: ["db-staging"] },
    ]);
    expect(copyPlans("p", "api", services.slice(0, 3), both.slice(0, 2), [addon("db"), db])).toEqual([
      { env: "staging", service: "api-staging", databases: ["db-staging"], keptDatabases: [] },
    ]);
  });
  it("is empty for a service without copies", () => {
    expect(copyPlans("p", "api-staging", services, [], [db])).toEqual([]);
  });
});

describe("serviceEnvs", () => {
  it("lists production first, then previews and named envs", () => {
    const env = (name: string, kind: KusoEnvironment["spec"]["kind"], extra: object = {}) =>
      ({ metadata: { name, labels: {} }, spec: { project: "p", service: "p-api", kind, ...extra } }) as unknown as KusoEnvironment;
    const out = serviceEnvs("p", "api", [
      env("p-api-pr-3", "preview", { pullRequest: { number: 3 } }),
      env("p-api-production", "production"),
      { ...env("p-web-production", "production"), spec: { project: "p", service: "p-web", kind: "production" } } as KusoEnvironment,
    ]);
    expect(out.map((e) => e.label)).toEqual(["production", "PR #3"]);
  });
});
