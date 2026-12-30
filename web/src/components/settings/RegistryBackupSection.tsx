"use client";

import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { toast } from "sonner";
import { Save } from "lucide-react";
import { SettingsField, SettingsNotice, SettingsSection } from "./SettingsSection";
import { ConfirmDialog } from "@/components/shared/ConfirmDialog";
import { QueryErrorState } from "@/components/shared/QueryErrorState";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Skeleton } from "@/components/ui/skeleton";
import { StatusPill } from "@/components/ui/status-pill";
import { Switch } from "@/components/ui/switch";
import { toastError } from "@/lib/errors";
import { formatBytes } from "@/features/project-overview/api";
import { plural, relativeTime } from "@/lib/format";
import { RUN_STATUS } from "@/lib/status";
import {
  draftAfterSave,
  getRegistryBackup,
  isBusy,
  planRegistryRestore,
  registryBackupKey,
  restoreRegistryBackup,
  runLine,
  runRegistryBackup,
  saveRegistryBackup,
  type RegistryBackup,
  type RegistryBackupDraft,
  type RegistryBackupSettings,
  type RegistryRestorePlan,
  type RegistryRun,
} from "@/features/registry-backup";

function RunRow({ kind, run }: { kind: "backup" | "restore"; run: RegistryRun }) {
  return (
    <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-sm">
      <span className="font-medium text-[var(--text-primary)]">{kind === "backup" ? "Last backup" : "Last restore"}</span>
      <StatusPill status={RUN_STATUS[run.state]} variant="tinted" />
      {run.finishedAt && <span className="text-xs text-[var(--text-tertiary)]">{relativeTime(run.finishedAt)}</span>}
      <span className="basis-full text-xs text-[var(--text-secondary)] [overflow-wrap:anywhere]">{runLine(kind, run, formatBytes)}</span>
      {run.warning && <span className="basis-full text-xs text-[var(--warning)] [overflow-wrap:anywhere]">{run.warning}</span>}
    </div>
  );
}

