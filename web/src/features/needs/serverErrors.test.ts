import { describe, expect, it } from "vitest";
import type { NeedItem } from "./api";
import { serverErrorsItem } from "./serverErrors";

const item = (over: Partial<NeedItem>): NeedItem => ({ id: "x", kind: "server-errors", severity: "critical", title: "t", fixes: [], ...over });

describe("serverErrorsItem", () => {
  const items = [
    item({ id: "crash", kind: "crashing", service: "web", env: "production" }),
    item({ id: "stg", service: "web", env: "staging" }),
    item({ id: "api", service: "api", env: "production" }),
  ];

  it("matches the service and env", () => {
    expect(serverErrorsItem(items, "web", "staging")?.id).toBe("stg");
    expect(serverErrorsItem(items, "api", "production")?.id).toBe("api");
  });

  it("ignores other kinds and other envs", () => {
    expect(serverErrorsItem(items, "web", "production")).toBeUndefined();
    expect(serverErrorsItem(undefined, "web", "production")).toBeUndefined();
  });
});
