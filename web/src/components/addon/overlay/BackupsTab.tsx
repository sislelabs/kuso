"use client";

import { QueryErrorState } from "@/components/shared/QueryErrorState";
import { Select } from "@/components/ui/select";
import { useEffect, useState } from "react";
import { useQueryClient, useMutation } from "@tanstack/react-query";
import { RotateCcw, Download } from "lucide-react";
import { Callout } from "@/components/ui/callout";
import {
  downloadStoredBackup,
  useAddonBackups,
  useBackupJobs,
  jobsToShow,
  isPreRestoreBackup,
  preRestoreNote,
  addonBackupsQueryKey,
  backupSummary,
  backupsListState,
  isBackupsNotConfigured,
  partialBackupNote,
} from "@/features/addons";
import {
  useAddons,
  restoreBackup,
  downloadAddonBackup,
  updateAddon,
  type BackupObject,
} from "@/features/projects";
import type { KusoAddon } from "@/types/projects";
import { Button } from "@/components/ui/button";
import { SaveButton } from "@/components/shared/SaveButton";
import { ConfirmDialog } from "@/components/shared/ConfirmDialog";
import { Input } from "@/components/ui/input";
import { Badge } from "@/components/ui/badge";
import { Switch } from "@/components/ui/switch";
import { Skeleton } from "@/components/ui/skeleton";
import { cn } from "@/lib/utils";
import { CronPicker } from "@/components/shared/CronPicker";
import { addonDraftKey, useAddonOverlayDirty } from "@/components/addon/AddonOverlay";
import { useStoredForm } from "@/lib/use-stored-form";
import { useCanOnProject, Perms, useNoWriteReason } from "@/features/auth";
import { PitrSection } from "./PitrSection";
import { BackupJobCallout, FollowedRestore } from "./BackupJobs";
import { noPreRestoreCopy } from "./preRestoreCopy";
import { toast } from "sonner";
import { toastError } from "@/lib/errors";
import { parseCron } from "@/lib/cron-next";
import { nightlySchedule } from "@/lib/nightly-schedule";
import { relativeTime } from "@/lib/format";
import { ENV_GROUP_LABEL } from "@/lib/env-group";

// addonCRName + addonShort mirror the server's CRName/ShortName
// helpers so we can map between "<project>-<addon>" CR names and the
// short user-facing names.
function addonCRName(project: string, addon: string): string {
  return addon.startsWith(project + "-") ? addon : `${project}-${addon}`;
}
function addonShort(project: string, name: string): string {
  const prefix = project + "-";
  return name.startsWith(prefix) ? name.slice(prefix.length) : name;
}

function tail(key: string): string {
  const i = key.lastIndexOf("/");
  return i >= 0 ? key.slice(i + 1) : key;
}

function formatBytes(n: number): string {
  if (!n) return "0 B";
  const units = ["B", "KiB", "MiB", "GiB", "TiB"];
  let i = 0;
  let v = n;
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024;
    i++;
  }
  return v.toFixed(v >= 100 ? 0 : 1) + " " + units[i];
}

// An s3 addon's backup is a snapshot prefix, not one file.
const isSnapshot = (key: string) => key.endsWith("/");

// DownloadBackupButton triggers an on-demand dump of the addon straight
// to the browser — no S3 config required. Rendered in every branch of the
// tab (including the "backups not set up" error state), since its whole
// point is to work when scheduled backups aren't configured. Only shown
// for kinds the server can dump: postgres + s3.
function DownloadBackupButton({
  project,
  addon,
  kind,
}: {
  project: string;
  addon: string;
  kind?: string;
}) {
  const [busy, setBusy] = useState(false);
  const canDownload = useCanOnProject(project, Perms.SecretsRead);
  if (kind !== "postgres" && kind !== "s3" && kind !== "minio") return null;
  return (
    <Button
      size="sm"
      variant="outline"
      disabled={busy || !canDownload}
      disabledReason={canDownload ? undefined : "Requires admin access on this project"}
      title="Dump the database right now and save it to this computer. Doesn't need S3."
      onClick={async () => {
        setBusy(true);
        try {
          await downloadAddonBackup(project, addon);
        } catch (e) {
          toastError(e, "Download failed");
        } finally {
          setBusy(false);
        }
      }}
    >
      <Download className="h-3 w-3" />
      {busy ? "Preparing…" : "Download fresh dump"}
    </Button>
  );
}

