import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { buildsQueryKey, serviceQueryKey } from "@/features/services/hooks";
import { invalidateProjectDescribe } from "@/features/projects/hooks";

// Call sites pass a per-call onError, which the global MutationCache
// toast can't see; without this every failure toasts twice.
const selfHandledErrors = { skipGlobalErrorToast: true } as const;
import { getRehearsal, retryRelease, rollbackToBuild, setAutoDeployPaused, startRehearsal } from "./api";
import type { Rehearsal } from "./api";

export function useStartRehearsal(project: string, service: string, env: string) {
  return useMutation({
    meta: selfHandledErrors,
    mutationFn: (build: string) => startRehearsal(project, service, build, env),
  });
}

function rehearsalLive(r: Rehearsal | undefined): boolean {
  return !r || r.status === "pending" || r.status === "running";
}

// useRehearsal follows one rehearsal until it has a result. Copying a
// database takes minutes, so a slow poll is enough.
export function useRehearsal(project: string, service: string, env: string, id: number | undefined) {
  return useQuery({
    queryKey: ["projects", project, "services", service, "rehearsals", env, id],
    queryFn: () => getRehearsal(project, service, id ?? 0, env),
    enabled: id !== undefined,
    refetchInterval: (q) => (q.state.status === "error" || !rehearsalLive(q.state.data) ? false : 5_000),
  });
}

export function useRollbackToBuild(project: string, service: string, env: string) {
  const qc = useQueryClient();
  return useMutation({
    meta: selfHandledErrors,
    mutationFn: ({ build, force }: { build: string; force?: boolean }) =>
      rollbackToBuild(project, service, build, env, force),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: buildsQueryKey(project, service) });
      qc.invalidateQueries({ queryKey: ["projects", project, "envs"] });
      invalidateProjectDescribe(qc, project);
    },
  });
}

export function useRetryRelease(project: string, service: string) {
  const qc = useQueryClient();
  return useMutation({
    meta: selfHandledErrors,
    mutationFn: (build: string) => retryRelease(project, service, build),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: buildsQueryKey(project, service) });
    },
  });
}

// useSetAutoDeployPaused saves straight away (not via the settings form):
// pausing push deploys is an operational switch, not a draft edit.
export function useSetAutoDeployPaused(project: string, service: string) {
  const qc = useQueryClient();
  return useMutation({
    meta: selfHandledErrors,
    mutationFn: (paused: boolean) => setAutoDeployPaused(project, service, paused),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: serviceQueryKey(project, service) });
      qc.invalidateQueries({ queryKey: ["projects", project] });
    },
  });
}
