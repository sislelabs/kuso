import { describe, expect, it } from "vitest";
import { imageRolloutState, type RolloutPod } from "./imageRollout";

const pod = (p: Partial<RolloutPod>): RolloutPod => ({ name: "web-1", ready: false, ...p });

describe("imageRolloutState", () => {
  it("waits for data", () => {
    expect(imageRolloutState("deploying", undefined)).toBeUndefined();
  });
  it("walks the stages", () => {
    expect(imageRolloutState("deploying", [])?.step).toBe("scheduling");
    expect(imageRolloutState("deploying", [pod({ phase: "Pending", reason: "Unschedulable", message: "0/3 nodes" })])).toMatchObject({
      step: "scheduling",
      detail: "0/3 nodes",
    });
    expect(imageRolloutState("deploying", [pod({ phase: "Pending", reason: "ContainerCreating" })])?.step).toBe("pulling");
    expect(imageRolloutState("deploying", [pod({ phase: "Running" })])?.step).toBe("starting");
    expect(imageRolloutState("running", [pod({ ready: true })])).toMatchObject({ step: "ready", status: "done" });
  });
  it("names pull and crash failures", () => {
    expect(imageRolloutState("deploying", [pod({ reason: "ImagePullBackOff", message: "not found" })])).toMatchObject({
      step: "pulling",
      status: "failed",
      detail: "not found",
    });
    expect(imageRolloutState("crashlooping", [pod({ phase: "Running", reason: "CrashLoopBackOff" })])).toMatchObject({
      step: "starting",
      status: "failed",
    });
  });
  it("treats stopped and asleep as idle", () => {
    expect(imageRolloutState("stopped", [])?.status).toBe("idle");
    expect(imageRolloutState("sleeping", undefined)?.status).toBe("idle");
  });
  it("counts only current pods; a draining old ReplicaSet isn't part of the rollout", () => {
    const st = imageRolloutState("running", [pod({ name: "web-new", ready: true }), pod({ name: "web-old", ready: false, current: false })]);
    expect(st).toMatchObject({ status: "done", ready: 1, total: 1 });
  });
  it("reads a stuck unschedulable rollout as failed with the plain summary", () => {
    const st = imageRolloutState("stuck", [pod({ phase: "Pending", reason: "Unschedulable", message: "0/3 nodes are available", summary: "No node has enough memory" })]);
    expect(st).toMatchObject({ status: "failed", detail: "No node has enough memory" });
  });
  it("offers a smaller size only when no node has the CPU or memory", () => {
    const tooBig = pod({ phase: "Pending", reason: "Unschedulable", message: "0/3 nodes are available: 3 Insufficient memory." });
    expect(imageRolloutState("stuck", [tooBig])?.tooBig).toBe(true);
    const tainted = pod({ phase: "Pending", reason: "Unschedulable", message: "0/1 nodes are available: 1 node(s) had untolerated taint" });
    expect(imageRolloutState("stuck", [tainted])?.tooBig).toBe(false);
  });
});

describe("a container that runs but doesn't answer", () => {
  const pod = { name: "web-1", phase: "Running", ready: false } as RolloutPod;
  const silent = "The app is running but nothing is listening on port 8080; its log says it listens on 80";

  it("says so while deploying, and fails once the server calls it stuck", () => {
    expect(imageRolloutState("deploying", [pod], silent)).toMatchObject({ status: "active", detail: `${silent}.` });
    expect(imageRolloutState("stuck", [pod], silent)).toMatchObject({ status: "failed", title: "Running, but not answering" });
  });

  it("never shows a failed rollout under a running env", () => {
    const pulling = { ...pod, reason: "ImagePullBackOff" } as RolloutPod;
    expect(imageRolloutState("running", [pulling])?.status).toBe("active");
  });
});

// r5 ux L8: while the previous version still serves and no pod is marked
// previous, the new pods don't exist yet; "every new pod is ready" beside
// "0/1 new" contradicted the pods split.
describe("before the new pods exist", () => {
  it("is applying, not finishing", () => {
    const old = [pod({ ready: true, phase: "Running", current: true })];
    expect(imageRolloutState("deploying", old, undefined, false, true)?.title).toBe("Applying the change");
    expect(imageRolloutState("deploying", old, undefined, false, false)?.title).toBe("Finishing the rollout");
    const split = [pod({ ready: true, current: false }), pod({ name: "web-2", ready: true, current: true })];
    expect(imageRolloutState("deploying", split, undefined, false, true)?.title).toBe("Finishing the rollout");
  });
});
