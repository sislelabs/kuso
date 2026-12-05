import { describe, expect, it } from "vitest";
import { cronListRefetchInterval, errorsQueryKey } from "./hooks";

describe("errorsQueryKey", () => {
  // Without env in the key, switching staging → production served the
  // cached staging groups until the next refetch.
  it("keys each environment separately", () => {
    expect(errorsQueryKey("p", "api", "24h", "staging")).not.toEqual(errorsQueryKey("p", "api", "24h", "production"));
    expect(errorsQueryKey("p", "api", "24h")).toEqual(errorsQueryKey("p", "api", "24h", ""));
  });
});

describe("cronListRefetchInterval", () => {
  const cron = (phase?: string) => ({ status: phase ? { lastRun: { name: "r", phase } } : {} });
  // The status pill reads the cron list; without a poll it said "Running"
  // long after the run had finished.
  it("polls while a cron's last run is still running", () => {
    expect(cronListRefetchInterval([cron("Succeeded"), cron("Running")], false)).toBe(3_000);
  });
  it("falls back once every run has finished", () => {
    expect(cronListRefetchInterval([cron("Succeeded"), cron()], false)).toBe(false);
    expect(cronListRefetchInterval(undefined, 15_000)).toBe(15_000);
  });
});
