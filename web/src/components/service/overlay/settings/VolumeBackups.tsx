"use client";

import { useId, useRef, useState } from "react";
import { Download, RotateCcw } from "lucide-react";
import { toast } from "sonner";
import { Labeled } from "@/components/ui/labeled";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { ConfirmDialog } from "@/components/shared/ConfirmDialog";
import { CronPicker } from "@/components/shared/CronPicker";
import { StatusPill } from "@/components/ui/status-pill";
import {
  copyNote,
  isFinalPhase,
  restoreIntoError,
  useRestoreVolume,
  useRunVolumeBackup,
  useVolumeBackups,
  useVolumeJob,
  volumeBackupDownloadURL,
  volumeBadge,
  type VolumeBackup,
  type VolumeBackupState,
  type VolumeJob,
  type VolumeRef,
} from "@/features/services/volumeBackups";
import { formatBytes } from "@/features/project-overview/api";
import { relativeTime } from "@/lib/format";
import { toastError } from "@/lib/errors";
import { nightlySchedule } from "@/lib/nightly-schedule";
import type { KusoVolumeBackup } from "@/types/projects";
import { Callout, Field, SwitchField, WithSuffix, monoInputClass } from "./_primitives";

const DEFAULT_RETENTION_DAYS = 14;

// VolumeBackupSettings edits a volume's schedule. It is part of the Volumes
// card, so it saves with it.
export function VolumeBackupSettings({
  id,
  scheduleKey,
  value,
  onChange,
}: {
  id: string;
  // What the suggested schedule's minute is derived from.
  scheduleKey: string;
  value: KusoVolumeBackup | undefined;
  onChange: (next: KusoVolumeBackup) => void;
}) {
  const b: KusoVolumeBackup = value ?? { enabled: false };
  const on = b.enabled;
  const fallback = nightlySchedule(scheduleKey, 2, 60);
  return (
    <div className="space-y-3 border-t border-[var(--border-subtle)] pt-3">
      <SwitchField
        label="Scheduled backups"
        hint="Encrypted copies of this volume's files in the instance's backup bucket. Production only. Turning them on or off restarts nothing."
        on={on}
        stateLabel={on ? "On" : "Off"}
        onChange={(enabled) => onChange({ ...b, enabled, schedule: b.schedule || fallback })}
      />
      {on && (
        <>
          <div className="overflow-x-auto">
            <CronPicker value={b.schedule || fallback} onChange={(schedule) => onChange({ ...b, schedule })} />
          </div>
          <Field label="Keep for" hint="Older backups are deleted, except the newest three. 0 keeps them forever." htmlFor={`${id}-keep`}>
            <WithSuffix suffix="days">
              <Input
                id={`${id}-keep`}
                type="number"
                inputMode="numeric"
                min={0}
                value={b.retentionDays ?? DEFAULT_RETENTION_DAYS}
                onChange={(e) => onChange({ ...b, retentionDays: Math.max(0, Math.trunc(Number(e.target.value)) || 0) })}
                className={monoInputClass}
              />
            </WithSuffix>
          </Field>
          <SwitchField
            label="Stop the service during the copy"
            hint="For SQLite and other embedded databases. The service is down for as long as the copy takes, an hour at most."
            on={b.stopDuring ?? false}
            stateLabel={b.stopDuring ? "Stops" : "Keeps running"}
            onChange={(stopDuring) => onChange({ ...b, stopDuring })}
          />
        </>
      )}
    </div>
  );
}

function jobText(job: VolumeJob): string {
  const what = job.kind === "restore" ? "Restore" : "Backup";
  switch (job.phase) {
    case "Stopping":
      return `${what}: waiting for the service to stop`;
    case "Running":
      return `${what} running`;
    case "Succeeded":
      return job.into ? `Restored into ${job.into}. Add a volume with this name to mount it.` : `${what} finished`;
    case "Failed":
      return `${what} failed: ${job.message ?? "see the job's log"}`;
    default: {
      const _exhaustive: never = job.phase;
      return _exhaustive;
    }
  }
}

