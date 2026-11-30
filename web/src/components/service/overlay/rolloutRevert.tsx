"use client";

import { useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { toastError } from "@/lib/errors";
import { relativeTime } from "@/lib/format";
import { envGroupName } from "@/lib/env-group";
import { ConfirmDialog } from "@/components/shared/ConfirmDialog";
import { snapshotRollout, trackRollout } from "@/features/projects/rolloutToast";
import {
  clearReverting,
  describeRevision,
  envRevisionName,
  isVarChange,
  markReverting,
  planRevert,
  revertRevision,
  undoRevision,
  useReverting,
  useRevisions,
  variableLabel,
  type Revision,
  type RevertPlan,
  type RevertStep,
} from "@/features/revisions";
import { patchService } from "@/features/services/api";
import { rolloutFacts } from "@/lib/status";
import type { KusoEnvironment } from "@/types/projects";

// useRolloutRevert is the one "undo what broke the rollout" action, shared
// by the failing-rollout card and the header (and so the phone's action
// bar). It puts the config back to what the version still serving runs
// with: variables to their stored earlier values, settings to their earlier
// value or default.
export function useRolloutRevert(project: string, service: string, env: KusoEnvironment | undefined) {
  const failing = env?.status?.state === "rollout_failing";
  const revs = useRevisions(project, "service", failing ? service : undefined);
  const envName = env?.metadata?.name;
  const envRevs = useRevisions(project, "environment", failing && envName ? envRevisionName(project, envName) : undefined);
  const qc = useQueryClient();
  const reverting = useReverting(project, service, failing);
  const [confirm, setConfirm] = useState(false);
  const [pending, setPending] = useState(false);
  const loaded = revs.isSuccess && (!envName || envRevs.isSuccess);
  const plan = failing && loaded ? planRevert([...revs.data, ...(envRevs.data ?? [])], rolloutFacts(env?.status)?.previousSince) : null;
  const changeLabel = plan ? labelOf(plan) : "";
  const toDefault = !!plan && plan.steps.length > 0 && plan.steps.every((s) => s.kind === "default");

  const onConfirm = async () => {
    if (!plan) return;
    setPending(true);
    const snap = await snapshotRollout(project, service);
    markReverting(project, service);
    try {
      for (const step of plan.steps) await runStep(project, service, step);
      trackRollout(snap, {
        label: service,
        qc,
        rollingText: `Reverting ${service}…`,
        doneText: `Reverted ${service}`,
      });
    } catch (e) {
      clearReverting(project, service);
      toastError(e, "Revert failed");
    } finally {
      void qc.invalidateQueries({ queryKey: ["projects", project] });
      setPending(false);
      setConfirm(false);
    }
  };

  const onlyEnv = !!plan && plan.steps.length > 0 && plan.steps.every((s) => s.change.kind === "environment");
  const dialog = (
    <ConfirmDialog
      open={confirm}
      title={toDefault ? "Revert to the default?" : "Revert to the previous config?"}
      destructive={false}
      confirmLabel="Revert"
      body={
        plan && (
          <div className="space-y-2">
            <p>Goes back to the config the version still serving runs with:</p>
            <ul className="list-disc space-y-1 pl-4">
              {plan.steps.map((s) => (
                <li key={s.change.id}>{describeStep(s, plan)}</li>
              ))}
            </ul>
            {plan.kept.length > 0 && (
              <p>
                Stays as it is now, because kuso has no earlier value: <strong>{keptLabel(plan.kept)}</strong>.
              </p>
            )}
            <p>
              {onlyEnv && env
                ? `Only ${envGroupName(env)} rolls.`
                : `It's a service setting, so every environment ${service} runs in rolls again${env ? `, starting with ${envGroupName(env)}` : ""}.`}
            </p>
          </div>
        )
      }
      pending={pending}
      onConfirm={() => void onConfirm()}
      onCancel={() => setConfirm(false)}
    />
  );

  return {
    // A revert is on offer: the rollout is failing and kuso can take the
    // change that started it back.
    available: !!plan && plan.steps.length > 0 && !plan.kept.includes(plan.change),
    loaded,
    toDefault,
    change: plan?.change,
    // The change is a variable whose earlier value isn't stored.
    varsToFix: plan && isVarChange(plan.change) && plan.kept.includes(plan.change) ? changeLabel : undefined,
    changeLabel,
    reverting,
    pending,
    request: () => setConfirm(true),
    dialog,
  };
}

async function runStep(project: string, service: string, step: RevertStep): Promise<void> {
  switch (step.kind) {
    case "undo-vars":
      await undoRevision(project, step.change.id);
      return;
    case "replay":
      await revertRevision(project, step.target.id);
      return;
    case "default":
      await patchService(project, service, step.patch);
      return;
    default: {
      const _exhaustive: never = step;
      return _exhaustive;
    }
  }
}

function labelOf(plan: RevertPlan): string {
  return isVarChange(plan.change) ? variableLabel(plan.variables) : describeChange(plan.change);
}

function keptLabel(kept: readonly Revision[]): string {
  const vars = kept.filter(isVarChange);
  return [...(vars.length > 0 ? [variableLabel(vars)] : []), ...kept.filter((r) => !isVarChange(r)).map(describeChange)].join(", ");
}

function describeStep(step: RevertStep, plan: RevertPlan) {
  switch (step.kind) {
    case "undo-vars": {
      const mine = plan.variables.filter((r) => r.kind === step.change.kind);
      return (
        <>
          <strong>{variableLabel(mine)}</strong> back to the earlier {mine.length === 1 ? "value" : "values"}
          {step.change.kind === "environment" ? " in this environment" : ""}
        </>
      );
    }
    case "replay":
      return (
        <>
          <strong>{describeChange(step.change)}</strong> back to its value from {relativeTime(step.target.createdAt)}. Newer changes to other settings stay
        </>
      );
    case "default":
      return (
        <>
          <strong>{describeChange(step.change)}</strong> taken back: {step.label}
        </>
      );
    default: {
      const _exhaustive: never = step;
      return _exhaustive;
    }
  }
}

function describeChange(rev: Revision): string {
  const v = describeRevision(rev);
  const s = rev.snapshot as { patch?: Record<string, unknown> } | null;
  if (s?.patch && "healthcheck" in s.patch) return "the health check change";
  if (s?.patch && "image" in s.patch) return "the image change";
  return v.label.toLowerCase();
}
