"use client";

import { useQuery } from "@tanstack/react-query";
import { ApiError } from "@/lib/api-client";
import { listAddons, useProjectsSummary } from "@/features/projects";
import { getFleetUptime } from "@/features/uptime";
import { getFleetErrorSummary } from "@/features/services";
import { buildAppRollup, type AppRollup, type ProjectProbe } from "./appRollup";

// Projects probed at once.
const PROBE_CONCURRENCY = 4;

// listed: the projects whose addons the summary didn't carry (older servers).
export async function probeAll(projects: string[], listed: ReadonlySet<string>, concurrency = PROBE_CONCURRENCY): Promise<ProjectProbe[]> {
  const [uptime, errors] = await Promise.all([
    getFleetUptime().catch(() => null),
    getFleetErrorSummary("24h").catch((e: unknown) => (e instanceof ApiError && e.status === 404 ? ("unsupported" as const) : null)),
  ]);
  const out: ProjectProbe[] = new Array(projects.length);
  let next = 0;
  const worker = async () => {
    while (next < projects.length) {
      const i = next++;
      const project = projects[i];
      const checks = uptime?.projects[project];
      const services = errors === "unsupported" ? undefined : errors?.projects[project];
      out[i] = {
        project,
        addons: listed.has(project) ? await listAddons(project).catch(() => null) : null,
        uptime: uptime && checks ? { enabled: uptime.enabled, services: checks } : null,
        errors: errors === "unsupported" ? errors : errors && services ? { since: errors.since, services } : null,
      };
    }
  };
  await Promise.all(Array.from({ length: Math.min(concurrency, projects.length) }, worker));
  return out;
}

export interface AppRollupState {
  rollup?: AppRollup;
  // Service states come from the summary alone; probes fill in the rest.
  probesPending: boolean;
  isPending: boolean;
  error: unknown;
  refetch: () => void;
}

// useAppRollup composes the app-level rollup client-side: the batched
// /api/projects/summary (shared with the projects dashboard cache) and the
// fleet uptime and errors reads.
export function useAppRollup(): AppRollupState {
  const summary = useProjectsSummary();
  const projects = (summary.data ?? []).map((i) => i.project.metadata.name).sort();
  const withoutAddons = (summary.data ?? []).filter((i) => i.addons === undefined).map((i) => i.project.metadata.name).sort();
  const probes = useQuery({
    queryKey: ["health", "app-rollup", "probes", projects.join(","), withoutAddons.join(",")],
    queryFn: () => probeAll(projects, new Set(withoutAddons)),
    enabled: summary.isSuccess,
    staleTime: 30_000,
    refetchInterval: 60_000,
    refetchIntervalInBackground: false,
  });

  const rollup = summary.data ? buildAppRollup(summary.data, probes.data ?? []) : undefined;
  return {
    rollup,
    probesPending: probes.isPending,
    isPending: summary.isPending,
    error: summary.error,
    refetch: () => void summary.refetch(),
  };
}
