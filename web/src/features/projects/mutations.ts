"use client";

import { useMutation, useQueryClient } from "@tanstack/react-query";
import { toast } from "sonner";
import { toastError } from "@/lib/errors";
import { api } from "@/lib/api-client";
import type { KusoProject } from "@/types/projects";
import type { ProjectSummaryItem } from "./api";
import { stopProject, startProject } from "./api";
import {
  envsQueryKey,
  projectQueryKey,
  projectsQueryKey,
  projectsSummaryQueryKey,
  servicesQueryKey,
} from "./hooks";

export interface UpdateProjectBody {
  description?: string | null;
  baseDomain?: string | null;
  previews?: {
    enabled?: boolean;
    ttlDays?: number;
    baseDomain?: string;
    skipDrafts?: boolean;
    requireLabel?: string;
    // Replaces the whole setting; pattern "" turns branch envs off.
    branchEnvs?: { pattern: string; ttl?: string; max?: number };
    reclaimAfterDays?: number;
  };
  defaultRepo?: { url?: string; defaultBranch?: string };
  // installationId 0 detaches the project from its GitHub App install.
  github?: { installationId: number };
  // clearDefaultRepo=true removes spec.defaultRepo; wins over defaultRepo.
  clearDefaultRepo?: boolean;
  // alwaysOn=true overrides every per-service sleep config so all
  // services in this project run with scale-to-zero disabled.
  alwaysOn?: boolean;
  // incidentMonitoring=true opts the project into the incident-response
  // agent (it only investigates opted-in projects).
  incidentMonitoring?: boolean;
  // uptime.disabled=true opts the project out of uptime checks.
  uptime?: { disabled?: boolean };
  // Project default for its services' ingress limits. 0 clears a field
  // (platform default), -1 means no limit.
  requestLimits?: { maxConcurrent?: number; ratePerSecond?: number; burst?: number };
}

async function updateProject(name: string, body: UpdateProjectBody): Promise<unknown> {
  return api(`/api/projects/${encodeURIComponent(name)}`, {
    method: "PATCH",
    body,
  });
}

export interface DeleteProjectArgs {
  name: string;
  purgeData?: boolean;
}

async function deleteProject({ name, purgeData }: DeleteProjectArgs): Promise<{ warnings?: string[] } | undefined> {
  const qs = purgeData ? "?purgeData=true" : "";
  return api(`/api/projects/${encodeURIComponent(name)}${qs}`, { method: "DELETE" });
}

export interface CreateProjectBody {
  name: string;
  description?: string;
  baseDomain?: string;
  // Execution namespace for the project's resources; empty = kuso-<name>.
  namespace?: string;
  defaultRepo?: { url: string; defaultBranch?: string };
  github?: { installationId?: number };
  previews?: { enabled?: boolean; ttlDays?: number };
}

async function createProject(body: CreateProjectBody): Promise<unknown> {
  return api("/api/projects", { method: "POST", body });
}

export function useUpdateProject(name: string) {
  const qc = useQueryClient();
  return useMutation({
    meta: { skipGlobalErrorToast: true },
    mutationFn: (body: UpdateProjectBody) => updateProject(name, body),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: projectQueryKey(name) });
      qc.invalidateQueries({ queryKey: projectsQueryKey });
    },
  });
}

// useSetIncidentMonitoring flips one project's incident-agent opt-in.
// Standalone (not keyed to a single project) so the incident-agent
// settings page can drive a whole list of toggles. Invalidates the
// projects list so every row reflects the new state.
export function useSetIncidentMonitoring() {
  const qc = useQueryClient();
  return useMutation({
    // Call site passes a per-call onError toast (mutateOptions), which
    // the global handler's options.onError guard can't see — opt out.
    meta: { skipGlobalErrorToast: true },
    mutationFn: ({ name, enabled }: { name: string; enabled: boolean }) =>
      updateProject(name, { incidentMonitoring: enabled }),
    onSuccess: (_data, { name }) => {
      qc.invalidateQueries({ queryKey: projectQueryKey(name) });
      qc.invalidateQueries({ queryKey: projectsQueryKey });
    },
  });
}

export function useDeleteProject() {
  const qc = useQueryClient();
  return useMutation({
    meta: { skipGlobalErrorToast: true },
    mutationFn: (args: DeleteProjectArgs) => deleteProject(args),
    onSuccess: (_data, { name }) => {
      qc.removeQueries({ queryKey: projectQueryKey(name) });
      // Teardown takes a few seconds, during which the server still lists
      // the emptied project. Drop it here and ask again once that's over.
      const drop = () => {
        qc.setQueryData<KusoProject[]>(projectsQueryKey, (list) => list?.filter((p) => p.metadata.name !== name));
        qc.setQueryData<ProjectSummaryItem[]>(projectsSummaryQueryKey, (list) => list?.filter((i) => i.project.metadata.name !== name));
      };
      drop();
      window.setTimeout(() => void qc.invalidateQueries({ queryKey: projectsQueryKey }), 8_000);
    },
  });
}

// invalidateProjectViews refreshes every surface that renders a
// project's live/stopped state: the projects list, the summary
// rollup the cards read from, and the services/envs the
// canvas + overlay read from. Called by stop/start so the card badge
// and canvas flip without a hard refresh.
//
// Scoped deliberately: react-query prefix-matches by default, so
// invalidating the bare ["projects"] list key would ALSO invalidate
// every ["projects", <other>, …] per-project detail query and trigger a
// broad refetch across projects we didn't touch. We instead invalidate
// the list key with { exact: true } (so only the list card badge, which
// reads services off the summary rollup, refetches for the touched
// project) plus this project's own detail keys.
function invalidateProjectViews(
  qc: ReturnType<typeof useQueryClient>,
  name: string,
) {
  // Only the exact list query, not every descendant per-project key.
  qc.invalidateQueries({ queryKey: projectsQueryKey, exact: true });
  // The projects grid cards read the batched summary rollup, NOT the
  // individual services/envs queries.
  qc.invalidateQueries({ queryKey: projectsSummaryQueryKey, exact: true });
  qc.invalidateQueries({ queryKey: projectQueryKey(name), exact: true });
  qc.invalidateQueries({ queryKey: servicesQueryKey(name) });
  qc.invalidateQueries({ queryKey: envsQueryKey(name) });
}

// useStopProject hard-stops every service in the project. The 202 is
// only an ack — the operator scales pods to 0 asynchronously — so we
// invalidate broadly and let the pollers pick up the final state.
export function useStopProject() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (name: string) => stopProject(name),
    onSuccess: (_data, name) => {
      invalidateProjectViews(qc, name);
      toast.success(`Stopping ${name}`);
    },
    onError: (err, name) => {
      toastError(err, `Failed to stop ${name}`);
    },
  });
}

// useStartProject clears the hard-stop on every service in the project.
export function useStartProject() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (name: string) => startProject(name),
    onSuccess: (_data, name) => {
      invalidateProjectViews(qc, name);
      toast.success(`Starting ${name}`);
    },
    onError: (err, name) => {
      toastError(err, `Failed to start ${name}`);
    },
  });
}

export function useCreateProject() {
  const qc = useQueryClient();
  return useMutation({
    meta: { skipGlobalErrorToast: true },
    mutationFn: (body: CreateProjectBody) => createProject(body),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: projectsQueryKey });
    },
  });
}
