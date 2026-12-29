"use client";

import { useMemo, useRef, useState, type ReactNode } from "react";
import { useQueries, useQueryClient } from "@tanstack/react-query";
import { toast } from "sonner";
import { AlertTriangle, Check, CircleAlert, Loader2, RotateCw, X } from "lucide-react";
import { Labeled } from "@/components/ui/labeled";
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { cn } from "@/lib/utils";
import { serviceBlast, volumesBlast } from "@/lib/blast-radius";
import { stopsFirst } from "@/lib/rollout-gap";
import { getService, getServiceEnv, listBuilds } from "@/features/services/api";
import { buildsQueryKey, serviceEnvQueryKey, serviceQueryKey } from "@/features/services/hooks";
import { buildTriggerMessage } from "@/features/services/buildTrigger";
import {
  clearApplied,
  clearRequested,
  discardLostField,
  fingerprint,
  lostNames,
  getStagedState,
  markSending,
  setStagedErrors,
  stageEnv,
  stageSettings,
  useStagedProject,
  type StagedService,
} from "@/features/staged";
import { buildServicePatch, type StoredSettings } from "@/components/service/overlay/settings/buildServicePatch";
import type { KusoEnvVar, KusoService } from "@/types/projects";
import { useAddons, useProject } from "@/features/projects";
import { addonShortByConnSecret, envScopesOf } from "@/components/service/envVarTransforms";
import { snapshotRollout, trackRollout } from "@/features/projects/rolloutToast";
import { refIssue } from "@/components/service/envvars/refIssue";
import { useRefNames } from "@/components/service/envvars/refCatalog";
import { applyStagedService, refreshServiceQueries } from "./applyStaged";
import { currentOf, envConflicts, envSeenOf, liveEnv, massRemoval, massRemovalText } from "./liveEnv";
import {
  healthcheckCheck,
  isSourcePatchField,
  overlaySettings,
  patchFieldDiff,
  planService,
  rolloutImpact,
  type HealthcheckCheck,
  type ServicePlan,
} from "./plan";

const GONE_NOTE = "Already removed: it isn't set any more.";
const LOST_NOTE = "Needs its value again: secrets aren't kept across a reload.";

type Phase = "idle" | "applying" | "done" | "requested" | "failed";

const PATCH_LABEL: Record<string, string> = {
  port: "Port",
  internal: "Visibility",
  requestLimits: "Request limits",
  scale: "Autoscaling",
  sleep: "Sleep",
  resources: "CPU and memory",
  runtime: "Runtime",
  dockerfile: "Dockerfile",
  watchPaths: "Watch paths",
  image: "Image",
  repo: "Repository",
  placement: "Placement",
  volumes: "Volumes",
  previews: "PR previews",
  waitForCI: "Wait for CI",
  healthcheck: "Health check",
  uptime: "Uptime check",
  release: "Release command",
  securityContext: "Security",
  privateEgress: "Private egress",
  platformApiEgress: "kuso API access",
  snapshotBeforeDeploy: "Snapshot before deploy",
  command: "Start command",
  stopGraceSeconds: "Time to finish",
  privateSubmodules: "Private submodules",
  buildArgs: "Build args",
  publicEnv: "Public env",
  static: "Static build",
  buildpacks: "Buildpacks",
};

function show(value: string | null | undefined, sensitive: boolean): string {
  if (value === undefined) return "hidden";
  if (value === null) return "";
  if (value === "") return '""';
  // A reference names the source, never the secret behind it.
  if (/^\$\{\{[^}]*\}\}$/.test(value.trim())) return value.trim();
  return sensitive ? fingerprint(value) : value;
}

function stagedAgainst(before: string | null | undefined, sensitive: boolean): string {
  return before === null ? "It wasn't set when you staged this." : `It was ${show(before, sensitive)} when you staged this.`;
}

