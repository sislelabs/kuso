import { describe, expect, it } from "vitest";
import { envSwitchHref } from "./hrefs";
import type { KusoEnvironmentSummary, KusoService } from "@/types/projects";

const ENV = "kuso.sislelabs.com/env";
const svc = (name: string, group?: string) => ({ metadata: { name, labels: group ? { [ENV]: group } : undefined }, spec: {} }) as unknown as KusoService;
const at = (pathname: string, search: string, env: string) =>
  envSwitchHref({
    project: "two",
    pathname,
    search,
    env,
    services: [svc("two-web"), svc("two-web-staging", "staging"), svc("two-api")],
    environments: [{ metadata: { name: "two-api-qa", labels: { [ENV]: "qa" } }, spec: { service: "two-api" } } as unknown as KusoEnvironmentSummary],
    addons: [svc("two-db"), svc("two-db-staging", "staging"), svc("two-cache")],
  });

describe("envSwitchHref", () => {
  it("goes to the environment's own copy of the service", () => {
    expect(at("/projects/two/services/web", "tab=variables", "staging")).toBe("/projects/two/services/web-staging?tab=variables&env=staging");
    expect(at("/projects/two/services/web-staging", "env=staging&tab=logs", "production")).toBe("/projects/two/services/web?tab=logs");
  });
  it("stays on a service both environments share", () => {
    expect(at("/projects/two/services/api", "", "qa")).toBe("/projects/two/services/api?env=qa");
  });
  it("falls back to the canvas when the environment has no such service", () => {
    expect(at("/projects/two/services/api", "tab=settings", "staging")).toBe("/projects/two?env=staging");
  });
  it("maps an open side panel the same way", () => {
    expect(at("/projects/two", "service=web&tab=variables", "staging")).toBe("/projects/two?service=web-staging&tab=variables&env=staging");
    expect(at("/projects/two", "service=api&tab=variables", "staging")).toBe("/projects/two?env=staging");
  });
  it("maps addons to their clone and keeps shared ones", () => {
    expect(at("/projects/two/addons/db", "", "staging")).toBe("/projects/two/addons/db-staging?env=staging");
    expect(at("/projects/two/addons/cache", "", "staging")).toBe("/projects/two/addons/cache?env=staging");
  });
});