// VolumeBackupList shows a saved volume's stored backups, for the selected
// environment, with back up now, download and restore.
export function VolumeBackupList({
  volume,
  state,
  storageConfigured,
  existing,
  canWrite,
  canDownload,
}: {
  volume: VolumeRef;
  state: VolumeBackupState | undefined;
  storageConfigured: boolean;
  existing: readonly string[];
  canWrite: boolean;
  canDownload: boolean;
}) {
  const [open, setOpen] = useState(false);
  const [job, setJob] = useState<string | null>(null);
  const [restoring, setRestoring] = useState<VolumeBackup | null>(null);
  const list = useVolumeBackups(volume, open && storageConfigured);
  const status = useVolumeJob(volume, job);
  const run = useRunVolumeBackup(volume);
  const busy = run.isPending || (job !== null && !isFinalPhase(status.data?.phase) && !status.isError);

  return (
    <div className="space-y-3 border-t border-[var(--border-subtle)] pt-3">
      <div className="flex flex-wrap items-center gap-2">
        {state && <StatusPill status={volumeBadge(state)} variant="tinted" />}
        <span className="min-w-0 flex-1 basis-40 text-xs text-[var(--text-secondary)]">
          {state?.lastSuccessAt ? `Last backup ${relativeTime(state.lastSuccessAt)}` : state?.detail}
        </span>
        <Button
          type="button"
          size="xs"
          variant="outline"
          disabled={!canWrite || !storageConfigured || busy}
          title={
            !canWrite
              ? "Requires editor access on this project"
              : !storageConfigured
                ? "An admin has to set up backup storage in Settings → Backups first"
                : "Copy this volume to the backup bucket now"
          }
          onClick={() =>
            run.mutate(undefined, {
              onSuccess: (r) => {
                setJob(r.job);
                toast.success(r.stops ? "Backup started; the service stops while it runs" : "Backup started");
              },
              onError: (e) => toastError(e, "Couldn't start the backup"),
            })
          }
        >
          Back up now
        </Button>
        <Button type="button" size="xs" variant="ghost" aria-expanded={open} onClick={() => setOpen((v) => !v)}>
          {open ? "Hide backups" : "Show backups"}
        </Button>
      </div>
      {status.data && (
        <Callout tone={status.data.phase === "Failed" ? "danger" : "info"}>
          <span role="status">{jobText(status.data)}</span>
        </Callout>
      )}
      {status.isError && <Callout tone="danger">{status.error.message}</Callout>}
      {open && !storageConfigured && <Callout>Backup storage isn&apos;t set up. An admin can add it in Settings → Backups.</Callout>}
      {open && storageConfigured && (
        <StoredBackups
          volume={volume}
          items={list.data}
          error={list.isError ? list.error.message : null}
          canWrite={canWrite}
          canDownload={canDownload}
          busy={busy}
          onRestore={setRestoring}
        />
      )}
      <RestoreDialog
        volume={volume}
        item={restoring}
        existing={existing}
        onClose={() => setRestoring(null)}
        onStarted={(j) => {
          setRestoring(null);
          setJob(j);
        }}
      />
    </div>
  );
}

function StoredBackups({
  volume,
  items,
  error,
  canWrite,
  canDownload,
  busy,
  onRestore,
}: {
  volume: VolumeRef;
  items: VolumeBackup[] | undefined;
  error: string | null;
  canWrite: boolean;
  canDownload: boolean;
  busy: boolean;
  onRestore: (b: VolumeBackup) => void;
}) {
  if (error) return <Callout tone="warning">Couldn&apos;t list backups: {error}</Callout>;
  if (!items) return <p className="text-xs text-[var(--text-tertiary)]">Loading backups…</p>;
  if (items.length === 0) return <p className="text-xs text-[var(--text-tertiary)]">No backups stored yet.</p>;
  return (
    <ul className="max-h-80 overflow-y-auto rounded-md border border-[var(--border-subtle)]">
      {items.map((b) => {
        const note = copyNote(b);
        return (
          <li key={b.key} className="flex flex-wrap items-center gap-2 border-b border-[var(--border-subtle)] px-3 py-2 last:border-b-0">
            <div className="min-w-0 flex-1 basis-full text-[13px] text-[var(--text-primary)] sm:basis-0" title={b.key}>
              {relativeTime(b.when)}
              <span className="ml-2 text-xs text-[var(--text-tertiary)]">
                {formatBytes(b.size)}
                {b.kind !== "scheduled" && ` · ${b.kind}`}
              </span>
              {note && (
                <span className={b.consistency === "changed" && !b.stopped ? "ml-2 text-xs text-[var(--warning)]" : "ml-2 text-xs text-[var(--text-tertiary)]"}>
                  {note}
                </span>
              )}
            </div>
            {canDownload && (
              <Button
                size="xs"
                variant="ghost"
                nativeButton={false}
                title="Save this backup to your computer (recorded in the audit log)"
                render={<a href={volumeBackupDownloadURL(volume, b.key)} download />}
              >
                <Download className="h-3 w-3" />
                Download
              </Button>
            )}
            <Button
              type="button"
              size="xs"
              variant="outline"
              disabled={!canWrite || busy}
              title={canWrite ? undefined : "Requires editor access on this project"}
              onClick={() => onRestore(b)}
            >
              <RotateCcw className="h-3 w-3" />
              Restore…
            </Button>
          </li>
        );
      })}
    </ul>
  );
}