// BackupsHeader's meta line is the same backupSummary sentence the
// Overview tile shows. "Back up now" lives only in the overlay header.
function BackupsHeader({
  project,
  addon,
  kind,
  meta,
}: {
  project: string;
  addon: string;
  kind?: string;
  meta?: React.ReactNode;
}) {
  return (
    <header className="flex flex-wrap items-center justify-between gap-3">
      <div className="min-w-0">
        <h2 className="font-heading text-sm font-semibold tracking-tight">Backups</h2>
        {meta && <p className="mt-0.5 text-xs text-[var(--text-tertiary)]">{meta}</p>}
      </div>
      <div className="flex flex-wrap items-center gap-2">
        <DownloadBackupButton project={project} addon={addon} kind={kind} />
      </div>
    </header>
  );
}

// The list endpoint caps at 200 objects (handlers/backups.go); hitting
// the cap means older ones were cut off.
const BACKUP_LIST_CAP = 200;

const RESTORE_NOTES: Record<string, string> = {
  clickhouse: "Tables the backup holds are dropped and loaded again, others stay. Stop the apps that write to it first.",
  meilisearch: "Each index is replaced once its copy is complete. Indexes the backup doesn't hold stay.",
  nats: "Streams the backup holds are deleted and loaded again, with their consumers. Others stay.",
  redpanda:
    "Topics the backup holds are deleted and loaded again, with their consumer groups' positions. Stop every producer and consumer first.",
  rabbitmq: "Queues, exchanges, users and policies that are missing are made again. Messages aren't part of a backup.",
};

