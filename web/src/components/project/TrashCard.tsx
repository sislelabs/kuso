"use client";

import { useState } from "react";
import { RotateCcw, Trash2 } from "lucide-react";
import { kt } from "@/lib/toast";
import { toastError } from "@/lib/errors";
import { relativeTime } from "@/lib/format";
import { ConfirmDialog } from "@/components/shared/ConfirmDialog";
import { QueryErrorState } from "@/components/shared/QueryErrorState";
import { Callout } from "@/components/ui/callout";
import { addonReferencedReason } from "@/features/projects/api";
import { useSession } from "@/features/auth";
import { canRestore, roleIn, trashItemName, usePurgeTrash, useRestoreTrash, useTrash, type TrashItem } from "@/features/trash";

const KIND_LABEL: Record<TrashItem["kind"], string> = {
  service: "Service",
  environment: "Environment",
  envgroup: "Whole environment",
  addon: "Addon",
  project: "Project",
};

// The project's recycle bin: what was deleted, by whom, and when it goes
// for good. Restore brings it back as it was; purge ends it now. Both take
// the same role on the server, per item, not project:write.
export function TrashCard({ project }: { project: string }) {
  const list = useTrash(project);
  const { data: session } = useSession();
  const role = roleIn(session?.session, project);
  const restore = useRestoreTrash(project);
  const purge = usePurgeTrash(project);
  const [pendingPurge, setPendingPurge] = useState<TrashItem | null>(null);
  const [refusal, setRefusal] = useState<string | null>(null);
  const items = list.data ?? [];

  return (
    <div className="space-y-3">
      {list.isError ? (
        <QueryErrorState what="the recycle bin" error={list.error} onRetry={() => void list.refetch()} />
      ) : list.isPending ? null : items.length === 0 ? (
        <p className="rounded-xl border border-dashed border-[var(--border-default)] bg-[var(--bg-secondary)]/60 px-3 py-6 text-center text-sm text-[var(--text-secondary)]">
          Nothing deleted lately.
        </p>
      ) : (
        <ul className="overflow-hidden rounded-md border border-[var(--border-subtle)]">
          {items.map((it) => (
            <li
              key={it.id}
              className="flex flex-wrap items-center gap-x-3 gap-y-1 border-b border-[var(--border-subtle)] bg-[var(--bg-secondary)]/40 px-3 py-2 last:border-b-0"
            >
              <span className="text-xs text-[var(--text-tertiary)]">{KIND_LABEL[it.kind]}</span>
              <span className="min-w-0 truncate font-mono text-xs text-[var(--text-primary)]">{trashItemName(it)}</span>
              <span className="text-xs text-[var(--text-secondary)]">
                deleted by {it.deletedByName || it.deletedBy || "someone"} {relativeTime(it.deletedAt)}
                {it.purgeData ? " · data goes too" : ""}
              </span>
              <span className="ml-auto text-xs text-[var(--text-tertiary)]" title={it.purgeAt}>
                gone for good {relativeTime(it.purgeAt)}
              </span>
              {it.lastError && (
                <span className="basis-full text-xs text-[var(--danger)]">Deleting it failed: {it.lastError}</span>
              )}
              {canRestore(it, role) && (
                <>
                  <button
                    type="button"
                    onClick={() =>
                      restore.mutate(it, {
                        onSuccess: () => kt.success(`Restored ${trashItemName(it)}`),
                        onError: (e) => toastError(e, `Couldn't restore ${trashItemName(it)}`),
                      })
                    }
                    disabled={restore.isPending}
                    className="inline-flex items-center gap-1 rounded px-1.5 py-1 text-xs text-[var(--text-secondary)] hover:bg-[var(--bg-tertiary)] hover:text-[var(--text-primary)] disabled:opacity-40"
                  >
                    <RotateCcw className="h-3.5 w-3.5" aria-hidden />
                    Restore
                  </button>
                  <button
                    type="button"
                    onClick={() => {
                      setRefusal(null);
                      setPendingPurge(it);
                    }}
                    disabled={purge.isPending}
                    className="rounded p-1 text-[var(--text-tertiary)] hover:bg-[var(--danger-subtle)] hover:text-[var(--danger)] disabled:opacity-40"
                    aria-label={`Delete ${it.name} for good`}
                  >
                    <Trash2 className="h-3.5 w-3.5" />
                  </button>
                </>
              )}
            </li>
          ))}
        </ul>
      )}

      <ConfirmDialog
        open={pendingPurge !== null}
        title="Delete for good?"
        body={
          <div className="space-y-2">
            <p>
              <span className="font-mono text-[var(--text-primary)]">{pendingPurge?.name}</span> is deleted now
              {pendingPurge?.purgeData ? ", with its data" : ""}. This can&apos;t be undone.
            </p>
            {refusal && <Callout tone="danger">{refusal}</Callout>}
          </div>
        }
        typeToConfirm={pendingPurge?.name}
        confirmLabel={refusal ? "Delete anyway" : "Delete for good"}
        pending={purge.isPending}
        onConfirm={() => {
          if (!pendingPurge) return;
          const it = pendingPurge;
          purge.mutate({ item: it, force: refusal !== null }, {
            onSuccess: () => {
              kt.success(`Deleted ${it.name} for good`);
              setPendingPurge(null);
            },
            onError: (e) => {
              const reason = addonReferencedReason(e);
              if (reason) {
                setRefusal(reason);
                return;
              }
              toastError(e, "Delete failed");
              setPendingPurge(null);
            },
          });
        }}
        onCancel={() => setPendingPurge(null)}
      />
    </div>
  );
}
