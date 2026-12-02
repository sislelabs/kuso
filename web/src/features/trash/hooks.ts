"use client";

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { listTrash, purgeTrash, restoreTrash, trashQueryKey, type TrashItem } from "./api";

export function useTrash(project: string) {
  return useQuery<TrashItem[]>({
    queryKey: trashQueryKey(project),
    queryFn: () => listTrash(project),
    enabled: !!project,
    refetchInterval: 60_000,
  });
}

export function useRestoreTrash(project: string) {
  const qc = useQueryClient();
  return useMutation({
    meta: { skipGlobalErrorToast: true },
    mutationFn: (item: TrashItem) => restoreTrash(project, item.id),
    // What came back shows up in every list of the project.
    onSettled: () => qc.invalidateQueries({ queryKey: ["projects", project] }),
  });
}

export function usePurgeTrash(project: string) {
  const qc = useQueryClient();
  return useMutation({
    meta: { skipGlobalErrorToast: true },
    mutationFn: (item: TrashItem) => purgeTrash(project, item),
    onSettled: () => qc.invalidateQueries({ queryKey: trashQueryKey(project) }),
  });
}
