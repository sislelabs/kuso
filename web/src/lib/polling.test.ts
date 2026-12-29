import { describe, expect, it } from "vitest";
import { casesOf } from "@/test/cases";
import { QueryClient } from "@tanstack/react-query";
import { BUSY_POLL_MS, IDLE_POLL_MS, SLOW_POLL_MS, projectBusy, projectPollMs, projectSlowPollMs } from "./polling";

describe("projectPollMs", () => {
  it("polls slowly when nothing cached is in flight", () => {
    const qc = new QueryClient();
    qc.setQueryData(["projects", "shop"], { environments: [{ status: { state: "live" } }] });
    qc.setQueryData(["projects", "shop", "services", "api", "builds"], [{ status: "succeeded" }, { status: "running" }]);
    qc.setQueryData(["projects", "shop", "builds", "latest", "production"], { api: { status: "succeeded" } });
    expect(projectPollMs(qc, "shop")).toBe(IDLE_POLL_MS);
  });

  it("polls fast while the shows work in flight", () => casesOf([
    ["describe", ["projects", "shop"], { environments: [{ status: { state: "deploying" } }] }],
    ["env list", ["projects", "shop", "envs"], [{ status: { state: "crashlooping" } }]],
    ["service builds", ["projects", "shop", "services", "api", "builds"], [{ status: "Running" }]],
    ["latest builds", ["projects", "shop", "builds", "latest", "production"], { api: { status: "queued" } }],
  ], (_name, key, data) => {
    const qc = new QueryClient();
    qc.setQueryData(key, data);
    expect(projectPollMs(qc, "shop")).toBe(BUSY_POLL_MS);
  }));

  it("ignores other projects and honours the caller's own signal", () => {
    const qc = new QueryClient();
    qc.setQueryData(["projects", "blog", "envs"], [{ status: { state: "deploying" } }]);
    expect(projectBusy(qc, "shop")).toBe(false);
    expect(projectPollMs(qc, "shop", true)).toBe(BUSY_POLL_MS);
  });
});

describe("projectSlowPollMs", () => {
  it("polls edit-only data rarely when idle, fast while work is in flight", () => {
    const qc = new QueryClient();
    expect(projectSlowPollMs(qc, "shop")).toBe(SLOW_POLL_MS);
    expect(projectSlowPollMs(qc, "shop", true)).toBe(BUSY_POLL_MS);
    qc.setQueryData(["projects", "shop", "envs"], [{ status: { state: "deploying" } }]);
    expect(projectSlowPollMs(qc, "shop")).toBe(BUSY_POLL_MS);
    expect(SLOW_POLL_MS).toBeGreaterThan(IDLE_POLL_MS);
  });
});
