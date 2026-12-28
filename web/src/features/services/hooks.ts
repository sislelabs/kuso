"use client";

import { useEffect, useRef } from "react";
import { useMutation, useQueries, useQuery, useQueryClient } from "@tanstack/react-query";
import { IDLE_POLL_MS, projectSlowPollMs } from "@/lib/polling";
import {
  addEnvDomain,
  type EnvDomainBody,
  clearEnvPassword,
  getEnvAccess,
  clearEnvIPAllowList,
  setEnvIPAllowList,
  setEnvMaintenance,
  setEnvPassword,
  cancelRun,
  createRun,
  deleteRun,
  deployEnvImage,
  promoteImage,
  getRun,
  deleteService,
  getDetectedEnv,
  getDrift,
  getService,
  getServiceEnvFor,
  getServiceEnvOverrides,
  setEnvScopedVar,
  unsetEnvScopedVar,
  listBuilds,
  listRuns,
  listServiceBranches,
  listServiceCrons,
  listCronRuns,
  runCronNow,
  getCronRunLogs,
  getCronSource,
  listStorageClasses,
  patchService,
  removeEnvDomain,
  restartService,
  runPhase,
  startService,
  stopService,
  triggerBuild,
  wakeService,
  type CreateRunRequest,
  type PatchServiceBody,
  type EnvMaintenance,
} from "./api";
import { envsQueryKey, invalidateProjectDescribe } from "@/features/projects/hooks";
import { serviceFromDescribe, serviceSeed } from "@/features/projects/describeSeed";
import { Perms, useCanOnProject } from "@/features/auth";
import { resourceGroup } from "@/lib/env-group";

// selfHandledErrors marks a mutation whose call sites handle their own
// errors (mutateAsync + try/catch, or a per-call onError). The global
// MutationCache.onError toast (query-client.tsx) skips these so the
// user doesn't get two toasts for one failure.
const selfHandledErrors = { skipGlobalErrorToast: true } as const;

export const serviceQueryKey = (project: string, service: string) =>
  ["projects", project, "services", service] as const;
export const serviceEnvQueryKey = (project: string, service: string) =>
  ["projects", project, "services", service, "env"] as const;
export const buildsQueryKey = (project: string, service: string) =>
  ["projects", project, "services", service, "builds"] as const;
// useCanChangeService: may the caller change the service's own settings? An
// env-group copy's are its environment's; any other service's are production's.
export function useCanChangeService(project: string, service: string, perm: string = Perms.ServicesWrite): boolean {
  const svc = useService(project, service).data;
  return useCanOnProject(project, perm, svc && resourceGroup(svc.metadata.labels));
}

export function useService(project: string, service: string) {
  const qc = useQueryClient();
  return useQuery({
    queryKey: serviceQueryKey(project, service),
    queryFn: () => serviceFromDescribe(qc, project, service, () => getService(project, service)),
    enabled: !!project && !!service,
    ...serviceSeed(qc, project, service),
  });
}

// The list as one environment reads it; see getServiceEnvFor. reveal asks for
// plaintext, which the server only gives to callers with secrets:read, and
// is part of the key so a masked view is never served a revealed one.
export function useServiceEnvFor(project: string, service: string, env: string, reveal = true) {
  return useQuery({
    queryKey: [...serviceEnvQueryKey(project, service), "effective", env, reveal] as const,
    queryFn: () => getServiceEnvFor(project, service, env, reveal),
    enabled: !!project && !!service && !!env,
  });
}

// The variable names and sources of several services, without values.
export function useServiceVarSources(project: string, services: readonly string[], env: string, enabled: boolean) {
  return useQueries({
    queries: services.map((service) => ({
      queryKey: [...serviceEnvQueryKey(project, service), "effective", env, false] as const,
      queryFn: () => getServiceEnvFor(project, service, env, false),
      enabled: enabled && !!project && !!env,
      meta: { skipGlobalErrorToast: true },
    })),
  });
}

// Keyed under serviceEnvQueryKey so the editor's post-save invalidation
// refreshes it too.
export function useServiceEnvOverrides(project: string, service: string, env: string) {
  return useQuery({
    queryKey: [...serviceEnvQueryKey(project, service), "overrides", env] as const,
    queryFn: () => getServiceEnvOverrides(project, service, env),
    enabled: !!project && !!service && !!env,
  });
}

