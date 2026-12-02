"use client";

import { useState } from "react";
import { Box, Trash2 } from "lucide-react";
import { toast } from "sonner";
import { toastError } from "@/lib/errors";
import { relativeTime } from "@/lib/format";
import { ConfirmDialog } from "@/components/shared/ConfirmDialog";
import { QueryErrorState } from "@/components/shared/QueryErrorState";
import { useDeleteSandbox, useSandboxes } from "@/features/sandboxes";

// The project's live sandboxes, with what each runs as and when it expires.
// They are created from the CLI or MCP (kuso sandbox create).
export function SandboxesCard({ project, canWrite }: { project: string; canWrite: boolean }) {
  const list = useSandboxes(project);
  const del = useDeleteSandbox(project);
  const [pendingDelete, setPendingDelete] = useState<string | null>(null);
  const sandboxes = list.data ?? [];

  return (
    <div className="space-y-3">
      {list.isError ? (
        <QueryErrorState what="sandboxes" error={list.error} onRetry={() => void list.refetch()} />
      ) : list.isPending ? null : sandboxes.length === 0 ? (
        <p className="rounded-xl border border-dashed border-[var(--border-default)] bg-[var(--bg-secondary)]/60 px-3 py-6 text-center text-sm text-[var(--text-secondary)]">
          No sandboxes. Create one with{" "}
          <code className="font-mono text-xs">kuso sandbox create {project} --service &lt;service&gt; --env staging</code>.
        </p>
      ) : (
        <ul className="overflow-hidden rounded-md border border-[var(--border-subtle)]">
          {sandboxes.map((s) => (
            <li
              key={s.name}
              className="flex flex-wrap items-center gap-x-3 gap-y-1 border-b border-[var(--border-subtle)] bg-[var(--bg-secondary)]/40 px-3 py-2 last:border-b-0"
            >
              <Box className="h-3 w-3 shrink-0 text-[var(--text-tertiary)]" aria-hidden />
              <span className="min-w-0 truncate font-mono text-xs text-[var(--text-primary)]">{s.name}</span>
              <span className="text-xs text-[var(--text-secondary)]">
                {s.env}
                {s.service ? ` · ${s.service}` : ""}
                {s.productionData ? " · production data" : ""}
              </span>
              <span className="text-xs text-[var(--text-tertiary)]">{s.phase || "pending"}</span>
              <span className="ml-auto text-xs text-[var(--text-tertiary)]" title={s.expiresAt}>
                expires {relativeTime(s.expiresAt)}
              </span>
              {canWrite && (
                <button
                  type="button"
                  onClick={() => setPendingDelete(s.name)}
                  disabled={del.isPending}
                  className="rounded p-1 text-[var(--text-tertiary)] hover:bg-[var(--danger-subtle)] hover:text-[var(--danger)] disabled:opacity-40"
                  aria-label={`Delete sandbox ${s.name}`}
                >
                  <Trash2 className="h-3.5 w-3.5" />
                </button>
              )}
            </li>
          ))}
        </ul>
      )}

      <ConfirmDialog
        open={pendingDelete !== null}
        title="Delete sandbox?"
        body={
          <p>
            <span className="font-mono text-[var(--text-primary)]">{pendingDelete}</span> and everything in its
            workspace are removed now.
          </p>
        }
        confirmLabel="Delete"
        pending={del.isPending}
        onConfirm={() => {
          if (!pendingDelete) return;
          del.mutate(pendingDelete, {
            onSuccess: () => {
              toast.success(`Deleted ${pendingDelete}`);
              setPendingDelete(null);
            },
            onError: (e) => {
              toastError(e, "Delete failed");
              setPendingDelete(null);
            },
          });
        }}
        onCancel={() => setPendingDelete(null)}
      />
    </div>
  );
}