// Form fields whose edit produces `patchKey`, so a per-row discard drops
// exactly what made that row.
function fieldsBehind(
  plan: ServicePlan,
  stored: StoredSettings,
  staged: StagedService,
  patchKey: string,
): string[] {
  const fields = staged.settings?.fields ?? {};
  const full = JSON.stringify(plan.patch?.[patchKey as keyof typeof plan.patch]);
  return Object.keys(fields).filter((f) => {
    const rest = { ...fields };
    delete rest[f];
    const res = buildServicePatch(overlaySettings(plan.baseline, rest), plan.baseline, stored);
    if ("error" in res) return true;
    return JSON.stringify(res.body[patchKey as keyof typeof res.body]) !== full;
  });
}

export function StagedReviewDialog({
  project,
  open,
  onOpenChange,
}: {
  project: string;
  open: boolean;
  onOpenChange: (open: boolean) => void;
}) {
  const staged = useStagedProject(project);
  const services = useMemo(() => Object.keys(staged ?? {}).sort(), [staged]);
  const svcQueries = useQueries({
    queries: services.map((s) => ({
      queryKey: serviceQueryKey(project, s),
      queryFn: () => getService(project, s),
      enabled: open,
      staleTime: 0,
    })),
  });
  const svcByName = new Map<string, KusoService | undefined>(services.map((s, i) => [s, svcQueries[i]?.data]));
  const buildQueries = useQueries({
    queries: services.map((s) => ({
      queryKey: buildsQueryKey(project, s),
      queryFn: () => listBuilds(project, s),
      enabled: open,
    })),
  });
  // The variables as they are now, revealed for a role that may see them.
  const envQueries = useQueries({
    queries: services.map((s) => ({
      queryKey: [...serviceEnvQueryKey(project, s), "review"] as const,
      queryFn: () => getServiceEnv(project, s, true),
      enabled: open && !!staged?.[s]?.env,
      staleTime: 0,
    })),
  });
  const addons = useAddons(open ? project : "");
  const proj = useProject(open ? project : "");
  const toLive = (vars: readonly KusoEnvVar[]) =>
    liveEnv(vars, project, addonShortByConnSecret(addons.data ?? [], project), envScopesOf(proj.data?.environments));
  const liveOf = (i: number) => {
    const vars = envQueries[i]?.data?.envVars;
    return !vars || addons.isPending || proj.isPending ? undefined : toLive(vars);
  };
  // Nothing has ever built: the first apply has to start the first build.
  const neverDeployed = (i: number) => {
    const builds = buildQueries[i]?.data;
    const svc = svcByName.get(services[i] ?? "");
    return !!builds && !!svc?.spec.repo?.url && !builds.some((b) => b.status?.toLowerCase() === "succeeded");
  };
  const [message, setMessage] = useState("");
  const noteRef = useRef<HTMLInputElement>(null);
  const [phase, setPhase] = useState<Record<string, Phase>>({});
  const [busy, setBusy] = useState(false);
  const [sequentialNote, setSequentialNote] = useState(false);
  const qc = useQueryClient();

  const plans = services.map((s, i) => ({
    service: s,
    staged: staged![s],
    plan: planService(svcByName.get(s), staged![s], { neverDeployed: neverDeployed(i) }),
    neverDeployed: neverDeployed(i),
    live: liveOf(i),
    unread: !!staged![s]?.env && envQueries[i]?.isError ? envQueries[i] : undefined,
    removal: massRemoval(staged![s]?.env, envQueries[i]?.data?.envVars),
  }));
  // Until the current values are read there is nothing to review; if they
  // can't be, the deploy goes out unchecked as it always did.
  const envLoading = plans.some((p, i) => !!p.staged.env && !p.live && !envQueries[i]?.isError);
  const settingsLoading = plans.some((p, i) => !!p.staged.settings && !!svcQueries[i]?.isPending);
  const anyRestart = plans.some((p) => p.plan.restarts);
  const anyBuild = plans.some((p) => p.plan.builds);
  const failingChecks = plans.filter((p) => healthcheckCheck(p.plan, p.staged)?.kind === "failed").map((p) => p.service);
  const refNames = useRefNames(project);
  const badRefs = plans.flatMap((p) => (p.staged.env?.set ?? []).filter((e) => refIssue(e.value, refNames)).map((e) => e.name));
  const lost = plans.flatMap((p) => lostNames(p.staged));
  const settingsBroken = plans.some((p) => p.plan.settingsError);
  const blocked = settingsBroken || lost.length > 0;
  // A failed health check test or an unresolved reference needs a second, explicit "Deploy anyway".
  const [riskAccepted, setRiskAccepted] = useState(false);
  const needsConfirm = (failingChecks.length > 0 || badRefs.length > 0) && !riskAccepted;
  // Losing most of a service's variables needs a tick of its own. It names
  // what was agreed to, so a set that grows afterwards asks again.
  const removals = plans.flatMap((p) => (p.removal ? [{ service: p.service, ...p.removal }] : []));
  const removalKey = removals.map((r) => `${r.service}:${r.removed}/${r.total}`).join(",");
  const [removalAccepted, setRemovalAccepted] = useState("");
  const removalOpen = removals.length > 0 && removalAccepted !== removalKey;
  const hasFailures = plans.some((p) => Object.keys(p.staged.errors ?? {}).length > 0);

  const deploy = async () => {
    setRiskAccepted(false);
    setRemovalAccepted("");
    setBusy(true);
    let ok = 0;
    let failed = 0;
    let notRolledOut = 0;
    let unanswered = 0;
    let requested: string | null = null;
    // Services go one at a time so a failure is attributed cleanly; each
    // service is a single request and a single rollout.
    for (const service of services) {
      const current = getStagedState()[project]?.[service];
      if (!current) continue;
      setPhase((p) => ({ ...p, [service]: "applying" }));
      const shown = plans.find((p) => p.service === service);
      const svcPlan = shown?.plan;
      const restarts = svcPlan?.restarts ?? true;
      const builds = svcPlan?.builds ?? false;
      // A build's rollout lands minutes later; the build row tracks it.
      const snap = restarts && !builds ? await snapshotRollout(project, service) : undefined;
      markSending(project, service, true);
      try {
        const out = await applyStagedService(project, service, current, message, {
          neverDeployed: neverDeployed(services.indexOf(service)),
          envSeen: shown?.live && envSeenOf(current.env, shown.live),
          settingsSeen: svcByName.get(service) && svcPlan?.baseline,
          toLive,
        });
        if (out.requested) {
          requested = out.requested.message;
          clearRequested(project, service, current);
          setPhase((p) => ({ ...p, [service]: "requested" }));
          continue;
        }
        if (out.sequential) setSequentialNote(true);
        // Refetch before un-staging so the editors re-seed from the new
        // deployed values instead of flashing the old ones.
        await refreshServiceQueries(qc, project, service);
        clearApplied(project, service, { sent: current, env: out.appliedEnv, settings: out.settingsApplied });
        if (out.build?.ok) {
          void qc.invalidateQueries({ queryKey: buildsQueryKey(project, service) });
          toast.success(buildTriggerMessage(out.build.result, `Build started for ${service}`, service));
        } else if (out.build) {
          toast.error(`${service}: settings applied, but the build didn't start`, {
            description: `${out.build.error}. Use Redeploy to build.`,
          });
        }
        const errCount = Object.keys(out.errors).length;
        setStagedErrors(project, service, errCount ? out.errors : undefined);
        if (errCount) {
          failed++;
          if (out.unanswered) unanswered++;
          if (Object.keys(out.errors).every((k) => k === "rollout")) notRolledOut++;
        } else {
          ok++;
          // "Deployed" waits for the new pods, not the request.
          if (snap) trackRollout(snap, { label: service, qc, ...(svcPlan ? { stopsFirst: stopsFirst(svcPlan.target.volumes) } : {}) });
        }
        setPhase((p) => ({ ...p, [service]: errCount ? "failed" : "done" }));
      } catch (e) {
        failed++;
        setStagedErrors(project, service, { request: e instanceof Error ? e.message : "Request failed" });
        setPhase((p) => ({ ...p, [service]: "failed" }));
      } finally {
        markSending(project, service, false);
      }
    }
    setBusy(false);
    if (requested) toast.success("Change requested — an admin will review it", { description: requested });
    if (failed === 0) {
      if (!requested && !anyRestart && !anyBuild) toast.success(`Applied changes to ${ok} ${ok === 1 ? "service" : "services"}. No restart needed.`);
      setMessage("");
      setPhase({});
      onOpenChange(false);
    } else if (notRolledOut === failed) {
      toast.error(`${failed} ${failed === 1 ? "service" : "services"} saved, but the rollout didn't start. Redeploy to apply.`);
    } else if (unanswered === failed) {
      toast.error(`The server didn't answer for ${failed} ${failed === 1 ? "service" : "services"}. Check what is still staged before deploying again.`);
    } else {
      toast.error(`${failed} ${failed === 1 ? "service" : "services"} had changes that didn't apply. They're still staged.`);
    }
  };

  const discardEnv = (service: string, name: string) => {
    const s = getStagedState()[project]?.[service];
    if (!s?.env) return;
    stageEnv(project, service, {
      set: s.env.set.filter((e) => e.name !== name),
      unset: s.env.unset.filter((u) => u.name !== name),
    });
  };
  const discardFields = (service: string, fields: string[]) => {
    const s = getStagedState()[project]?.[service];
    if (!s?.settings) return;
    const next = { ...s.settings.fields };
    for (const f of fields) delete next[f];
    stageSettings(project, service, { fields: next, base: s.settings.base });
  };

  const empty = services.length === 0;
  return (
    <Dialog
      open={open}
      onOpenChange={(o) => {
        if (busy) return;
        setRiskAccepted(false);
        setRemovalAccepted("");
        onOpenChange(o);
      }}
    >
      <DialogContent
        className="flex max-h-[min(88dvh,760px)] flex-col gap-0 p-0 sm:max-w-2xl"
        showCloseButton={!busy}
        // The first focusable control is a row's Discard, one Enter away
        // from losing a change.
        initialFocus={noteRef}
      >
        <DialogHeader className="border-b border-[var(--border-subtle)] px-5 py-4">
          <DialogTitle>Review staged changes</DialogTitle>
          <DialogDescription>
            Each service gets one deploy with everything below. Domains, environment-only variables and deleting
            whole resources aren&apos;t staged; those apply when you make them.
          </DialogDescription>
        </DialogHeader>
        <div className="min-h-0 flex-1 space-y-4 overflow-y-auto px-5 py-4">
          {empty && <p className="py-6 text-center text-[13px] text-[var(--text-secondary)]">Nothing staged.</p>}
          {plans.map(({ service, staged: st, plan, neverDeployed: fresh, live, unread }) => {
            const changedVars = live ? envConflicts(st.env, live) : [];
            const conflicts = plan.conflicts.length + changedVars.length;
            const loading = !svcByName.get(service);
            const impact = rolloutImpact(plan, fresh);
            const errors = st.errors ?? {};
            const ph = phase[service] ?? "idle";
            return (
              <section
                key={service}
                aria-label={`Changes to ${service}`}
                className="rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-secondary)]"
              >
                <header className="flex flex-wrap items-center gap-2 border-b border-[var(--border-subtle)] px-3 py-2">
                  <span className="font-mono text-[13px] font-medium text-[var(--text-primary)]">{service}</span>
                  {!loading && (
                    <span
                      className={cn(
                        "rounded-full border px-2 py-px text-xs",
                        plan.builds
                          ? "border-[var(--accent)]/40 text-[var(--text-primary)]"
                          : impact.rolls
                            ? "border-[var(--warning)]/40 text-[var(--text-primary)]"
                            : "border-[var(--border-subtle)] text-[var(--text-secondary)]",
                      )}
                    >
                      {impact.label}
                    </span>
                  )}
                  <span className="ml-auto inline-flex items-center gap-1.5 text-xs text-[var(--text-secondary)]" aria-live="polite">
                    {ph === "applying" && (
                      <>
                        <Loader2 className="h-3.5 w-3.5 animate-spin" /> Applying…
                      </>
                    )}
                    {ph === "done" && (
                      <>
                        <Check className="h-3.5 w-3.5 text-[var(--success)]" /> Applied
                      </>
                    )}
                    {ph === "requested" && (
                      <>
                        <Check className="h-3.5 w-3.5 text-[var(--success)]" /> Requested
                      </>
                    )}
                    {ph === "failed" && (
                      <>
                        <CircleAlert className="h-3.5 w-3.5 text-[var(--error)]" /> Partly failed
                      </>
                    )}
                  </span>
                </header>
                {conflicts > 0 && (
                  <p className="flex items-start gap-1.5 border-b border-[var(--border-subtle)] bg-[var(--warning-subtle)] px-3 py-2 text-xs text-[var(--text-primary)]">
                    <AlertTriangle className="mt-px h-3.5 w-3.5 shrink-0 text-[var(--warning)]" />
                    <span>
                      Someone changed{" "}
                      {[
                        ...changedVars,
                        ...(plan.conflicts.length ? [plan.conflicts.length === 1 ? "a setting you staged" : "settings you staged"] : []),
                      ].join(", ")}{" "}
                      since you staged {conflicts === 1 ? "it" : "them"}. Deploying overwrites their value.
                    </span>
                  </p>
                )}
                {unread && (
                  <p role="status" className="flex items-start gap-1.5 border-b border-[var(--border-subtle)] bg-[var(--warning-subtle)] px-3 py-2 text-xs text-[var(--text-primary)]">
                    <AlertTriangle className="mt-px h-3.5 w-3.5 shrink-0 text-[var(--warning)]" />
                    <span>
                      The variables&apos; current values couldn&apos;t be read. The old values below are from when you
                      staged, and someone may have changed them since.{" "}
                      <button type="button" onClick={() => void unread.refetch()} className="font-medium underline underline-offset-2">
                        Try again
                      </button>
                    </span>
                  </p>
                )}
                {(errors.request || errors.rollout) && (
                  <p role="alert" className="border-b border-[var(--border-subtle)] px-3 py-2 text-xs text-[var(--error)]">
                    {errors.request ?? errors.rollout}
                  </p>
                )}
                <ul className="divide-y divide-[var(--border-subtle)]">
                  {(st.env?.set ?? []).map((e) => {
                    const before = currentOf(live, e);
                    return (
                    <ItemRow
                      key={`set:${e.name}`}
                      label={e.name}
                      kind={before === null ? "Add variable" : "Change variable"}
                      before={before === null ? null : show(before, e.sensitive)}
                      note={
                        live && before === null && e.before !== null
                          ? "It was removed since you staged this. Deploying adds it back."
                          : changedVars.includes(e.name)
                            ? stagedAgainst(e.before, e.sensitive)
                            : undefined
                      }
                      after={e.lost ? "" : show(e.value, e.sensitive)}
                      error={
                        e.lost
                          ? LOST_NOTE
                          : (errors[`env:${e.name}`] ?? refIssue(e.value, refNames) ?? undefined)
                      }
                      onDiscard={busy ? undefined : () => discardEnv(service, e.name)}
                    />
                    );
                  })}
                  {(st.env?.unset ?? []).map((u) => {
                    const gone = !!live && !live.has(u.name);
                    return (
                    <ItemRow
                      key={`unset:${u.name}`}
                      label={u.name}
                      kind="Remove variable"
                      before={gone ? null : show(currentOf(live, u), u.sensitive)}
                      note={gone ? GONE_NOTE : changedVars.includes(u.name) ? stagedAgainst(u.before, u.sensitive) : undefined}
                      after={null}
                      error={errors[`env:${u.name}`]}
                      onDiscard={busy ? undefined : () => discardEnv(service, u.name)}
                    />
                    );
                  })}
                  {(st.settings?.lost ?? []).map((f) => (
                    <ItemRow
                      key={`lost:${f}`}
                      label={f === "repoToken" ? "Repository token" : (PATCH_LABEL[f] ?? f)}
                      kind="Setting"
                      before={null}
                      after=""
                      error={LOST_NOTE}
                      onDiscard={busy ? undefined : () => discardLostField(project, service, f)}
                    />
                  ))}
                  {plan.settingsError && (
                    <li className="px-3 py-2 text-xs text-[var(--error)]">
                      Settings can&apos;t be applied: {plan.settingsError}
                    </li>
                  )}
                  {loading && st.settings && (
                    <li className="px-3 py-2 text-xs text-[var(--text-secondary)]">Loading settings diff…</li>
                  )}
                  {!loading &&
                    plan.patchFields.map((f) => {
                      const [before, after] = patchFieldDiff(plan, f);
                      const check = f === "healthcheck" ? healthcheckCheck(plan, st) : undefined;
                      return (
                        <ItemRow
                          key={`patch:${f}`}
                          label={PATCH_LABEL[f] ?? f}
                          kind="Setting"
                          before={before}
                          after={after}
                          note={
                            plan.builds && isSourcePatchField(f)
                              ? "Applying starts a build from it; the running pods change when that build deploys."
                              : (f === "volumes" ? volumesBlast(plan.baseline.volumes, plan.target.volumes) : serviceBlast(f, stopsFirst(plan.target.volumes)))?.message
                          }
                          check={check && <HealthcheckCheckLine check={check} />}
                          error={errors.settings}
                          onDiscard={busy ? undefined : () => discardFields(service, fieldsBehind(plan, svcByName.get(service)?.spec ?? {}, st, f))}
                        />
                      );
                    })}
                  {!loading && st.settings && !plan.settingsError && plan.patchFields.length === 0 && (
                    <li className="px-3 py-2 text-xs text-[var(--text-secondary)]">
                      The staged settings match what&apos;s deployed; deploying just clears them.
                    </li>
                  )}
                </ul>
              </section>
            );
          })}
          {sequentialNote && (
            <p className="text-xs text-[var(--text-secondary)]">
              This server doesn&apos;t batch changes yet, so they went one at a time and the service may have restarted more
              than once.
            </p>
          )}
        </div>
        {blocked && !busy && (
          <p role="alert" className="border-t border-[var(--border-subtle)] px-5 py-2 text-xs text-[var(--error)]">
            {lost.length > 0
              ? `${lost.join(", ")} ${lost.length === 1 ? "needs its value" : "need their values"} again: secrets aren't kept across a reload. Type ${lost.length === 1 ? "it" : "them"} in again, or discard ${lost.length === 1 ? "it" : "them"}.`
              : "Fix or discard the settings marked above before deploying."}
          </p>
        )}
        {removals.length > 0 && !busy && (
          <div className="space-y-2 border-t border-[var(--border-subtle)] bg-[var(--error-subtle)] px-5 py-2.5 text-xs text-[var(--text-primary)]">
            <p role="alert" className="flex items-start gap-2">
              <CircleAlert className="mt-px h-3.5 w-3.5 shrink-0 text-[var(--error)]" aria-hidden />
              <span>
                This removes {removals.map((r) => `${massRemovalText(r)} from ${r.service}`).join(", and ")}. The new version
                starts without {removals.length === 1 && removals[0].removed === 1 ? "it" : "them"}, and kuso doesn&apos;t keep a copy of removed secrets.
              </span>
            </p>
            <label className="flex items-center gap-2 pl-[1.375rem] font-medium">
              <input
                type="checkbox"
                checked={!removalOpen}
                onChange={(e) => setRemovalAccepted(e.target.checked ? removalKey : "")}
              />
              Yes, remove {removals.length === 1 && removals[0].removed === 1 ? "it" : "them"}
            </label>
          </div>
        )}
        {failingChecks.length > 0 && !blocked && !busy && (
          <div className="flex items-start gap-2 border-t border-[var(--border-subtle)] bg-[var(--error-subtle)] px-5 py-2.5 text-xs text-[var(--text-primary)]">
            <CircleAlert className="mt-px h-3.5 w-3.5 shrink-0 text-[var(--error)]" aria-hidden />
            <p>
              The health check path failed its last test on {failingChecks.join(", ")}. The new version won&apos;t become
              ready and the rollout stalls: the previous version keeps serving, or, for a service with a disk of its
              own, nothing does. Settings apply to every
              environment of the service at once; there&apos;s no staging-only deploy for them.
            </p>
          </div>
        )}
        <footer className="flex flex-col gap-2 border-t border-[var(--border-subtle)] px-5 py-3 sm:flex-row sm:items-end">
          <Labeled label="Note for the audit log" optional className="flex-1">
            <Input
              ref={noteRef}
              value={message}
              onChange={(e) => setMessage(e.target.value)}
              placeholder="Why this change"
              maxLength={200}
              className="h-8 text-[13px]"
              disabled={busy}
            />
          </Labeled>
          <div className="flex justify-end gap-2">
            <Button
              variant="ghost"
              size="sm"
              onClick={() => {
                setRiskAccepted(false);
                setRemovalAccepted("");
                onOpenChange(false);
              }}
              disabled={busy}
            >
              Cancel
            </Button>
            <Button
              size="sm"
              variant={needsConfirm || riskAccepted ? "destructive" : "default"}
              onClick={() => (needsConfirm ? setRiskAccepted(true) : void deploy())}
              disabled={busy || empty || blocked || envLoading || settingsLoading || removalOpen}
            >
              {busy ? (
                <>
                  <Loader2 className="animate-spin" /> Applying…
                </>
              ) : needsConfirm ? (
                failingChecks.length > 0 ? "Deploy despite failed test…" : "Deploy with unresolved reference…"
              ) : riskAccepted ? (
                "Deploy anyway"
              ) : hasFailures ? (
                <>
                  <RotateCw /> Retry
                </>
              ) : anyBuild ? (
                "Apply & build"
              ) : anyRestart ? (
                "Deploy changes"
              ) : (
                "Apply changes"
              )}
            </Button>
          </div>
        </footer>
      </DialogContent>
    </Dialog>
  );
}