function useEnvScopedVarMutation<T extends { name: string }>(project: string, service: string, run: (v: T) => Promise<void>) {
  const qc = useQueryClient();
  return useMutation({
    meta: selfHandledErrors,
    mutationFn: run,
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: serviceEnvQueryKey(project, service) });
      qc.invalidateQueries({ queryKey: ["projects", project] });
    },
  });
}

export function useSetEnvScopedVar(project: string, service: string, env: string) {
  return useEnvScopedVarMutation(project, service, (v: { name: string; value: string }) =>
    setEnvScopedVar(project, service, env, v.name, v.value),
  );
}

export function useUnsetEnvScopedVar(project: string, service: string, env: string) {
  return useEnvScopedVarMutation(project, service, (v: { name: string }) => unsetEnvScopedVar(project, service, env, v.name));
}

// useDetectedEnv polls the build-time + crash-time env-var detection
// surface every 30s — runtime crash hints land on flushInterval (1s)
// in the shipper but the UI doesn't need sub-second refresh, the
// banner just has to appear within "minute or so" of a crash for the
// user to make the connection.
// useDrift polls the spec-vs-running drift report: fast while the report
// or the project shows a rollout in flight, slow otherwise. A save
// invalidates it, so the rolling-out indicator still shows at once.
export function useDrift(project: string, service: string, env: string) {
  const qc = useQueryClient();
  return useQuery({
    queryKey: ["projects", project, "services", service, "drift", env] as const,
    queryFn: () => getDrift(project, service, env),
    enabled: !!project && !!service,
    refetchInterval: (q) => {
      const d = q.state.data;
      return projectSlowPollMs(qc, project, !!d && (d.rolloutPending || d.specPending.length > 0 || d.podsStale.length > 0));
    },
    refetchIntervalInBackground: false,
    staleTime: 5_000,
  });
}

export function useDetectedEnv(project: string, service: string) {
  return useQuery({
    queryKey: ["projects", project, "services", service, "env", "detected"] as const,
    queryFn: () => getDetectedEnv(project, service),
    enabled: !!project && !!service,
    refetchInterval: 30_000,
    refetchIntervalInBackground: false,
    staleTime: 15_000,
  });
}

export function useBuilds(project: string, service: string) {
  const qc = useQueryClient();
  const buildsQ = useQuery({
    queryKey: buildsQueryKey(project, service),
    queryFn: () => listBuilds(project, service),
    enabled: !!project && !!service,
    // 3s while the newest build is in flight so chip transitions catch
    // up fast; slow when everything is settled. A build started here
    // invalidates this list, so the slow poll only has to notice builds
    // started elsewhere (a git push).
    refetchInterval: (q) => {
      const list = q.state.data ?? [];
      const newest = list[0];
      const s = (newest?.status ?? "").toLowerCase();
      if (s === "pending" || s === "running" || s === "queued") return 3_000;
      return IDLE_POLL_MS;
    },
    refetchIntervalInBackground: false,
  });
  // When the latest build flips to "succeeded", invalidate envs +
  // drift right away so ACTIVE/SUPERSEDED chips flip without waiting
  // for the next 10s envs poll. We dedupe by (project, service,
  // newest-id+status) — only fire when *that pair* changes.
  const lastSeenRef = useRef<{ scope: string; key: string }>({ scope: "", key: "" });
  useEffect(() => {
    const list = buildsQ.data ?? [];
    if (list.length === 0) return;
    const newest = list[0];
    const scope = `${project}/${service}`;
    const key = `${newest.id}:${(newest.status ?? "").toLowerCase()}`;
    const prev = lastSeenRef.current;
    if (prev.scope === scope && prev.key === key) return;
    lastSeenRef.current = { scope, key };
    // Only invalidate on a transition INTO succeeded within the same
    // service — first mount and switching services aren't transitions.
    if (prev.scope === scope && prev.key && (newest.status ?? "").toLowerCase() === "succeeded") {
      qc.invalidateQueries({ queryKey: ["projects", project, "envs"] });
      invalidateProjectDescribe(qc, project);
      qc.invalidateQueries({ queryKey: ["projects", project, "services", service, "drift"] });
    }
  }, [buildsQ.data, project, service, qc]);
  return buildsQ;
}

// env "" means every environment.
export const errorsQueryKey = (project: string, service: string, since: string, env = "") =>
  ["projects", project, "services", service, "errors", since, env] as const;

export const projectErrorSummaryQueryKey = (project: string, since: string) =>
  ["projects", project, "errors", "summary", since] as const;

