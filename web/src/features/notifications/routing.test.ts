import { describe, expect, it } from "vitest";
import type { NotificationEventType } from "./api";
import { missedPages, receivesEvent } from "./routing";

const catalogue: NotificationEventType[] = [
  { type: "build.failed", label: "Build failed", group: "build", defaultMention: "@here" },
  { type: "pod.crashed", label: "Pod crashed", group: "runtime", defaultMention: "@here", closedBy: "pod.recovered" },
  { type: "pod.recovered", label: "Pod recovered", group: "runtime", defaultMention: "" },
  { type: "ingress.down", label: "Ingress down", group: "runtime", defaultMention: "@here", alwaysSent: true },
];
const custom = { events: ["pod.crashed"], pipelines: [], config: {} };

describe("receivesEvent", () => {
  it("adds closers and critical alerts to a custom list", () => {
    expect(receivesEvent(custom, "pod.recovered", catalogue)).toBe(true);
    expect(receivesEvent(custom, "ingress.down", catalogue)).toBe(true);
    expect(receivesEvent(custom, "build.failed", catalogue)).toBe(false);
  });

  it("leaves critical alerts out for a project channel or an opt-out", () => {
    expect(receivesEvent({ ...custom, pipelines: ["shop"] }, "ingress.down", catalogue)).toBe(false);
    expect(receivesEvent({ ...custom, config: { skipCritical: true } }, "ingress.down", catalogue)).toBe(false);
  });
});

describe("missedPages", () => {
  it("names the paging events a channel never gets", () => {
    expect(missedPages(custom, catalogue).map((t) => t.type)).toEqual(["build.failed"]);
    expect(missedPages({ events: [], pipelines: [] }, catalogue)).toEqual([]);
  });
});
