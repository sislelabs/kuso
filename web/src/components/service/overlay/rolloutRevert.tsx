"use client";

import { useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { toastError } from "@/lib/errors";
import { envGroupName } from "@/lib/env-group";
import { ConfirmDialog } from "@/components/shared/ConfirmDialog";
import { snapshotRollout, trackRollout } from "@/features/projects/rolloutToast";
import {
  applyServingRevert,
  changeSubject,
  clearReverting,
  describeServingChange,
  markReverting,
  servingChangeLabel,
  useReverting,
  useServingRevert,
  withoutRegistry,
} from "@/features/revisions";
import type { KusoEnvironment } from "@/types/projects";

// useRolloutRevert is the one "undo what broke the rollout" action, shared
// by the failing-rollout card and the header (and so the phone's action
// bar). The server says what the version still serving runs and puts exactly
// that back; it reads as done only once that version serves again.
export function useRolloutRevert(project: string, service: string, env: KusoEnvironment | undefined) {
  const failing = env?.status?.state === "rollout_failing";
  const group = env ? envGroupName(env) : undefined;
  const preview = useServingRevert(project, service, failing ? group : undefined);
  const qc = useQueryClient();
  const reverting = useReverting(project, service, failing);
  const [confirm, setConfirm] = useState(false);
  const [pending, setPending] = useState(false);
  const plan = failing ? preview.data : undefined;
  const changeLabel = plan ? servingChangeLabel(plan.changes) : "";

  const onConfirm = async () => {
    if (!plan?.token || !group) return;
    setPending(true);
    const snap = await snapshotRollout(project, service, group);
    try {
      await applyServingRevert(project, service, group, plan.token);
      markReverting(project, service);
      trackRollout(snap, {
        label: service,
        qc,
        until: "settled",
        rollingText: `Reverting ${service}…`,
        doneText: `Reverted ${service}`,
        doneDescription: "Every pod runs the config that was serving.",
        failedText: `${service} still fails after the revert`,
        onSettled: () => clearReverting(project, service),
      });
      setConfirm(false);
    } catch (e) {
      clearReverting(project, service);
      toastError(e, "Revert failed");
      void preview.refetch();
    } finally {
      void qc.invalidateQueries({ queryKey: ["projects", project] });
      setPending(false);
    }
  };

  const dialog = (
    <ConfirmDialog
      open={confirm}
      title="Revert to what is serving?"
      destructive={false}
      confirmLabel="Revert"
      body={
        plan && (
          <div className="space-y-2">
            <p>
              Goes back to exactly what the version still serving runs
              {plan.servingImage ? (
                <>
                  {" "}
                  (<span className="break-all font-mono">{withoutRegistry(plan.servingImage)}</span>)
                </>
              ) : null}
              :
            </p>
            <ul className="list-disc space-y-1 pl-4">
              {plan.changes.map((c) => (
                <li key={`${c.field}/${c.name ?? ""}`}>
                  <strong>{changeSubject(c)}</strong> {describeServingChange(c)}
                  {c.scope === "environment" && plan.otherEnvironments.length > 0 ? ` (only ${plan.environment})` : ""}
                </li>
              ))}
            </ul>
            {plan.kept.length > 0 && <p>Stays as it is now: {plan.kept.join("; ")}.</p>}
            <p>
              {plan.otherEnvironments.length === 0
                ? `Only ${plan.environment} rolls.`
                : `These are settings of the service, so ${plan.otherEnvironments.join(", ")} also ${plan.otherEnvironments.length === 1 ? "rolls" : "roll"}.`}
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
    available: !!plan?.available,
    // Other environments change too, so access to this one isn't enough.
    serviceWide: (plan?.otherEnvironments.length ?? 0) > 0,
    // Why there is nothing to revert to, once the server answered.
    reason: plan && !plan.available ? plan.reason : undefined,
    changeLabel,
    reverting,
    pending,
    request: () => setConfirm(true),
    dialog,
  };
}
