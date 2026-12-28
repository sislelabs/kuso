import { readFileSync } from "node:fs";
import path from "node:path";
import { describe, expect, it } from "vitest";
import type { KusoAddon, KusoEnvironment, KusoService } from "@/types/projects";
import {
  ENV_CLONE_KINDS,
  cloneBaseName,
  envGroupCopiesAddon,
  envGroupName,
  groupReferenceNames,
  isProductionGroup,
  isProductionResource,
  resourceGroup,
  resourceInGroup,
  serviceEnvOptions,
  wakeEnvParam,
} from "./env-group";

function env(kind: string, label?: string): KusoEnvironment {
  return {
    metadata: { name: "x", labels: label ? { "kuso.sislelabs.com/env": label } : {} },
    spec: { kind },
  } as unknown as KusoEnvironment;
}

describe("envGroupName", () => {
  it("names a staging clone by its group, not its production kind", () => {
    const staging = env("production", "staging");
    expect(envGroupName(staging)).toBe("staging");
    expect(isProductionGroup(staging)).toBe(false);
  });

  it("returns production for the production group", () => {
    expect(envGroupName(env("production", "production"))).toBe("production");
  });

  it("falls back to spec.kind for legacy envs without the label", () => {
    expect(envGroupName(env("preview"))).toBe("preview");
  });

  it("defaults to production when no env is loaded", () => {
    expect(envGroupName(undefined)).toBe("production");
  });
});

function named(name: string, service: string, kind: string, label?: string): KusoEnvironment {
  return {
    metadata: { name, labels: label ? { "kuso.sislelabs.com/env": label } : {} },
    spec: { kind, service },
  } as unknown as KusoEnvironment;
}

describe("wakeEnvParam", () => {
  it("omits env for production and sends the CR name otherwise", () => {
    expect(wakeEnvParam(named("p-api-production", "p-api", "production", "production"), "production")).toBeUndefined();
    // A preview CR is "<fqn>-pr-N"; the group name would not resolve.
    expect(wakeEnvParam(named("p-api-pr-7", "p-api", "preview", "preview-pr-7"), "preview-pr-7")).toBe("p-api-pr-7");
    expect(wakeEnvParam(undefined, "staging")).toBe("staging");
    expect(wakeEnvParam(undefined, "production")).toBeUndefined();
  });
});

describe("serviceEnvOptions", () => {
  it("lists only this service's envs, production first", () => {
    const opts = serviceEnvOptions(
      [
        named("p-api-staging", "p-api", "production", "staging"),
        named("p-web-production", "p-web", "production", "production"),
        named("p-api-production", "p-api", "production", "production"),
      ],
      "p-api",
    );
    expect(opts.map((o) => o.value)).toEqual(["production", "staging"]);
  });
});

describe("resource group membership", () => {
  const staging = { "kuso.sislelabs.com/env": "staging" };

  it("treats unlabelled CRs as production and shared", () => {
    expect(resourceGroup(undefined)).toBe("production");
    expect(resourceGroup(staging)).toBe("staging");
    expect(isProductionResource({ "kuso.sislelabs.com/env": "production" })).toBe(true);
    expect(isProductionResource(staging)).toBe(false);
    expect(resourceInGroup(undefined, "staging")).toBe(true);
    expect(resourceInGroup(staging, "production")).toBe(false);
    expect(resourceInGroup(staging, "qa")).toBe(false);
  });

  it("strips the group suffix, including the short preview suffix", () => {
    expect(cloneBaseName("api-staging", "staging")).toBe("api");
    expect(cloneBaseName("db-pr-4", "preview-pr-4")).toBe("db");
    expect(cloneBaseName("api", "production")).toBe("api");
  });

  it("offers base names in a clone group and hides clones in production", () => {
    const items = [
      { name: "api", labels: undefined },
      { name: "worker", labels: undefined },
      { name: "api-staging", labels: staging },
      { name: "api-qa", labels: { "kuso.sislelabs.com/env": "qa" } },
    ];
    expect(groupReferenceNames(items, "production")).toEqual(["api", "worker"]);
    expect(groupReferenceNames(items, "staging")).toEqual(["api", "worker"]);
    expect(groupReferenceNames([items[2]], "staging")).toEqual(["api"]);
  });
});

describe("envGroupCopiesAddon", () => {
  const addon = (annotations?: Record<string, string>, spec = {}) =>
    ({ metadata: { name: "shop-spare", annotations }, spec: { project: "shop", kind: "postgres", ...spec } }) as KusoAddon;
  const svc = (spec: object) => ({ metadata: { name: "shop-api" }, spec: { project: "shop", ...spec } }) as KusoService;
  const onRequest = addon({ "kuso.sislelabs.com/mount-on-request": "db" });

  it("copies an ordinary addon nobody subscribes to", () => {
    expect(envGroupCopiesAddon(addon(), [svc({ subscribedAddons: [] })], "shop")).toBe(true);
  });

  it("leaves out a copy of another addon that no service names", () => {
    const services = [svc({}), svc({ subscribedAddons: ["db"] })];
    expect(envGroupCopiesAddon(onRequest, services, "shop")).toBe(false);
    expect(envGroupCopiesAddon(addon(undefined, { restoreFrom: { id: "r" } }), services, "shop")).toBe(false);
  });

  it("copies it once a service subscribes or references it", () => {
    expect(envGroupCopiesAddon(onRequest, [svc({ subscribedAddons: ["spare"] })], "shop")).toBe(true);
    const ref = { name: "URL", valueFrom: { secretKeyRef: { name: "shop-spare-conn", key: "URL" } } };
    expect(envGroupCopiesAddon(onRequest, [svc({ envVars: [ref] })], "shop")).toBe(true);
  });
});

describe("ENV_CLONE_KINDS", () => {
  it("matches the server's list", () => {
    const go = readFileSync(path.resolve(__dirname, "../../../server-go/internal/addons/isolated_envs.go"), "utf8");
    const list = /var EnvCloneKinds = \[\]string\{([^}]*)\}/.exec(go)?.[1] ?? "";
    expect([...list.matchAll(/"(\w+)"/g)].map((m) => m[1])).toEqual([...ENV_CLONE_KINDS]);
  });
});
