import { QueryClient } from "@tanstack/react-query";
import { describe, expect, it } from "vitest";
import { projectQueryKey, projectRefetchInterval, projectsPulseQueryKey, projectsSummaryQueryKey } from "./hooks";

const env = (state?: string) => ({ status: state ? { state } : undefined });

describe("projectRefetchInterval", () => {
  it("polls fast while any env is mid-transition", () => {
    for (const s of ["building", "deploying", "crashlooping", "degraded"]) {
      expect(projectRefetchInterval({ environments: [env("running"), env(s)] })).toBe(5_000);
    }
  });

  it("still polls, slowly, when everything is steady or unknown", () => {
    expect(projectRefetchInterval({ environments: [env("running"), env("sleeping"), env()] })).toBe(30_000);
    expect(projectRefetchInterval(undefined)).toBe(30_000);
  });
});

describe("fleet query keys", () => {
  it("can't be a project's key, whatever the project is called", () => {
    const qc = new QueryClient();
    qc.setQueryData(projectsPulseQueryKey, { window: "24h" });
    qc.setQueryData(projectsSummaryQueryKey, []);
    expect(qc.getQueryData(projectQueryKey("pulse"))).toBeUndefined();
    expect(qc.getQueryData(projectQueryKey("summary"))).toBeUndefined();
  });
});