// RegistryBackupSection: copy the images environments run to the backup
// bucket, and put lost ones back. Admin-only; the caller gates render.
export function RegistryBackupSection() {
  const qc = useQueryClient();
  const query = useQuery({
    queryKey: registryBackupKey,
    queryFn: getRegistryBackup,
    refetchInterval: (q) => (isBusy(q.state.data) ? 3_000 : 60_000),
  });
  const [draft, setDraft] = useState<RegistryBackupDraft>({});
  const [plan, setPlan] = useState<RegistryRestorePlan | null>(null);

  const store = (b: RegistryBackup) => {
    qc.setQueryData(registryBackupKey, b);
    void qc.invalidateQueries({ queryKey: ["admin", "backup-health"] });
  };
  const save = useMutation({
    mutationFn: (s: RegistryBackupSettings) => saveRegistryBackup(s),
    onSuccess: (b, sent) => {
      store(b);
      setDraft((d) => draftAfterSave(d, sent));
      toast.success(b.enabled ? "Registry backup is on" : "Registry backup is off");
    },
    onError: (e) => toastError(e, "Save failed"),
  });
  const run = useMutation({
    mutationFn: runRegistryBackup,
    onSuccess: store,
    onError: (e) => toastError(e, "Backup failed to start"),
  });
  const check = useMutation({
    mutationFn: planRegistryRestore,
    onSuccess: (p) => {
      if (p.push.length === 0) toast.success("The registry has every image of the newest backup");
      else setPlan(p);
    },
    onError: (e) => toastError(e, "Couldn't compare the backup with the registry"),
  });
  const restore = useMutation({
    mutationFn: restoreRegistryBackup,
    onSuccess: (b) => {
      store(b);
      setPlan(null);
    },
    onError: (e) => toastError(e, "Restore failed to start"),
  });

  if (query.isPending) return <Skeleton className="h-48 w-full rounded-md" />;
  if (query.isError) return <QueryErrorState what="registry backup" error={query.error} onRetry={() => void query.refetch()} />;

  const b = query.data;
  const busy = isBusy(b);
  const schedule = draft.schedule ?? b.schedule;
  const retention = draft.retentionDays ?? String(b.retentionDays);
  const days = /^\d+$/.test(retention.trim()) ? Number(retention) : undefined;
  const edited = schedule !== b.schedule || retention !== String(b.retentionDays);

  return (
    <>
      <form
        onSubmit={(e) => {
          e.preventDefault();
          if (days !== undefined) save.mutate({ schedule: schedule.trim(), retentionDays: days });
        }}
      >
        <SettingsSection
          id="registry-backup"
          title="Image registry"
          description="Copies the images your environments run to the backup bucket. Without it, a lost registry volume means rebuilding every app."
          actions={
            <Switch
              on={b.enabled}
              disabled={save.isPending || (!b.enabled && !b.storageConfigured)}
              onChange={(on) => save.mutate({ enabled: on })}
              label="Back up the image registry on a schedule"
            />
          }
          footerHint={
            !b.storageConfigured
              ? "Set up S3 storage below first."
              : b.enabled && b.nextRun
                ? `Next run ${new Date(b.nextRun).toLocaleString()}`
                : "Only new layers are uploaded."
          }
          footer={
            <>
              {b.backup && (
                <Button size="sm" type="button" variant="outline" disabled={busy || check.isPending} onClick={() => check.mutate()}>
                  {check.isPending ? "Checking…" : "Restore missing images"}
                </Button>
              )}
              <Button size="sm" type="button" variant="outline" disabled={busy || run.isPending || !b.storageConfigured} onClick={() => run.mutate()}>
                {busy ? "Running…" : "Back up now"}
              </Button>
              <Button size="sm" type="submit" disabled={!edited || days === undefined || save.isPending}>
                <Save className="h-3.5 w-3.5" />
                {save.isPending ? "Saving…" : "Save"}
              </Button>
            </>
          }
        >
          {b.enabled && !b.health.healthy && (
            <SettingsNotice tone="danger" title="Images are not being backed up">
              {b.health.detail}
            </SettingsNotice>
          )}
          <div className="grid grid-cols-1 gap-5 sm:grid-cols-2">
            <SettingsField label="Schedule" hint="Cron expression, in UTC." htmlFor="registry-backup-schedule">
              <Input
                id="registry-backup-schedule"
                className="font-mono"
                autoComplete="off"
                spellCheck={false}
                value={schedule}
                onChange={(e) => setDraft((d) => ({ ...d, schedule: e.target.value }))}
              />
            </SettingsField>
            <SettingsField
              label="Keep for (days)"
              hint="The newest three always stay. 0 keeps every backup."
              htmlFor="registry-backup-retention"
              error={days === undefined ? "Enter a whole number of days" : undefined}
            >
              <Input
                id="registry-backup-retention"
                className="font-mono"
                inputMode="numeric"
                aria-invalid={days === undefined}
                value={retention}
                onChange={(e) => setDraft((d) => ({ ...d, retentionDays: e.target.value }))}
              />
            </SettingsField>
          </div>
          {b.backup && <RunRow kind="backup" run={b.backup} />}
          {b.restore && <RunRow kind="restore" run={b.restore} />}
        </SettingsSection>
      </form>
      <ConfirmDialog
        open={plan !== null}
        title={plan ? `Restore ${plural(plan.push.length, "image")}?` : ""}
        body={
          plan && (
            <>
              <p>
                These are in the backup {plan.snapshot} and missing from the registry. Images that are there already stay as they
                are.
              </p>
              <ul className="mt-2 max-h-48 overflow-y-auto font-mono text-xs">
                {plan.push.map((i) => (
                  <li key={`${i.repo}:${i.tag}`} className="[overflow-wrap:anywhere]">
                    {i.repo}:{i.tag}
                  </li>
                ))}
              </ul>
            </>
          )
        }
        confirmLabel={restore.isPending ? "Starting…" : "Restore"}
        pending={restore.isPending}
        onConfirm={() => plan && restore.mutate(plan.snapshot)}
        onCancel={() => setPlan(null)}
      />
    </>
  );
}
