"use client";

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { changeRequestsQueryKey, decideChangeRequest, listChangeRequests, type ChangeRequest } from "./api";

export function useChangeRequests(project: string) {
  return useQuery<ChangeRequest[]>({
    queryKey: changeRequestsQueryKey(project),
    queryFn: () => listChangeRequests(project),
    enabled: !!project,
    refetchInterval: 30_000,
  });
}

export function useDecideChangeRequest(project: string) {
  const qc = useQueryClient();
  return useMutation({
    meta: { skipGlobalErrorToast: true },
    mutationFn: ({ id, decision, note }: { id: string; decision: "approve" | "reject"; note?: string }) =>
      decideChangeRequest(id, decision, note),
    onSettled: () => qc.invalidateQueries({ queryKey: changeRequestsQueryKey(project) }),
  });
}