export function BackupsTab({ project, addon }: { project: string; addon: string }) {
  const qc = useQueryClient();
  // One useAddons call drives both the schedule editor (this addon's
  // current backup config) and the cross-restore picker (sibling
  // addons of its kind). Avoid double-fetching the same query key.
  const allAddons = useAddons(project);
  const thisAddon = (allAddons.data ?? []).find(
    (a) => a.metadata.name === addonCRName(project, addon),
  );
  const list = useAddonBackups(project, addon);
  const summary = backupSummary(thisAddon, backupsListState(list));
  // Restore + schedule edits are addons:write mutations; viewers get
  // the buttons disabled with a hint instead of a post-click 403.
  const canWrite = useCanOnProject(project, Perms.AddonsWrite, thisAddon?.metadata.labels?.[ENV_GROUP_LABEL]);
  const noWrite = useNoWriteReason(project, thisAddon?.metadata.labels?.[ENV_GROUP_LABEL]);
  const jobs = useBackupJobs(project, addon);
  // A restore into another addon is that addon's job, so it's followed by
  // name; one into this addon is in `jobs`.
  const [elsewhere, setElsewhere] = useState<{ job: string; into: string } | null>(null);
  // Whether each restore this page started kept newer data (merge), by job.
  const [mergedJobs, setMergedJobs] = useState<ReadonlyMap<string, boolean>>(new Map());
  const restore = useMutation({
    mutationFn: ({ key, into, confirm, replace }: { key: string; into?: string; confirm?: string; replace?: boolean }) =>
      // In-place restore (no `into`) is destructive; the server requires
      // `confirm` to echo the addon name. We forward exactly what the
      // user typed in the dialog — auto-supplying it here would defeat
      // the server's type-the-name safeguard.
      restoreBackup(project, addon, key, into, confirm, replace),
    onSuccess: (res, vars) => {
      if (res.warning) toast.warning("Restore started", { description: res.warning });
      else toast.success("Restore started");
      setElsewhere(vars.into ? { job: res.job, into: vars.into } : null);
      setMergedJobs((m) => new Map(m).set(res.job, !vars.replace));
      setConfirmKey(null);
      qc.invalidateQueries({ queryKey: addonBackupsQueryKey(project, addon) });
    },
    onError: (e) => toastError(e, "Restore failed"),
  });
  const [confirmKey, setConfirmKey] = useState<string | null>(null);
  const hasSchedule = !!thisAddon?.spec.backup?.schedule;
  const sharedInstance = thisAddon?.spec.useInstanceAddon;
  // A database on the shared instance postgres is dumped by that addon's
  // job; the chart renders no CronJob for it, so a schedule here would
  // save and silently never run.
  const schedule = !thisAddon && allAddons.isError ? (
    <QueryErrorState what="the backup schedule" error={allAddons.error} onRetry={() => void allAddons.refetch()} />
  ) : sharedInstance ? (
    <Callout tone="info" title={`Backed up with ${sharedInstance}`}>
      This database lives on the shared instance database <span className="font-mono text-xs">{sharedInstance}</span>,
      which dumps it on its own schedule. Those backups are listed below.
    </Callout>
  ) : (
    <>
      <BackupScheduleEditor project={project} addon={addon} thisAddon={thisAddon} canWrite={canWrite} noWrite={noWrite} />
      {thisAddon?.spec.kind === "postgres" && <PitrSection project={project} addon={addon} canWrite={canWrite} noWrite={noWrite} />}
    </>
  );
  const canDownload = useCanOnProject(project, Perms.SecretsRead);
  const [downloading, setDownloading] = useState<string | null>(null);
  const download = async (key: string) => {
    setDownloading(key);
    try {
      await downloadStoredBackup(project, addon, key);
    } catch (e) {
      toastError(e, "Download failed");
    } finally {
      setDownloading(null);
    }
  };
  // Same-kind siblings are the cross-restore targets.
  const siblingAddons = (allAddons.data ?? []).filter(
    (a) => a.metadata.name !== addonCRName(project, addon) && a.spec.kind === thisAddon?.spec.kind,
  );

  const jobStates = (
    <>
      {elsewhere && (
        <FollowedRestore
          project={project}
          into={elsewhere.into}
          job={elsewhere.job}
          canRead={canWrite}
          addonKind={thisAddon?.spec.kind}
          merged={mergedJobs.get(elsewhere.job)}
        />
      )}
      {jobsToShow(jobs.data ?? []).map((j) => (
        <BackupJobCallout
          key={j.name}
          project={project}
          addon={addon}
          job={j}
          canRead={canWrite}
          addonKind={thisAddon?.spec.kind}
          merged={mergedJobs.get(j.name)}
        />
      ))}
    </>
  );

  if (list.isPending) {
    return (
      <div className="space-y-4 p-5">
          {schedule}
        <BackupsHeader project={project} addon={addon} kind={thisAddon?.spec.kind} meta="Reading the list from the backup storage…" />
        <Skeleton className="h-24" />
      </div>
    );
  }
  if (list.isError) {
    const msg = list.error instanceof Error ? list.error.message : "load failed";
    // Only the "not configured" 503 is the setup hint; any other error
    // (bad credentials, unreachable endpoint) is a real outage.
    const noS3 = isBackupsNotConfigured(list.error);
    return (
      <div className="space-y-4 p-5">
        {jobStates}
        {schedule}
        <BackupsHeader project={project} addon={addon} kind={thisAddon?.spec.kind} meta={summary.sentence} />
        {noS3 ? (
          <Callout tone="info" title="Off-site backups aren't set up yet">
            Add S3 credentials in{" "}
            <a href="/settings/backups" className="text-[var(--link)] underline underline-offset-2">
              Settings → Backups
            </a>{" "}
            (admin), then turn on a schedule above. You can still download a fresh dump any time.
          </Callout>
        ) : (
          <Callout tone="warning" title="The backup storage didn't answer">
            kuso couldn&apos;t list the stored backups. Check the S3 endpoint and credentials in{" "}
            <a href="/settings/backups" className="text-[var(--link)] underline underline-offset-2">
              Settings → Backups
            </a>
            . Scheduled backups fail too until it answers; a fresh dump can still be downloaded.
            <details className="mt-2">
              <summary className="cursor-pointer text-xs text-[var(--text-secondary)]">Details</summary>
              <p className="mt-1 break-words font-mono text-xs text-[var(--text-secondary)]">{msg}</p>
            </details>
            <div className="mt-2">
              <Button size="sm" variant="secondary" onClick={() => void list.refetch()} disabled={list.isFetching}>
                {list.isFetching ? "Trying…" : "Try again"}
              </Button>
            </div>
          </Callout>
        )}
      </div>
    );
  }

  const items = list.data ?? [];
  if (items.length === 0) {
    return (
      <div className="space-y-4 p-5">
        {jobStates}
        {schedule}
        <BackupsHeader project={project} addon={addon} kind={thisAddon?.spec.kind} meta={summary.sentence} />
        <p className="rounded-xl border border-dashed border-[var(--border-default)] bg-[var(--bg-secondary)]/60 p-6 text-center text-sm text-[var(--text-secondary)]">
          {!thisAddon
            ? "No backups yet."
            : hasSchedule || sharedInstance
            ? "No backups yet. The first one lands when the schedule fires, or use Back up now at the top."
            : "No backups yet. Turn on a schedule above to back up to S3 automatically."}
        </p>
      </div>
    );
  }
  // Newest first.
  const sorted = [...items].sort((a, b) => (b.when ?? "").localeCompare(a.when ?? ""));

  return (
    <div className="space-y-4 p-5">
      {jobStates}
      {schedule}
      <BackupsHeader
        project={project}
        addon={addon}
        kind={thisAddon?.spec.kind}
        meta={`${summary.sentence} · ${items.length} in S3, newest first`}
      />
      {items.length >= BACKUP_LIST_CAP && (
        <p className="text-xs text-[var(--text-tertiary)]">
          Showing the newest {BACKUP_LIST_CAP} objects; older backups are in the bucket but not listed.
        </p>
      )}
      <ul className="overflow-hidden rounded-md border border-[var(--border-subtle)] bg-[var(--bg-secondary)]">
        {sorted.map((b) => (
          <li
            key={b.key}
            className="flex items-center gap-3 border-b border-[var(--border-subtle)] px-3 py-2 last:border-b-0"
          >
            <div className="min-w-0 flex-1">
              <div className="text-sm text-[var(--text-primary)]" title={b.when}>
                {b.when ? relativeTime(b.when) : "Unknown time"}
                {!isSnapshot(b.key) && (
                  <span className="ml-2 text-xs text-[var(--text-tertiary)]">{formatBytes(b.size)}</span>
                )}
                {(b.kind === "pre-restore" || isPreRestoreBackup(b.when, jobs.data ?? [])) && (
                  <Badge variant="outline" className="ml-2">
                    Before a restore
                  </Badge>
                )}
              </div>
              {b.kind === "pre-restore" && (
                <div className="mt-0.5 text-xs text-[var(--text-secondary)]">{preRestoreNote(b)}</div>
              )}
              <div className="mt-0.5 truncate font-mono text-xs text-[var(--text-tertiary)]" title={b.key}>
                {tail(b.key.replace(/\/$/, ""))}
              </div>
            </div>
            {canDownload && !isSnapshot(b.key) && (
              <Button
                size="sm"
                variant="ghost"
                disabled={downloading !== null}
                title="Save this backup to your computer (recorded in the audit log)"
                onClick={() => void download(b.key)}
              >
                <Download className="h-3 w-3" />
                {downloading === b.key ? "Downloading…" : "Download"}
              </Button>
            )}
            <Button
              size="sm"
              variant="outline"
              disabled={restore.isPending || !canWrite}
              title={canWrite ? "Overwrite the data with this backup" : noWrite}
              onClick={() => setConfirmKey(b.key)}
              className="border-[var(--error)]/40 text-[var(--error)] hover:border-[var(--error)]/70 hover:bg-[var(--error-subtle)] hover:text-[var(--error)]"
            >
              <RotateCcw className="h-3 w-3" />
              Restore…
            </Button>
          </li>
        ))}
      </ul>
      <ConfirmRestore
        item={sorted.find((b) => b.key === confirmKey) ?? null}
        pending={restore.isPending}
        sourceAddon={addon}
        sourceName={addonShort(project, addon)}
        kind={thisAddon?.spec.kind}
        siblings={siblingAddons.map((a) => addonShort(project, a.metadata.name))}
        noCopy={(name) => noPreRestoreCopy((allAddons.data ?? []).find((a) => a.metadata.name === addonCRName(project, name)))}
        onCancel={() => setConfirmKey(null)}
        onConfirm={(key, into, confirm, replace) => {
          // The dialog stays open (pending) until the server accepts the
          // job, so a rejected restore shows its error in context.
          restore.mutate({ key, into, confirm, replace });
        }}
      />
    </div>
  );
}

