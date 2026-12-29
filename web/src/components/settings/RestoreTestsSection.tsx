"use client";

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { toast } from "sonner";
import { QueryErrorState } from "@/components/shared/QueryErrorState";
import { SettingsNotice, SettingsSection } from "@/components/settings/SettingsSection";
import { Switch } from "@/components/ui/switch";
import { api } from "@/lib/api-client";
import { toastError } from "@/lib/errors";

interface RestoreTests {
  enabled: boolean;
  skipped: { project: string; addon: string; reason: string }[];
}

const PATH = "/api/admin/settings/restore-tests";
const KEY = ["admin", "settings", "restore-tests"] as const;

// The instance switch for the nightly restore tests.
export function RestoreTestsSection() {
  const qc = useQueryClient();
  const settings = useQuery({ queryKey: KEY, queryFn: () => api<RestoreTests>(PATH) });
  const save = useMutation({
    mutationFn: (enabled: boolean) => api<RestoreTests>(PATH, { method: "PUT", body: { enabled } }),
    onSuccess: (s) => {
      qc.setQueryData(KEY, s);
      toast.success(s.enabled ? "Nightly restore tests are on" : "Nightly restore tests are off");
    },
    onError: (e) => toastError(e, "Save failed"),
  });
  if (!settings.data) {
    if (!settings.isError) return null;
    return <QueryErrorState what="the restore test setting" error={settings.error} onRetry={() => void settings.refetch()} />;
  }
  const { enabled, skipped } = settings.data;

  return (
    <SettingsSection
      id="restore-tests"
      title="Nightly restore tests"
      description="Each night between 04:00 and 08:00 UTC, restores the newest backup of one addon into a throwaway copy and deletes the copy again. While it runs, the copy takes the addon's CPU, memory and disk once more. If no server has room for that, the addon is skipped."
      actions={<Switch on={enabled} disabled={save.isPending} onChange={(on) => save.mutate(on)} label="Test one backup a night" />}
    >
      {skipped.length > 0 && (
        <SettingsNotice tone="warning" title="Skipped the last time">
          <ul className="list-disc space-y-0.5 pl-4">
            {skipped.map((s) => (
              <li key={`${s.project}/${s.addon}`} className="[overflow-wrap:anywhere]">
                {s.addon}: {s.reason}
              </li>
            ))}
          </ul>
        </SettingsNotice>
      )}
    </SettingsSection>
  );
}
