"use client";

import { useQuery, useQueryClient, type QueryClient } from "@tanstack/react-query";
import { SLOW_POLL_MS, projectPollMs } from "@/lib/polling";
import { addonStatusFromServer, type AddonStatus } from "@/lib/status";
import {
  getProject,
  getProjectsPulse,
  getProjectsSummary,
  listAddons,
  listEnvironments,
  listEnvGroups,
  listProjects,
  listServices,
} from "./api";
import { envsFromDescribe, envsSeed } from "./describeSeed";

export const projectsQueryKey = ["projects"] as const;
// Fleet-wide reads sit under ["projects"] but can never equal a project's
// own key: their second part is not a name.
export const projectsSummaryQueryKey = ["projects", { fleet: "summary" }] as const;
export const projectsPulseQueryKey = ["projects", { fleet: "pulse" }] as const;
export const projectQueryKey = (name: string) => ["projects", name] as const;
export const servicesQueryKey = (project: string) =>
  ["projects", project, "services"] as const;
export const envsQueryKey = (project: string) =>
  ["projects", project, "envs"] as const;
export const envGroupsQueryKey = (project: string) =>
  ["projects", project, "env-groups"] as const;
export const addonsQueryKey = (project: string) =>
  ["projects", project, "addons"] as const;

// useEnvGroups reads the project-level environment groupings —
// "production", "staging", "client-demo", plus any preview-pr-N envs.
// Each group spans every cloned service + (per-policy) addon. Used by
// the env switcher in TopNav.
export function useEnvGroups(project: string) {
  return useQuery({
    queryKey: envGroupsQueryKey(project),
    queryFn: () => listEnvGroups(project),
    enabled: !!project,
    refetchInterval: SLOW_POLL_MS,
    refetchIntervalInBackground: false,
    staleTime: 5_000,
  });
}

export function useProjects() {
  return useQuery({ queryKey: projectsQueryKey, queryFn: listProjects });
}

// useProjectsSummary drives the projects dashboard with ONE request:
// describe rollup + metrics for every accessible project, replacing the
// old per-card describe + per-card metrics useQueries fan-out (2N
// requests for N projects, every poll cycle, per open tab). Polls every
// 30s — metrics-server emits new samples every 15s so 30s gives
// near-fresh data without hammering the API — and only while the tab is
// visible (refetchIntervalInBackground: false), matching the polling
// discipline of the queries it replaces.
export function useProjectsSummary({ enabled = true }: { enabled?: boolean } = {}) {
  return useQuery({
    queryKey: projectsSummaryQueryKey,
    queryFn: getProjectsSummary,
    enabled,
    refetchInterval: 30_000,
    refetchIntervalInBackground: false,
    staleTime: 25_000,
  });
}

// The describe payload is what the canvas paints service tiles from
// (replicas, URL, unified env state). Poll it fast while any env is
// mid-transition so a restart/wake/deploy/crashloop shows up without a
// window refocus, slow otherwise.
const TRANSITIONAL_ENV_STATES = new Set(["building", "deploying", "crashlooping", "degraded"]);

export function projectRefetchInterval(
  data: { environments?: { status?: { state?: string } }[] } | undefined,
): number {
  const busy = (data?.environments ?? []).some((e) => TRANSITIONAL_ENV_STATES.has(e.status?.state ?? ""));
  return busy ? 5_000 : 30_000;
}

export function useProject(name: string) {
  return useQuery({
    queryKey: projectQueryKey(name),
    queryFn: () => getProject(name),
    enabled: !!name,
    refetchInterval: (q) => projectRefetchInterval(q.state.data),
    refetchIntervalInBackground: false,
  });
}

// invalidateProjectDescribe refreshes the canvas source of truth
// (["projects", p] exactly). Mutations that only invalidated
// ["projects", p, "envs"] left the canvas frozen, because that key is a
// sibling of the describe query, not a parent.
export function invalidateProjectDescribe(qc: QueryClient, project: string) {
  return qc.invalidateQueries({ queryKey: projectQueryKey(project), exact: true });
}

export function useServices(project: string) {
  return useQuery({
    queryKey: servicesQueryKey(project),
    queryFn: () => listServices(project),
    enabled: !!project,
  });
}

export function useEnvironments(project: string) {
  const qc = useQueryClient();
  return useQuery({
    queryKey: envsQueryKey(project),
    queryFn: () => envsFromDescribe(qc, project, () => listEnvironments(project)),
    enabled: !!project,
    // Fast while a build or rollout is in flight so the deployments tab's
    // ACTIVE/SUPERSEDED badges flip soon after the build poller promotes
    // a new image tag onto the env CR; useBuilds also invalidates this
    // list when a build finishes.
    refetchInterval: () => projectPollMs(qc, project),
    refetchIntervalInBackground: false,
    staleTime: 5_000,
    ...envsSeed(qc, project),
  });
}

// An addon on its way up (or down) is polled until it settles: fetched once,
// a new Postgres read Provisioning, and the project 1 failing, long after
// the app was running on it.
export function useAddons(project: string) {
  return useQuery({
    queryKey: addonsQueryKey(project),
    queryFn: () => listAddons(project),
    enabled: !!project,
    refetchInterval: (q) => (q.state.data?.some((a) => addonSettling(addonStatusFromServer(a).status)) ? 5_000 : 30_000),
    refetchIntervalInBackground: false,
  });
}

export function addonSettling(status: AddonStatus): boolean {
  return status !== "live" && status !== "external";
}

// useProjectsPulse feeds the home page's fleet strip. The server caches
// the Prometheus side for a minute, so polling faster buys nothing.
export function useProjectsPulse() {
  return useQuery({
    queryKey: projectsPulseQueryKey,
    queryFn: getProjectsPulse,
    refetchInterval: 60_000,
    refetchIntervalInBackground: false,
    staleTime: 30_000,
  });
}