function ConfirmRestore({
  item,
  pending,
  sourceAddon,
  sourceName,
  kind,
  siblings,
  noCopy,
  onCancel,
  onConfirm,
}: {
  item: BackupObject | null;
  pending: boolean;
  // The API name, and the short name to show.
  sourceAddon: string;
  sourceName: string;
  kind?: string;
  siblings: string[];
  // Why a restore into the named addon saves no copy first; null when it does.
  noCopy: (name: string) => string | null;
  onCancel: () => void;
  onConfirm: (key: string, into?: string, confirm?: string, replace?: boolean) => void;
}) {
  const [target, setTarget] = useState<string>("");
  // Postgres defaults to a clean restore (empty the database, then load):
  // the server saves a copy of what's there first, so it can be undone.
  // Keeping newer tables is the Advanced choice.
  const [merge, setMerge] = useState(false);
  const [advanced, setAdvanced] = useState(false);
  const replace = kind === "postgres" && !merge;
  const inPlace = target === "";
  // Reset to in-place every time a new backup is picked so the user
  // explicitly opts into the cross-database path each time.
  useEffect(() => {
    if (item) {
      setTarget("");
      setMerge(false);
      setAdvanced(false);
    }
  }, [item]);
  const into = target || sourceName;
  const uncopied = noCopy(into);
  const backupName = item ? tail(item.key.replace(/\/$/, "")) : "";
  return (
    <ConfirmDialog
      open={item !== null}
      title="Restore this backup?"
      body={
        item && (
          <div className="space-y-2">
            <p>
              {uncopied ? (
                <>
                  {replace ? (
                    <>
                      kuso replaces everything in <span className="font-mono">{into}</span> with{" "}
                      <span className="font-mono">{backupName}</span>.
                    </>
                  ) : (
                    <>
                      kuso loads <span className="font-mono">{backupName}</span> into{" "}
                      <span className="font-mono">{into}</span>.
                    </>
                  )}{" "}
                  <strong>No copy of {into} is saved first</strong>: {uncopied}. To be able to undo this, back it up before
                  restoring.
                </>
              ) : kind === "postgres" && !merge ? (
                <>
                  kuso first saves a copy of <span className="font-mono">{into}</span> as it is now (listed as
                  &ldquo;Before a restore&rdquo;), then replaces everything in it with{" "}
                  <span className="font-mono">{tail(item.key.replace(/\/$/, ""))}</span>. If it goes wrong, restore that
                  copy.
                </>
              ) : (
                <>
                  kuso first saves a copy of <span className="font-mono">{into}</span> as it is now, then loads{" "}
                  <span className="font-mono">{tail(item.key.replace(/\/$/, ""))}</span> into it.
                </>
              )}
            </p>
            {(kind === "redis" || kind === "valkey") && (
              <p className="text-[var(--text-tertiary)]">
                Every key is removed and the backup&apos;s keys are loaded. Stop the apps that write to it first.
              </p>
            )}
            {kind === "mongodb" && (
              <p className="text-[var(--text-tertiary)]">
                Every database in the backup is restored, with its users. Collections the backup doesn&apos;t hold stay.
              </p>
            )}
            {kind === "mysql" && (
              <p className="text-[var(--text-tertiary)]">Tables the backup doesn&apos;t hold stay.</p>
            )}
            {kind && RESTORE_NOTES[kind] && <p className="text-[var(--text-tertiary)]">{RESTORE_NOTES[kind]}</p>}
            {kind === "s3" && (
              <p className="text-[var(--text-tertiary)]">
                Objects of the same name are replaced, others stay. Object tags and older versions aren&apos;t part of a
                backup.
              </p>
            )}
            {(siblings.length > 0 || kind === "postgres") && (
              <button
                type="button"
                aria-expanded={advanced}
                onClick={() => setAdvanced((v) => !v)}
                className="text-xs font-medium text-[var(--text-secondary)] underline-offset-2 hover:text-[var(--text-primary)] hover:underline"
              >
                {advanced ? "Hide advanced" : "Advanced"}
              </button>
            )}
            {advanced && (
              <div className="space-y-2 rounded-md border border-[var(--border-subtle)] p-2.5">
                {siblings.length > 0 && (
                  <label className="block space-y-1">
                    <span className="text-xs text-[var(--text-secondary)]">Restore into</span>
                    <Select
                      size="sm"
                      id="restore-target"
                      aria-label="Restore into"
                      value={target}
                      onChange={(e) => setTarget(e.target.value)}
                      className="font-mono"
                    >
                      <option value="">{sourceName} (this database)</option>
                      {siblings.map((s) => (
                        <option key={s} value={s}>
                          {s}
                        </option>
                      ))}
                    </Select>
                  </label>
                )}
                {kind === "postgres" && (
                  <label className="flex items-start gap-2 text-[var(--text-secondary)]">
                    <input type="checkbox" className="mt-0.5" checked={merge} onChange={(e) => setMerge(e.target.checked)} />
                    <span>
                      Merge instead: keep tables and rows added since this backup next to the restored data. A restore
                      that would have to replace something they depend on fails and changes nothing.
                    </span>
                  </label>
                )}
                {!inPlace && (
                  <p className="text-[var(--text-tertiary)]">
                    {sourceName} is left untouched; {target} gets this backup&apos;s data.
                  </p>
                )}
              </div>
            )}
            <p className="text-[var(--error)]">
              {kind === "postgres" && merge
                ? `What the backup holds replaces the same data in ${into}; tables and rows added since stay.`
                : `The current data in ${into} is replaced.`}
            </p>
          </div>
        )
      }
      confirmLabel={`Restore into ${target || sourceName}`}
      // Both paths overwrite the target, so both need it typed; the server
      // enforces it too.
      typeToConfirm={target || sourceName}
      destructive
      pending={pending}
      onConfirm={() => {
        if (item) onConfirm(item.key, target || undefined, target || sourceAddon, replace);
      }}
      onCancel={onCancel}
    />
  );
}

