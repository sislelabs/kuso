"use client";

import Link from "next/link";
import { RotateCcw, Trash2 } from "lucide-react";
import { Button } from "@/components/ui/button";
import { useProjectRole } from "@/features/auth";
import { canRestore, timeLeft, useRestoreAnyTrash, type TrashItem } from "@/features/trash";
import { kt } from "@/lib/toast";
import { toastError } from "@/lib/errors";

// Shown instead of the empty-project onboarding when the project itself is
// in the recycle bin: its services and addons are hidden, not missing.
export function DeletedProjectBanner({ item }: { item: TrashItem }) {
  const role = useProjectRole(item.project);
  const restore = useRestoreAnyTrash();
  const left = timeLeft(item.purgeAt);
  return (
    <div className="mx-auto w-full max-w-4xl px-4 py-10 sm:px-6 sm:py-16">
      <div className="flex flex-wrap items-start gap-3 rounded-xl border border-[var(--danger)]/30 bg-[var(--danger-subtle)] p-5">
        <Trash2 className="mt-0.5 h-5 w-5 shrink-0 text-[var(--danger)]" aria-hidden />
        <div className="min-w-0 flex-1 basis-64">
          <h1 className="font-heading text-lg font-semibold text-[var(--text-primary)]">This project was deleted</h1>
          <p className="mt-1 text-sm text-[var(--text-secondary)]">
            {item.project} is in the recycle bin with its services and addons
            {item.purgeData ? "; their data is deleted with them" : " and their data"}. It goes for good{" "}
            {left ? `soon (${left})` : "when the bin empties"}.
            {!canRestore(item, role) && " A project admin can restore it."}
          </p>
          <Link href="/settings/trash" className="mt-2 inline-block text-xs text-[var(--link)] hover:underline">
            Open the recycle bin
          </Link>
        </div>
        {canRestore(item, role) && (
          <Button
            size="sm"
            disabled={restore.isPending}
            onClick={() =>
              restore.mutate(item, {
                onSuccess: () => kt.success(`Restored ${item.project}`),
                onError: (e) => toastError(e, `Couldn't restore ${item.project}`),
              })
            }
          >
            <RotateCcw aria-hidden />
            Restore{left ? ` (${left})` : ""}
          </Button>
        )}
      </div>
    </div>
  );
}
