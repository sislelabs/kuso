"use client";

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  getReconcileHealth,
  remediate,
  resolvePlatform,
  type RemediateRequest,
  type ResolveRequest,
} from "./api";

export const reconcileHealthQueryKey = ["health", "reconcile"] as const;

// useReconcileHealth polls the reconcile-health scan. 30s cadence —
// helm releases settle on the operator's 3m reconcile loop, so the
// dashboard doesn't need a tight refetch; 30s keeps it fresh enough
// that a remediation the operator picks up shows green within a tick
// or two of the next reconcile.
export function useReconcileHealth() {
  return useQuery({
    queryKey: reconcileHealthQueryKey,
    queryFn: getReconcileHealth,
    refetchInterval: 30_000,
    refetchIntervalInBackground: false,
  });
}

export function useRemediate() {
  const qc = useQueryClient();
  return useMutation({
    // Callers pass a per-call onError; skip the global toast so failures toast once.
    meta: { skipGlobalErrorToast: true },
    mutationFn: (body: RemediateRequest) => remediate(body),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: reconcileHealthQueryKey });
    },
  });
}

export function useResolvePlatform() {
  const qc = useQueryClient();
  return useMutation({
    meta: { skipGlobalErrorToast: true },
    mutationFn: (body: ResolveRequest) => resolvePlatform(body),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: reconcileHealthQueryKey });
    },
  });
}