// BackupScheduleEditor lets the user enable / change / disable the
// per-addon backup CronJob. Schedule = cron expression; retentionDays
// = N days after which the cronjob's prune step deletes old objects
// (0 = keep forever). PATCHes the addon CR via /api/.../addons/{a}.
function BackupScheduleEditor({
  project,
  addon,
  thisAddon,
  canWrite,
  noWrite,
}: {
  project: string;
  addon: string;
  thisAddon?: KusoAddon;
  // addons:write gate, resolved by the parent tab. Saving the
  // schedule PATCHes the addon CR — viewers see the current config
  // but can't submit changes.
  canWrite: boolean;
  noWrite: string;
}) {
  const qc = useQueryClient();
  const kind = thisAddon?.spec.kind ?? "";
  const initialSchedule = thisAddon?.spec.backup?.schedule ?? "";
  const initialRetention = thisAddon?.spec.backup?.retentionDays ?? 14;
  const { form, setForm, reset, draft, markSaved } = useStoredForm(
    { enabled: initialSchedule.trim() !== "", schedule: initialSchedule, retention: String(initialRetention) },
    addonDraftKey(project, addon, "backup-schedule"),
  );
  const { enabled, retention } = form;
  const setSchedule = (schedule: string) => setForm((cur) => ({ ...cur, schedule }));

  const trimmed = enabled ? form.schedule.trim() : "";
  const scheduleValid = !enabled || parseCron(trimmed) !== null;
  const retentionNum = Number(retention);
  // An emptied field parses as 0 ("keep forever"); make it a typo instead.
  const retentionValid =
    retention.trim() !== "" && Number.isInteger(retentionNum) && retentionNum >= 0 && retentionNum <= 3650;

  const dirty =
    trimmed !== initialSchedule.trim() || retentionNum !== initialRetention;
  useAddonOverlayDirty("backup-schedule", dirty && canWrite, { onDiscard: reset, draft });

  const save = useMutation({
    mutationFn: async () => {
      await updateAddon(project, addon, {
        backup: { schedule: trimmed, retentionDays: retentionNum },
      });
      markSaved(form);
    },
    onSuccess: () => {
      toast.success(
        trimmed === ""
          ? "Backups disabled"
          : `Schedule saved: ${trimmed} (retain ${retentionNum}d)`,
      );
      qc.invalidateQueries({ queryKey: ["projects", project, "addons"] });
      qc.invalidateQueries({ queryKey: addonBackupsQueryKey(project, addon) });
    },
    onError: (e) => toastError(e, "Save failed"),
  });

  return (
    <section className="rounded-md border border-[var(--border-subtle)] bg-[var(--bg-secondary)] p-4">
      <header className="mb-3 flex items-center justify-between">
        <h2 className="font-heading text-sm font-semibold tracking-tight">Schedule</h2>
        <Badge variant={enabled ? "success" : "neutral"}>{enabled ? "On" : "Off"}</Badge>
      </header>

      <div className="space-y-3">
        <div className="space-y-2">
          <div className="flex items-center gap-2 text-sm">
            <Switch
              on={enabled}
              labelledBy="backup-schedule-label"
              disabled={!canWrite}
              onChange={(on) =>
                // Turning it back on hands back the last good schedule, or a
                // nightly one the first time.
                setForm((cur) => ({
                  ...cur,
                  enabled: on,
                  schedule: on ? initialSchedule || nightlySchedule(`${project}/${addon}`, 3) : cur.schedule,
                }))
              }
            />
            <span id="backup-schedule-label">Back up to S3 on a schedule</span>
          </div>
          {enabled && (
            <CronPicker value={form.schedule} onChange={setSchedule} />
          )}
          {!scheduleValid && (
            <p className="text-xs text-[var(--error)]">
              Custom cron must be 5 fields (e.g. <code>0 3 * * *</code>).
            </p>
          )}
        </div>

        {enabled && (
        <div className="space-y-1">
          <label htmlFor="backup-retention" className="block text-xs font-medium text-[var(--text-secondary)]">
            Keep backups for (days)
          </label>
          <Input
            id="backup-retention"
            type="number"
            min={0}
            max={3650}
            value={retention}
            onChange={(e) => setForm((cur) => ({ ...cur, retention: e.target.value }))}
            className={cn(
              "h-8 w-24 font-mono text-xs",
              !retentionValid && "border-[var(--error)]/60",
            )}
          />
          <p className="text-xs text-[var(--text-tertiary)]">
            {retentionNum === 0
              ? "0 keeps every backup forever."
              : `Each run deletes backups older than ${retentionNum} day${retentionNum === 1 ? "" : "s"} from S3. 0 keeps them forever.`}
          </p>
        </div>
        )}

        {enabled && partialBackupNote(kind) && (
          <p className="text-xs text-[var(--text-tertiary)]">{partialBackupNote(kind)}</p>
        )}

        <div className="flex items-center justify-end gap-2 pt-1">
          {dirty && (
            <Button
              variant="ghost"
              size="sm"
              type="button"
              onClick={reset}
              disabled={save.isPending}
            >
              Discard
            </Button>
          )}
          <SaveButton
            dirty={dirty}
            saving={save.isPending}
            onClick={() => save.mutate()}
            blockedReason={
              !canWrite
                ? noWrite
                : !scheduleValid
                  ? "Fix the schedule first"
                  : !retentionValid
                    ? "Fix the retention first"
                    : undefined
            }
          />
        </div>
      </div>
    </section>
  );
}
