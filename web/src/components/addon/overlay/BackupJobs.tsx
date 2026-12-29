"use client";

import { Callout } from "@/components/ui/callout";
import { isJobDone, useBackupJob, type BackupJob } from "@/features/addons";
import { describeError } from "@/lib/errors";
import { relativeTime } from "@/lib/format";

const NOUN: Record<string, string> = { restore: "Restore", backup: "Backup" };

// backupJobTitle: "Restore failed 2m ago", "Backup before a restore running".
export function backupJobTitle(j: BackupJob, into?: string): string {
  const noun =
    j.trigger === "pre-restore" ? "Backup before a restore" : (NOUN[j.kind ?? ""] ?? "Job") + (into ? ` into ${into}` : "");
  if (j.phase === "Failed") return `${noun} failed ${relativeTime(j.finishedAt || j.startedAt)}`;
  if (j.phase === "Succeeded") return `${noun} finished ${relativeTime(j.finishedAt)}`;
  return `${noun} running${j.startedAt ? `, started ${relativeTime(j.startedAt)}` : ""}`;
}

// BackupJobCallout says how one backup or restore job is going, and why it
// failed. `canRead`: the reason comes from the job's log, editors only.
export function BackupJobCallout({
  project,
  addon,
  job,
  canRead,
  into,
  addonKind,
  merged,
}: {
  project: string;
  addon: string;
  job: BackupJob;
  canRead: boolean;
  into?: string;
  addonKind?: string;
  // How this page started the restore; undefined when it didn't.
  merged?: boolean;
}) {
  const failed = job.phase === "Failed";
  const detail = useBackupJob(project, addon, job.name, canRead && failed);
  const why = detail.data?.message || job.message;
  return (
    <Callout
      tone={failed ? "danger" : isJobDone(job) ? "success" : "info"}
      role={failed ? "alert" : "status"}
      title={backupJobTitle(job, into)}
    >
      {failed ? (
        <>
          {why ? (
            <span className="block font-mono text-xs break-words whitespace-pre-wrap">{why}</span>
          ) : detail.isPending && canRead ? (
            "Reading why…"
          ) : detail.isError ? (
            describeError(detail.error, "The job's log couldn't be read.")
          ) : (
            "The job's log is gone."
          )}
          {job.kind === "restore" && (
            <span className="mt-1 block">
              A replace restore that fails can leave the data partly loaded, so check it before relying on it. A merge
              restore that fails changes nothing; if a migration added tables or views since the backup, restore with
              replace (the default).
            </span>
          )}
        </>
      ) : job.kind === "restore" && isJobDone(job) ? (
        restoreDoneText(addonKind, merged)
      ) : (
        <span className="font-mono text-xs">{job.name}</span>
      )}
    </Callout>
  );
}

// restoreDoneText: a restore that loads over what is there keeps what was
// made after the backup, so "loaded" alone read as a clean rollback.
// merged is undefined when the page didn't start the restore.
export function restoreDoneText(addonKind: string | undefined, merged: boolean | undefined): string {
  switch (addonKind) {
    case "postgres":
      if (merged === false) return "The database now holds what the backup held.";
      if (merged) return "The data was loaded. Tables and rows made after this backup are still there.";
      return "The data was loaded. After a merge restore, tables and rows made after this backup are still there.";
    case "mysql":
      return "The data was loaded. Tables the backup doesn\u2019t hold are still there.";
    case "mongodb":
      return "The data was loaded. Collections the backup doesn\u2019t hold are still there.";
    case "clickhouse":
      return "The data was loaded. Tables the backup doesn\u2019t hold are still there.";
    case "meilisearch":
      return "The data was loaded. Indexes the backup doesn\u2019t hold are still there.";
    case "nats":
      return "The data was loaded. Streams the backup doesn\u2019t hold are still there.";
    case "redpanda":
      return "The data was loaded. Topics the backup doesn\u2019t hold are still there.";
    case "rabbitmq":
      return "Queues, exchanges, users and policies are back. Messages aren\u2019t part of a backup.";
  }
  return "The data was loaded.";
}

// FollowedRestore tracks a restore this page started into another addon,
// whose job belongs to that addon.
export function FollowedRestore({
  project,
  into,
  job,
  canRead,
  addonKind,
  merged,
}: {
  project: string;
  into: string;
  job: string;
  canRead: boolean;
  addonKind?: string;
  merged?: boolean;
}) {
  const q = useBackupJob(project, into, job);
  if (q.isError) {
    return (
      <Callout tone="warning" title={`Couldn't follow the restore into ${into}`}>
        {describeError(q.error, "The job couldn't be read.")}
      </Callout>
    );
  }
  return (
    <BackupJobCallout
      project={project}
      addon={into}
      job={q.data ?? { name: job, kind: "restore", phase: "Running" }}
      canRead={canRead}
      into={into}
      addonKind={addonKind}
      merged={merged}
    />
  );
}
