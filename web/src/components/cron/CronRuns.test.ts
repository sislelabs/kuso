import { describe, expect, it } from "vitest";
import { cronRunSummary, runningReason } from "./CronRuns";

describe("runningReason", () => {
  it("says why a running run hasn't started, in words", () => {
    expect(runningReason({ name: "r", phase: "Running", message: "PodInitializing" })).toMatch(/setup steps/);
    expect(runningReason({ name: "r", phase: "Running" })).toBeUndefined();
    expect(runningReason({ name: "r", phase: "Failed", message: "OOMKilled" })).toBeUndefined();
  });
});

describe("cronRunSummary", () => {
  it("doesn't repeat an exit code the run's message already gives", () => {
    const run = { name: "r1", phase: "Failed", exitCode: 22, message: "the command exited with code 22" };
    expect(cronRunSummary(run)).not.toMatch(/exit 22/);
  });
  it("keeps the exit code when the message is about something else", () => {
    const run = { name: "r1", phase: "Failed", exitCode: 137, message: "OOMKilled" };
    expect(cronRunSummary(run)).toMatch(/exit 137/);
  });
});