export function useTriggerBuild(project: string, service: string) {
  const qc = useQueryClient();
  return useMutation({
    meta: selfHandledErrors,
    mutationFn: (body: { branch?: string; ref?: string } = {}) =>
      triggerBuild(project, service, body),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: buildsQueryKey(project, service) });
    },
  });
}

export function useWakeService(project: string, service: string) {
  const qc = useQueryClient();
  return useMutation({
    meta: selfHandledErrors,
    // env: the env CR name or group to wake; undefined = production.
    mutationFn: (env?: string) => wakeService(project, service, env),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["projects", project, "envs"] });
      invalidateProjectDescribe(qc, project);
    },
  });
}

// env is the env-group name (production / staging / preview-pr-N).
export function useRestartService(project: string, service: string) {
  const qc = useQueryClient();
  return useMutation({
    meta: selfHandledErrors,
    mutationFn: (env: string) => restartService(project, service, env),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["projects", project, "services", service, "drift"] });
      qc.invalidateQueries({ queryKey: serviceQueryKey(project, service) });
      qc.invalidateQueries({ queryKey: ["projects", project, "envs"] });
      invalidateProjectDescribe(qc, project);
    },
  });
}

// useStopService / useStartService toggle the service's hard-stop
// flag (spec.stopped). On success we invalidate the service query
// (so the overlay header re-reads spec.stopped), the project envs
// list (so the canvas node repaints its replica/stopped state), and
// the project rollup (status counts). Mirrors useWakeService's
// invalidation, widened to also refresh the service spec.
export function useStopService(project: string, service: string) {
  const qc = useQueryClient();
  return useMutation({
    meta: selfHandledErrors,
    mutationFn: () => stopService(project, service),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: serviceQueryKey(project, service) });
      qc.invalidateQueries({ queryKey: ["projects", project, "envs"] });
      qc.invalidateQueries({ queryKey: ["projects", project] });
    },
  });
}

export function useStartService(project: string, service: string) {
  const qc = useQueryClient();
  return useMutation({
    meta: selfHandledErrors,
    mutationFn: () => startService(project, service),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: serviceQueryKey(project, service) });
      qc.invalidateQueries({ queryKey: ["projects", project, "envs"] });
      qc.invalidateQueries({ queryKey: ["projects", project] });
    },
  });
}

// useServiceBranches lists the repo's branches for the Branch picker. Off
// until `enabled` (the field is focused) so opening settings doesn't mint
// a GitHub token; an older server's 404 just leaves the field free text.
export function useServiceBranches(project: string, service: string, enabled: boolean) {
  return useQuery({
    queryKey: ["projects", project, "services", service, "branches"] as const,
    queryFn: () => listServiceBranches(project, service),
    enabled: enabled && !!project && !!service,
    staleTime: 5 * 60_000,
    retry: false,
    meta: { skipGlobalErrorToast: true },
  });
}

export function usePatchService(project: string, service: string) {
  const qc = useQueryClient();
  return useMutation({
    meta: selfHandledErrors,
    mutationFn: (body: PatchServiceBody) => patchService(project, service, body),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: serviceQueryKey(project, service) });
      qc.invalidateQueries({ queryKey: ["projects", project] });
    },
  });
}

// useDeployImage points the service at another image. `force` deploys one
// the registry says it doesn't have, after the form said so.
export function useDeployImage(project: string, service: string) {
  const qc = useQueryClient();
  return useMutation({
    meta: selfHandledErrors,
    // With env, only that environment takes the image.
    mutationFn: async ({ repository, tag, force, env }: { repository: string; tag: string; force: boolean; env?: string }): Promise<void> => {
      if (env) await deployEnvImage(project, service, env, { repository, tag, skipImageCheck: force });
      else await patchService(project, service, { image: { repository, tag } }, { skipImageCheck: force });
    },
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: serviceQueryKey(project, service) });
      qc.invalidateQueries({ queryKey: ["projects", project] });
    },
  });
}

export function usePromoteImage(project: string, service: string) {
  const qc = useQueryClient();
  return useMutation({
    meta: selfHandledErrors,
    mutationFn: (body: { from: string; to?: string; force?: boolean }) => promoteImage(project, service, body),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: serviceQueryKey(project, service) });
      qc.invalidateQueries({ queryKey: ["projects", project] });
    },
  });
}

export function useDeleteService(project: string, service: string) {
  const qc = useQueryClient();
  return useMutation({
    meta: selfHandledErrors,
    mutationFn: (opts: { withEnvironments: boolean }) => deleteService(project, service, opts),
    onSuccess: () => {
      // Cascade: project detail (rolls services + envs into one shape)
      // and the bare services list both need a refetch. Easiest: nuke
      // anything keyed under this project.
      qc.invalidateQueries({ queryKey: ["projects", project] });
    },
  });
}

