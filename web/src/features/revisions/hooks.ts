import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { SLOW_POLL_MS } from "@/lib/polling";
import { listRevisions, revertRevision, undoRevision, type Revision, type RevisionKind } from "./api";

export const revisionsQueryKey = (project: string, kind: RevisionKind, name: string) =>
  ["projects", project, "revisions", kind, name] as const;

export function useRevisions(project: string, kind: RevisionKind, name: string | undefined) {
  return useQuery<Revision[]>({
    queryKey: revisionsQueryKey(project, kind, name ?? ""),
    queryFn: () => listRevisions(project, kind, name ?? ""),
    enabled: !!project && !!name,
    refetchInterval: SLOW_POLL_MS,
  });
}

export function useRevertRevision(project: string) {
  const qc = useQueryClient();
  return useMutation({
    // Callers pass a per-call onError; skip the global toast so failures toast once.
    meta: { skipGlobalErrorToast: true },
    mutationFn: (arg: string | { id: string; env?: string }) =>
      typeof arg === "string" ? revertRevision(project, arg) : revertRevision(project, arg.id, arg.env),
    // A refusal can come after writes the server then put back, and the
    // rollout state cached in between would keep saying "Applying changes".
    onSettled: () => {
      qc.invalidateQueries({ queryKey: ["projects", project] });
    },
  });
}

export function useUndoRevision(project: string) {
  const qc = useQueryClient();
  return useMutation({
    meta: { skipGlobalErrorToast: true },
    mutationFn: (id: string) => undoRevision(project, id),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["projects", project] });
    },
  });
}
