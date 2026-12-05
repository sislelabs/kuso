import { isCurrentPod, type ServicePod } from "@/features/pods";

// The service pods endpoint also reports why a pod isn't ready; older
// servers omit these fields.
export type RolloutPod = ServicePod & { reason?: string; message?: string; restarts?: number };

export type RolloutStep = "scheduling" | "pulling" | "starting" | "ready";

export const ROLLOUT_STEPS: { step: RolloutStep; label: string }[] = [
  { step: "scheduling", label: "Scheduled" },
  { step: "pulling", label: "Image pulled" },
  { step: "starting", label: "Started" },
  { step: "ready", label: "Ready" },
];

export interface RolloutState {
  // The step in progress (or reached, when status is "done").
  step: RolloutStep;
  status: "active" | "failed" | "done" | "idle";
  title: string;
  detail?: string;
  ready: number;
  total: number;
  // No node has the CPU or memory the pod asks for: a smaller size fits.
  tooBig?: boolean;
}

const PULL_FAILED = new Set(["ImagePullBackOff", "ErrImagePull", "InvalidImageName", "ErrImageNeverPull", "RegistryUnavailable"]);
const START_FAILED = new Set(["CrashLoopBackOff", "CreateContainerConfigError", "CreateContainerError", "RunContainerError", "Error", "OOMKilled"]);
const PULLING = new Set(["ContainerCreating"]);

// imageRolloutState folds env state + pod status into one rollout stage
// for services that deploy a registry image (no build to show).
// silent is the env's notListening summary: up, but its port doesn't answer.
export function imageRolloutState(
  envState: string | undefined,
  allPods: readonly RolloutPod[] | undefined,
  silent?: string,
  // status.rolloutPending "applying": the pods still are the previous ones.
  applying = false,
  // The server says the previous version still serves (rolloutInFlight).
  previousServing = false,
): RolloutState | undefined {
  if (envState === "stopped") return { step: "scheduling", status: "idle", title: "Stopped", detail: "Start the service to roll it out again.", ready: 0, total: 0 };
  if (envState === "sleeping") return { step: "ready", status: "idle", title: "Asleep", detail: "It wakes on the next request.", ready: 0, total: 0 };
  if (!allPods) return undefined;
  // A draining old ReplicaSet isn't part of this rollout.
  const pods = allPods.filter(isCurrentPod);
  const total = pods.length;
  const ready = pods.filter((p) => p.ready).length;
  // The pods are up but the server still counts this as rolling out: the
  // header says so too, so "Running" waits for it.
  // With the previous version still serving and no pod marked previous,
  // the new ones don't exist yet: the pods split reads "0/1 new" too.
  const notCreated = previousServing && !allPods.some((p) => p.current === false);
  if (total > 0 && ready === total && envState === "deploying" && (applying || notCreated)) {
    return { step: "scheduling", status: "active", title: "Applying the change", detail: "The new pod hasn't been created yet.", ready, total };
  }
  if (total > 0 && ready === total && envState === "deploying") {
    return { step: "ready", status: "active", title: "Finishing the rollout", detail: "Every new pod is ready; the rollout is wrapping up.", ready, total };
  }
  if (total > 0 && ready === total) return { step: "ready", status: "done", title: "Running", ready, total };

  // The env's state is read after the pods': a failing pod under "running"
  // is the one the last rollout just replaced.
  if (envState === "running") {
    return { step: "ready", status: "active", title: "Finishing the rollout", detail: "Pods of the previous attempt are being removed.", ready, total };
  }
  const notReady = pods.filter((p) => !p.ready);
  const pullFail = notReady.find((p) => p.reason && PULL_FAILED.has(p.reason));
  if (pullFail) {
    return { step: "pulling", status: "failed", title: "Image pull failed", detail: pullFail.summary || pullFail.message || pullFail.reason, ready, total };
  }
  const startFail = notReady.find((p) => p.reason && START_FAILED.has(p.reason));
  if (startFail || envState === "crashlooping") {
    return {
      step: "starting",
      status: "failed",
      title: "The container keeps crashing",
      detail: startFail?.summary || startFail?.message || startFail?.reason || "Check the Logs tab for the error it exits with.",
      ready,
      total,
    };
  }
  // The server marks a rollout stuck when pods can't be placed or it has
  // stalled > 10 min; past that point it isn't "waiting" any more.
  const stuck = envState === "stuck";
  if (total === 0) {
    return stuck
      ? { step: "scheduling", status: "failed", title: "Can't start", detail: "No pod was created for this rollout.", ready, total }
      : { step: "scheduling", status: "active", title: "Waiting for a pod", detail: "The deployment is being created.", ready, total };
  }
  const unscheduled = notReady.find((p) => p.reason === "Unschedulable");
  if (unscheduled) {
    return {
      step: "scheduling",
      status: stuck ? "failed" : "active",
      title: stuck ? "Can't schedule a pod" : "Waiting for room on a node",
      detail: unscheduled.summary || unscheduled.message,
      ready,
      total,
      tooBig: /insufficient (cpu|memory)|enough free (cpu|memory)/i.test(`${unscheduled.summary ?? ""} ${unscheduled.message ?? ""}`),
    };
  }
  // Init containers run (waiting for addons, preparing volumes) after the
  // pod is placed and before the app's image matters.
  if (notReady.some((p) => p.reason === "PodInitializing" || p.reason?.startsWith("Init:"))) {
    return { step: "pulling", status: "active", title: "Preparing the pod", detail: "Waiting for its addons and setup steps before the app starts.", ready, total };
  }
  if (notReady.some((p) => (p.reason && PULLING.has(p.reason)) || (p.phase === "Pending" && !p.reason))) {
    return { step: "pulling", status: "active", title: "Creating the container", detail: "The image is pulled first if this node doesn't have it yet.", ready, total };
  }
  if (silent) {
    return { step: "starting", status: stuck ? "failed" : "active", title: "Running, but not answering", detail: `${silent}.`, ready, total };
  }
  return { step: "starting", status: "active", title: "Starting", detail: "Waiting for the container to pass its health check.", ready, total };
}