// ----- KusoRun hooks ------------------------------------------------------

export const runsQueryKey = (project: string, service: string) =>
  ["projects", project, "services", service, "runs"] as const;

// Cron-tab visibility in ServiceOverlay needs to know whether the
// service has at least one cron. The CronsPanel already runs the same
// listServiceCrons query under the exact key we use below — sharing
// the key means the overlay shell hits the same cache the panel
// populates, so opening Crons twice doesn't double-fetch.
export const cronsQueryKey = (project: string, service: string) =>
  ["projects", project, "services", service, "crons"] as const;

// A cron's status pill reads status.lastRun from the list, so the list is
// polled while any last run is still going; otherwise it falls back to idle.
export function cronListRefetchInterval<T extends number | false>(
  crons: readonly { status?: { lastRun?: { phase: string } } }[] | undefined,
  idle: T,
): T | 3_000 {
  return crons?.some((c) => c.status?.lastRun?.phase === "Running") ? 3_000 : idle;
}

export function useServiceCrons(project: string, service: string) {
  return useQuery({
    queryKey: cronsQueryKey(project, service),
    queryFn: () => listServiceCrons(project, service),
    enabled: !!project && !!service,
    staleTime: 30_000,
    refetchInterval: (q) => cronListRefetchInterval(q.state.data, false),
    refetchIntervalInBackground: false,
  });
}

// useCronSource fetches lazily (enabled once the row is expanded). The
// key carries the image tag so a redeploy refetches the new commit's file.
export const cronRunsQueryKey = (project: string, path: string) => ["projects", project, "cron-runs", path] as const;

export function useCronRuns(project: string, path: string) {
  return useQuery({
    queryKey: cronRunsQueryKey(project, path),
    queryFn: () => listCronRuns(path),
    enabled: !!project && !!path,
    refetchInterval: (q) => (q.state.data?.some((r) => r.phase === "Running") ? 3_000 : 15_000),
    refetchIntervalInBackground: false,
  });
}

export function useCronRunLogs(project: string, path: string, run: string, running: boolean) {
  return useQuery({
    // running is in the key: the lines a finished run left are fetched once
    // more, not read from the last poll taken while it was still starting.
    queryKey: [...cronRunsQueryKey(project, path), run, "logs", running] as const,
    queryFn: () => getCronRunLogs(path, run),
    refetchInterval: running ? 3_000 : false,
  });
}

export function useRunCronNow(project: string, path: string) {
  const qc = useQueryClient();
  return useMutation({
    meta: selfHandledErrors,
    mutationFn: () => runCronNow(path),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: cronRunsQueryKey(project, path) });
      qc.invalidateQueries({ queryKey: ["projects", project, "crons"] });
      qc.invalidateQueries({ queryKey: ["projects", project, "services"] });
    },
  });
}

export function useCronSource(project: string, service: string, name: string, imageTag: string, enabled: boolean) {
  return useQuery({
    queryKey: [...cronsQueryKey(project, service), name, "source", imageTag] as const,
    queryFn: () => getCronSource(project, service, name),
    enabled: enabled && !!project && !!service && !!name,
    staleTime: 5 * 60_000,
  });
}

// useRuns lists the recent KusoRuns for (project, service). Polling
// cadence mirrors useBuilds: fast (3s) while an in-flight run is
// observable, slow when everything is settled. The poller on
// the server stamps phase annotations every 5s, so 3s on the client
// catches transitions within one round-trip.
export function useRuns(project: string, service: string, env: string) {
  return useQuery({
    queryKey: [...runsQueryKey(project, service), env] as const,
    queryFn: () => listRuns(project, service, env),
    enabled: !!project && !!service,
    refetchInterval: (q) => {
      const list = q.state.data ?? [];
      // newest-first by server (List reverses the kube order). Any
      // in-flight phase keeps us on the fast cadence.
      for (const r of list.slice(0, 5)) {
        const p = runPhase(r);
        if (p === "pending" || p === "running") return 3_000;
      }
      return IDLE_POLL_MS;
    },
    refetchIntervalInBackground: false,
  });
}

export function useCreateRun(project: string, service: string, env: string) {
  const qc = useQueryClient();
  return useMutation({
    meta: selfHandledErrors,
    mutationFn: (body: CreateRunRequest) => createRun(project, service, env, body),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: runsQueryKey(project, service) });
    },
  });
}