function RestoreDialog({
  volume,
  item,
  existing,
  onClose,
  onStarted,
}: {
  volume: VolumeRef;
  item: VolumeBackup | null;
  existing: readonly string[];
  onClose: () => void;
  onStarted: (job: string) => void;
}) {
  const [inPlace, setInPlace] = useState(false);
  const [into, setInto] = useState("");
  const [skipSnapshot, setSkipSnapshot] = useState(false);
  const restore = useRestoreVolume(volume);
  const suggested = `${volume.volume}-restored`;
  const name = into.trim() || suggested;
  const nameRef = useRef<HTMLInputElement>(null);
  const nameErrorId = useId();
  const nameError = inPlace ? null : restoreIntoError(name, existing);
  const close = () => {
    setInPlace(false);
    setInto("");
    setSkipSnapshot(false);
    onClose();
  };
  return (
    <ConfirmDialog
      open={item !== null}
      title="Restore this backup?"
      confirmLabel="Restore"
      destructive={inPlace}
      typeToConfirm={inPlace ? volume.volume : undefined}
      pending={restore.isPending}
      onCancel={close}
      onConfirm={() => {
        if (!item) return;
        if (nameError) {
          nameRef.current?.focus();
          return;
        }
        restore.mutate(
          inPlace ? { key: item.key, confirm: volume.volume, skipSnapshot } : { key: item.key, into: name },
          {
            onSuccess: (r) => {
              close();
              onStarted(r.job);
            },
            onError: (e) => toastError(e, "Restore failed to start"),
          },
        );
      }}
      body={
        item && (
          <div className="space-y-3">
            <fieldset className="space-y-2">
              <legend className="sr-only">Where to restore</legend>
              <label className="flex items-start gap-2">
                <input type="radio" name="volume-restore-target" className="mt-1" checked={!inPlace} onChange={() => setInPlace(false)} />
                <span>Into a new volume. Nothing in use is touched.</span>
              </label>
              <label className="flex items-start gap-2">
                <input type="radio" name="volume-restore-target" className="mt-1" checked={inPlace} onChange={() => setInPlace(true)} />
                <span>
                  In place. Every file in <span className="font-mono">{volume.volume}</span> is replaced and the service is stopped
                  while it runs.
                </span>
              </label>
            </fieldset>
            {inPlace ? (
              <label className="flex items-start gap-2 text-[var(--text-secondary)]">
                <input type="checkbox" className="mt-1" checked={skipSnapshot} onChange={(e) => setSkipSnapshot(e.target.checked)} />
                <span>Don&apos;t back up the current files first</span>
              </label>
            ) : (
              <div className="space-y-1">
                <Labeled label="New volume name">
                  <Input
                    ref={nameRef}
                    aria-invalid={nameError !== null}
                    aria-describedby={nameError ? nameErrorId : undefined}
                    placeholder={suggested}
                    value={into}
                    onChange={(e) => setInto(e.target.value)}
                    className={monoInputClass}
                    spellCheck={false}
                  />
                </Labeled>
                {nameError && <p id={nameErrorId} className="text-xs text-[var(--error)]">{nameError}</p>}
              </div>
            )}
          </div>
        )
      }
    />
  );
}
