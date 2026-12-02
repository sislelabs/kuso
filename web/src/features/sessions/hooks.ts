"use client";

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { listSessions, planSessionUndo, undoSession } from "./api";

export const sessionsQueryKey = ["sessions"] as const;

export function useAgentSessions() {
  return useQuery({ queryKey: sessionsQueryKey, queryFn: listSessions, staleTime: 15_000, retry: false });
}

export function useSessionUndoPlan(session: string | null) {
  return useQuery({
    queryKey: ["sessions", session, "undo-plan"],
    queryFn: () => planSessionUndo(session ?? ""),
    enabled: session !== null,
    retry: false,
  });
}

export function useUndoSession() {
  const qc = useQueryClient();
  return useMutation({
    meta: { skipGlobalErrorToast: true },
    mutationFn: undoSession,
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: sessionsQueryKey });
      void qc.invalidateQueries({ queryKey: ["admin", "audit"] });
    },
  });
}