function ItemRow({
  label,
  kind,
  before,
  after,
  note,
  check,
  error,
  onDiscard,
}: {
  label: string;
  kind: string;
  before: string | null;
  after: string | null;
  note?: string;
  check?: ReactNode;
  error?: string;
  onDiscard?: () => void;
}) {
  return (
    <li className="flex items-start gap-2 px-3 py-2">
      <div className="min-w-0 flex-1">
        <div className="flex flex-wrap items-baseline gap-x-2">
          <span className="font-mono text-xs text-[var(--text-primary)]">{label}</span>
          <span className="text-xs text-[var(--text-tertiary)]">{kind}</span>
        </div>
        <div className="mt-0.5 flex min-w-0 flex-wrap items-center gap-x-2 font-mono text-xs">
          {before !== null && (
            <span className="min-w-0 break-all text-[var(--text-secondary)] line-through decoration-[var(--text-tertiary)]">
              {before || "(empty)"}
            </span>
          )}
          {before !== null && after !== null && <span className="text-[var(--text-tertiary)]">→</span>}
          {after !== null && error !== LOST_NOTE && (
            <span className="min-w-0 break-all text-[var(--text-primary)]">{after || "(empty)"}</span>
          )}
        </div>
        {note && <p className="mt-1 text-xs text-[var(--text-secondary)]">{note}</p>}
        {check}
        {error && (
          <p role="alert" className="mt-1 text-xs text-[var(--error)]">
            {error}
          </p>
        )}
      </div>
      {onDiscard && (
        <Button variant="ghost" size="icon-xs" onClick={onDiscard} aria-label={`Discard ${label}`} title="Discard">
          <X />
        </Button>
      )}
    </li>
  );
}

function HealthcheckCheckLine({ check }: { check: HealthcheckCheck }) {
  if (check.kind === "untested") {
    return (
      <p className="mt-1 text-xs text-[var(--text-secondary)]">
        Not tested. Use Test path in the Health check card to check <span className="font-mono">{check.path}</span>{" "}
        answers before deploying.
      </p>
    );
  }
  const failed = check.kind === "failed";
  return (
    <p className={cn("mt-1 inline-flex items-start gap-1.5 text-xs", failed ? "text-[var(--error)]" : "text-[var(--text-secondary)]")}>
      {failed ? (
        <CircleAlert className="mt-px h-3.5 w-3.5 shrink-0" aria-hidden />
      ) : (
        <Check className="mt-px h-3.5 w-3.5 shrink-0 text-[var(--success)]" aria-hidden />
      )}
      <span>
        Last test of <span className="font-mono">{check.path}</span>: {check.summary}
        {failed ? ". An app answering like this never becomes ready." : "."}
      </span>
    </p>
  );
}