export function useCancelRun(project: string, service: string) {
  const qc = useQueryClient();
  return useMutation({
    meta: selfHandledErrors,
    mutationFn: (runName: string) => cancelRun(project, runName),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: runsQueryKey(project, service) });
    },
  });
}

export const storageClassesQueryKey = ["kubernetes", "storageclasses"] as const;

// useStorageClasses lists the cluster's storage classes. Admin-only on
// the server, so `enabled` lets callers skip it for other roles.
export function useStorageClasses(enabled = true) {
  return useQuery({
    queryKey: storageClassesQueryKey,
    queryFn: listStorageClasses,
    enabled,
    staleTime: 60_000,
    retry: false,
  });
}

// useEnvDomainMutations adds/removes one host on a service's env CR
// (wildcard hosts carry a pre-provisioned TLS secret).
export function useEnvDomainMutations(project: string, service: string, env: string) {
  const qc = useQueryClient();
  const onSuccess = () => {
    qc.invalidateQueries({ queryKey: envsQueryKey(project) });
    invalidateProjectDescribe(qc, project);
  };
  const add = useMutation({
    meta: selfHandledErrors,
    mutationFn: (body: EnvDomainBody) => addEnvDomain(project, service, env, body),
    onSuccess,
  });
  const remove = useMutation({
    meta: selfHandledErrors,
    mutationFn: (host: string) => removeEnvDomain(project, service, env, host),
    onSuccess,
  });
  return { add, remove };
}

export const envAccessQueryKey = (project: string, service: string, env: string) =>
  ["projects", project, "services", service, "envs", env, "access"] as const;

export function useEnvAccess(project: string, service: string, env: string, enabled: boolean) {
  return useQuery({
    queryKey: envAccessQueryKey(project, service, env),
    queryFn: () => getEnvAccess(project, service, env),
    enabled: enabled && !!project && !!service,
    retry: false,
    meta: { skipGlobalErrorToast: true },
  });
}

// useEnvAccessMutations sets or clears one env's password and maintenance
// mode. Refreshes the env list too: the header chip reads the env CR.
export function useEnvAccessMutations(project: string, service: string, env: string) {
  const qc = useQueryClient();
  const onSuccess = () => {
    qc.invalidateQueries({ queryKey: envAccessQueryKey(project, service, env) });
    qc.invalidateQueries({ queryKey: envsQueryKey(project) });
    invalidateProjectDescribe(qc, project);
  };
  const setPassword = useMutation({
    meta: selfHandledErrors,
    mutationFn: (body: { username?: string; password?: string }) => setEnvPassword(project, service, env, body),
    onSuccess,
  });
  const clearPassword = useMutation({
    meta: selfHandledErrors,
    mutationFn: () => clearEnvPassword(project, service, env),
    onSuccess,
  });
  const setMaintenance = useMutation({
    meta: selfHandledErrors,
    mutationFn: (body: EnvMaintenance) => setEnvMaintenance(project, service, env, body),
    onSuccess,
  });
  const setIPAllowList = useMutation({
    meta: selfHandledErrors,
    mutationFn: (body: { ranges: string[]; behindProxy: boolean }) => setEnvIPAllowList(project, service, env, body),
    onSuccess,
  });
  const clearIPAllowList = useMutation({
    meta: selfHandledErrors,
    mutationFn: () => clearEnvIPAllowList(project, service, env),
    onSuccess,
  });
  return { setPassword, clearPassword, setIPAllowList, clearIPAllowList, setMaintenance };
}

export const runQueryKey = (project: string, run: string) => ["projects", project, "runs", run] as const;

// useRun fetches one run's detail while its row is expanded; polls while
// the run is still in flight.
export function useRun(project: string, run: string, enabled: boolean) {
  return useQuery({
    queryKey: runQueryKey(project, run),
    queryFn: () => getRun(project, run),
    enabled: enabled && !!project && !!run,
    refetchInterval: (q) => {
      const r = q.state.data;
      const p = r ? runPhase(r) : "pending";
      return p === "pending" || p === "running" ? 3_000 : false;
    },
  });
}

export function useDeleteRun(project: string, service: string) {
  const qc = useQueryClient();
  return useMutation({
    meta: selfHandledErrors,
    mutationFn: (runName: string) => deleteRun(project, runName),
    onSuccess: (_d, runName) => {
      qc.removeQueries({ queryKey: runQueryKey(project, runName) });
      qc.invalidateQueries({ queryKey: runsQueryKey(project, service) });
    },
  });
}
