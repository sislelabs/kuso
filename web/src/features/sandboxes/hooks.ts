"use client";

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { deleteSandbox, listSandboxes, sandboxesQueryKey, type Sandbox } from "./api";

export function useSandboxes(project: string) {
  return useQuery<Sandbox[]>({
    queryKey: sandboxesQueryKey(project),
    queryFn: () => listSandboxes(project),
    enabled: !!project,
    refetchInterval: 30_000,
  });
}

export function useDeleteSandbox(project: string) {
  const qc = useQueryClient();
  return useMutation({
    meta: { skipGlobalErrorToast: true },
    mutationFn: (name: string) => deleteSandbox(project, name),
    onSuccess: () => qc.invalidateQueries({ queryKey: sandboxesQueryKey(project) }),
  });
}
