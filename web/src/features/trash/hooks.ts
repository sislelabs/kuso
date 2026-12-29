"use client";

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { allTrashQueryKey, listAllTrash, listTrash, purgeTrash, restoreTrash, trashQueryKey, type TrashItem } from "./api";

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
    mutationFn: ({ item, force }: { item: TrashItem; force?: boolean }) => purgeTrash(project, item, force),
    onSettled: () => qc.invalidateQueries({ queryKey: trashQueryKey(project) }),
  });
}

export function useAllTrash() {
  return useQuery<TrashItem[]>({
    queryKey: allTrashQueryKey,
    queryFn: listAllTrash,
    refetchInterval: 60_000,
  });
}

// Restores an item of any project; a restored project comes back in the
// project list too.
export function useRestoreAnyTrash() {
  const qc = useQueryClient();
  return useMutation({
    meta: { skipGlobalErrorToast: true },
    mutationFn: (item: TrashItem) => restoreTrash(item.project, item.id),
    onSettled: () => Promise.all([qc.invalidateQueries({ queryKey: ["projects"] }), qc.invalidateQueries({ queryKey: allTrashQueryKey })]),
  });
}
