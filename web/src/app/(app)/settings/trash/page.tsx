"use client";

import { RotateCcw } from "lucide-react";
import { Button } from "@/components/ui/button";
import { SettingsPage, SettingsPageLoading } from "@/components/settings/SettingsPage";
import { SettingsNotice, SettingsSection } from "@/components/settings/SettingsSection";
import { useSession } from "@/features/auth";
import { canRestore, roleIn, timeLeft, trashItemName, useAllTrash, useRestoreAnyTrash, type TrashItem } from "@/features/trash";
import { relativeTime } from "@/lib/format";
import { kt } from "@/lib/toast";
import { toastError } from "@/lib/errors";

const KIND_LABEL: Record<TrashItem["kind"], string> = {
  service: "Service",
  environment: "Environment",
  envgroup: "Whole environment",
  addon: "Addon",
  project: "Project",
};

// Every project's recycle bin in one list. A deleted project is gone from
// the project list, so this is where it is found and brought back.
export default function RecycleBinPage() {
  const list = useAllTrash();
  const restore = useRestoreAnyTrash();
  const { data: session } = useSession();

  if (list.isPending) return <SettingsPageLoading title="Recycle bin" rows={2} />;
  const items = list.data ?? [];
  return (
    <SettingsPage
      title="Recycle bin"
      description="Deleted projects, services, environments and addons wait here, stopped with their data, until they are deleted for good."
    >
      {list.isError ? (
        <SettingsNotice tone="error" title="The recycle bin failed to load">
          Reload the page to try again.
        </SettingsNotice>
      ) : (
        <SettingsSection flush>
          {items.length === 0 ? (
            <p className="px-4 py-6 text-center text-sm text-[var(--text-secondary)]">Nothing deleted lately.</p>
          ) : (
            <ul>
              {items.map((it) => (
                <li
                  key={it.id}
                  className="flex flex-wrap items-center gap-x-3 gap-y-1 border-b border-[var(--border-subtle)] px-4 py-2.5 last:border-b-0"
                >
                  <span className="text-xs text-[var(--text-tertiary)]">{KIND_LABEL[it.kind]}</span>
                  <span className="min-w-0 truncate font-mono text-xs text-[var(--text-primary)]">
                    {it.kind === "project" ? it.project : `${it.project} / ${trashItemName(it)}`}
                  </span>
                  <span className="text-xs text-[var(--text-secondary)]">
                    deleted by {it.deletedByName || it.deletedBy || "someone"} {relativeTime(it.deletedAt)}
                    {it.purgeData ? " · data goes too" : ""}
                  </span>
                  <span className="ml-auto text-xs text-[var(--text-tertiary)]" title={it.purgeAt}>
                    {timeLeft(it.purgeAt)}
                  </span>
                  {canRestore(it, roleIn(session?.session, it.project)) && (
                    <Button
                      size="xs"
                      variant="secondary"
                      disabled={restore.isPending}
                      onClick={() =>
                        restore.mutate(it, {
                          onSuccess: () => kt.success(`Restored ${trashItemName(it)}`),
                          onError: (e) => toastError(e, `Couldn't restore ${trashItemName(it)}`),
                        })
                      }
                    >
                      <RotateCcw aria-hidden />
                      Restore
                    </Button>
                  )}
                  {it.lastError && (
                    <span className="basis-full text-xs text-[var(--danger)]">Deleting it failed: {it.lastError}</span>
                  )}
                </li>
              ))}
            </ul>
          )}
        </SettingsSection>
      )}
    </SettingsPage>
  );
}
