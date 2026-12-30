"use client";

import Link from "next/link";
import { RotateCcw, Trash2 } from "lucide-react";
import { Button } from "@/components/ui/button";
import { EmptyState } from "@/components/shared/EmptyState";
import { useProjectRole } from "@/features/auth";
import { canRestore, timeLeft, useRestoreTrash, useTrash } from "@/features/trash";
import { kt } from "@/lib/toast";
import { toastError } from "@/lib/errors";
import { projectCanvasHref } from "./hrefs";

// Shown instead of the workspace for a service in the recycle bin: it is
// stopped until restored, and the server refuses every action on it.
export function DeletedServiceNotice({
  project,
  service,
  env,
  itemId,
  page,
}: {
  project: string;
  service: string;
  env: string;
  itemId: string;
  page: boolean;
}) {
  const role = useProjectRole(project);
  const bin = useTrash(project);
  const restore = useRestoreTrash(project);
  const item = bin.data?.find((it) => it.id === itemId);
  const left = item ? timeLeft(item.purgeAt) : "";
  const mayRestore = !!item && canRestore(item, role);
  return (
    <EmptyState
      icon={<Trash2 className="h-5 w-5" />}
      page={page}
      title={`${service} is in the recycle bin`}
      description={`It is stopped and can't be started or deployed until it is restored. It is deleted for good ${
        left ? `soon (${left})` : "when the bin empties"
      }.${item && !mayRestore ? " A project admin can restore it." : ""}`}
      action={
        <div className="flex flex-wrap items-center justify-center gap-2">
          {item && mayRestore && (
            <Button
              size="sm"
              disabled={restore.isPending}
              onClick={() =>
                restore.mutate(item, {
                  onSuccess: () => kt.success(`Restored ${service}`),
                  onError: (e) => toastError(e, `Couldn't restore ${service}`),
                })
              }
            >
              <RotateCcw aria-hidden />
              Restore
            </Button>
          )}
          <Link href="/settings/trash" className="text-xs text-[var(--link)] hover:underline">
            Open the recycle bin
          </Link>
          <Link href={projectCanvasHref(project, env)} className="text-xs text-[var(--link)] hover:underline">
            Back to {project}
          </Link>
        </div>
      }
    />
  );
}
