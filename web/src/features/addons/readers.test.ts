import { expect, it } from "vitest";
import type { KusoEnvironment } from "@/types/projects";
import { addonReaders } from "./readers";

const env = (service: string, group: string, spec: Partial<KusoEnvironment["spec"]>) =>
  ({
    metadata: { name: `${service}-${group}`, labels: { "kuso.sislelabs.com/env": group } },
    spec: { service, ...spec },
  }) as unknown as KusoEnvironment;

it("finds a clone and a named environment that read the addon, by mount or by reference", () => {
  const envs = [
    env("shop-web-staging", "staging", { envFromSecrets: ["shop-db-staging-conn"] }),
    env("shop-api", "staging", {
      envVars: [{ name: "DATABASE_URL", valueFrom: { secretKeyRef: { name: "shop-db-staging-conn", key: "DATABASE_URL" } } }],
    }),
    env("shop-api", "production", { envFromSecrets: ["shop-db-conn"] }),
  ];
  expect(addonReaders(envs, "shop", "shop-db-staging")).toEqual([
    { service: "web-staging", env: "staging" },
    { service: "api", env: "staging" },
  ]);
});
