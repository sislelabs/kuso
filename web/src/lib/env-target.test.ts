import { describe, expect, it } from "vitest";
import { counterpartIn, placeService, serviceLabel, shortNameFromURL, sourceServiceOf } from "./env-target";
import type { KusoEnvironmentSummary } from "@/types/projects";

const ENV = "kuso.sislelabs.com/env";
const svc = (name: string, group?: string) => ({ metadata: { name, labels: group ? { [ENV]: group } : undefined } });
const env = (name: string, service: string, group: string) =>
  ({ metadata: { name, labels: { [ENV]: group } }, spec: { service, kind: "production" } }) as unknown as KusoEnvironmentSummary;

describe("shortNameFromURL", () => {
  it("keeps a service that starts with the project's name", () => {
    const list = [svc("ux-app-ux-app"), svc("ux-app-ux-app-staging", "staging")];
    expect(shortNameFromURL("ux-app", "ux-app-staging", list)).toBe("ux-app-staging");
    expect(shortNameFromURL("ux-app", "ux-app", list)).toBe("ux-app");
    expect(shortNameFromURL("ux-app", "ux-app-ux-app-staging", list)).toBe("ux-app-staging");
  });
  it("strips the project from a full name", () => {
    expect(shortNameFromURL("shop", "shop-web", [svc("shop-web")])).toBe("web");
  });
  it("waits for the list only when the name is ambiguous", () => {
    expect(shortNameFromURL("shop", "web", undefined)).toBe("web");
    expect(shortNameFromURL("shop", "shop-web", undefined)).toBeNull();
  });
  it("names what was asked for when nothing matches", () => {
    expect(shortNameFromURL("shop", "shop-gone", [svc("shop-web")])).toBe("shop-gone");
  });
});

describe("placeService", () => {
  const services = [svc("two-web"), svc("two-web-staging", "staging"), svc("two-api")];
  const envs = [env("two-web-production", "two-web", "production"), env("two-api-production", "two-api", "production"), env("two-api-qa", "two-api", "qa")];
  it("never shows the production service under a cloned environment", () => {
    expect(placeService("two", "web", "staging", services, envs)).toEqual({ kind: "elsewhere", service: "web-staging", env: "staging" });
    expect(placeService("two", "api", "staging", services, envs)).toEqual({ kind: "absent" });
  });
  it("keeps a shared service with its own env", () => {
    expect(placeService("two", "api", "qa", services, envs)).toEqual({ kind: "here" });
    expect(placeService("two", "api", "production", services, envs)).toEqual({ kind: "here" });
  });
  it("opens a clone under its own environment", () => {
    expect(placeService("two", "web-staging", "production", services, envs)).toEqual({ kind: "elsewhere", service: "web-staging", env: "staging" });
  });
});

describe("counterpartIn", () => {
  const services = [svc("two-web"), svc("two-web-staging", "staging"), svc("two-web-pr-7", "preview-pr-7")];
  it("maps between a service and its copies", () => {
    expect(counterpartIn("two", "web", "staging", services)).toBe("web-staging");
    expect(counterpartIn("two", "web-staging", "production", services)).toBe("web");
    expect(counterpartIn("two", "web-staging", "preview-pr-7", services)).toBe("web-pr-7");
    expect(counterpartIn("two", "web", "qa", services)).toBeNull();
  });
});

describe("sourceServiceOf", () => {
  const SRC = "kuso.sislelabs.com/env-group-source-service";
  it("names the service an env group's copy was made from", () => {
    const copy = { metadata: { name: "ux6-app-ux6-app-staging", labels: { [ENV]: "staging" }, annotations: { [SRC]: "ux6-app-ux6-app" } } };
    expect(sourceServiceOf("ux6-app", "ux6-app-staging", copy)).toBe("ux6-app");
  });
  it("falls back to the copy's name without its group", () => {
    expect(sourceServiceOf("shop", "web-staging", svc("shop-web-staging", "staging"))).toBe("web");
  });
  it("keeps a service that is no copy", () => {
    expect(sourceServiceOf("shop", "web", svc("shop-web"))).toBe("web");
    expect(sourceServiceOf("shop", "web", undefined)).toBe("web");
  });
});

describe("serviceLabel", () => {
  it("names a staging copy after the service it copies", () => {
    expect(serviceLabel("shop", svc("shop-web-staging", "staging"))).toBe("web");
    expect(serviceLabel("shop", { ...svc("shop-web-staging", "staging"), spec: { displayName: "Storefront-staging" } })).toBe("Storefront");
  });
  it("keeps a production service's own name", () => {
    expect(serviceLabel("shop", svc("shop-web"))).toBe("web");
    expect(serviceLabel("shop", { ...svc("shop-web"), spec: { displayName: "Storefront" } })).toBe("Storefront");
  });
});
