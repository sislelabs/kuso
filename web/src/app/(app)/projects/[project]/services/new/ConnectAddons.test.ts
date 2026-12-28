import { describe, expect, it } from "vitest";
import type { KusoAddon } from "@/types/projects";
import { connectedByDefault, existingAddons, subscriptionFor } from "./ConnectAddons";

describe("existingAddons", () => {
  it("leaves out an environment's own copies", () => {
    const addon = (name: string, labels = {}) => ({ metadata: { name, labels }, spec: { kind: "postgres" } }) as KusoAddon;
    const all = [addon("shop-pg"), addon("shop-pg-staging", { "kuso.sislelabs.com/env": "staging" })];
    expect(existingAddons(all, "shop")).toEqual([{ short: "pg", kind: "postgres" }]);
  });
});

describe("subscriptionFor", () => {
  const existing = [
    { short: "cache", kind: "redis" },
    { short: "db", kind: "postgres" },
  ];
  const byDefault = (a: { kind: string }) => connectedByDefault(a.kind);
  it("connects databases and leaves caches off by default", () => {
    expect(subscriptionFor(existing, byDefault, [])).toEqual(["db"]);
  });
  it("names the addons even when every one is ticked", () => {
    expect(subscriptionFor(existing, () => true, ["mysql"])).toEqual(["cache", "db", "mysql"]);
    expect(subscriptionFor([], byDefault, ["postgres"])).toEqual(["postgres"]);
    expect(subscriptionFor([], byDefault, [])).toBeUndefined();
  });
  it("adds addons created with the service to an explicit list", () => {
    expect(subscriptionFor(existing, () => false, ["postgres"])).toEqual(["postgres"]);
  });
});
