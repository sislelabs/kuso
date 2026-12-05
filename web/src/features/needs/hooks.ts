"use client";

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { isUnroutedEndpoint } from "@/lib/api-client";
import { STATUS_POLL_MS } from "@/lib/polling";
import { dismissNeed, getCapacity, getFleetCost, getNeeds, getProjectCost, restoreNeed, runFix } from "./api";

// An older server has no such route: don't retry it.
const retryUnlessUnrouted = (count: number, e: unknown) => !isUnroutedEndpoint(e) && count < 2;

export function useNeeds({ project, all = false }: { project?: string; all?: boolean } = {}) {
  return useQuery({
    queryKey: ["needs", project ?? "", all],
    queryFn: () => getNeeds({ project, all }),
    refetchInterval: STATUS_POLL_MS,
    retry: retryUnlessUnrouted,
  });
}

export function useDismissNeed() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: dismissNeed,
    onSuccess: () => void qc.invalidateQueries({ queryKey: ["needs"] }),
  });
}

export function useRestoreNeed() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: restoreNeed,
    onSuccess: () => void qc.invalidateQueries({ queryKey: ["needs"] }),
  });
}

export function useRunFix() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: runFix,
    onSuccess: (res) => {
      if (!res.dryRun) void qc.invalidateQueries();
    },
  });
}

export function useProjectCost(project: string) {
  return useQuery({
    queryKey: ["cost", project],
    queryFn: () => getProjectCost(project),
    enabled: !!project,
    staleTime: 60_000,
    retry: retryUnlessUnrouted,
  });
}

export function useFleetCost() {
  return useQuery({ queryKey: ["cost", ""], queryFn: getFleetCost, staleTime: 60_000, retry: retryUnlessUnrouted });
}

export function useCapacity(project?: string) {
  return useQuery({
    queryKey: ["capacity", project ?? ""],
    queryFn: () => getCapacity(project),
    staleTime: 5 * 60_000,
    retry: retryUnlessUnrouted,
  });
}
