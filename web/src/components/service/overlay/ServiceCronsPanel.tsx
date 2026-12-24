"use client";

import { useRef, useState } from "react";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { Labeled } from "@/components/ui/labeled";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Skeleton } from "@/components/ui/skeleton";
import { addCron, deleteCron, syncCron, useCronSource, useRunCronNow, useServiceCrons, useCanChangeService } from "@/features/services";
import { useCanOnProject, Perms } from "@/features/auth";
import { ChevronRight, Clock, ExternalLink, Pencil, Play, Plus, Trash2, RefreshCw, X } from "lucide-react";
import { toast } from "sonner";
import { formatCommand, parseCommand, requireCommand } from "@/lib/command";
import { toastError } from "@/lib/errors";
import { CommandPreview } from "@/components/shared/CommandPreview";
import { CronRunChip, CronRuns, cronRunSummary } from "@/components/cron/CronRuns";
import { EditCronDialog } from "@/components/cron/EditCronDialog";
import { cronPath, type KusoCron } from "@/features/services/api";
import { CronPicker } from "@/components/shared/CronPicker";
import { useOverlayDirty } from "../workspace/dirtyContext";
import { CronPolicyFields } from "@/components/cron/CronPolicyFields";
import { policyCreateFields, policyForm } from "@/components/cron/cronPatch";
import { describeCron } from "@/lib/format-time";
import { scheduleTitle } from "@/lib/cron-next";
import { cn } from "@/lib/utils";
import { ConfirmDialog } from "@/components/shared/ConfirmDialog";
import { EmptyState } from "@/components/shared/EmptyState";
import { StatusChip } from "@/components/ui/status-chip";
import { QueryErrorState } from "@/components/shared/QueryErrorState";
import { ScrollX } from "@/components/ui/scroll-x";
import { ProductionGateNote } from "@/components/shared/ProductionGateNote";

interface Props {
  project: string;
  service: string;
  // The environment the page shows, and whether crons run in it: they run
  // in the service's main environment, never in a named or preview one.
  env: string;
  runsHere: boolean;
  // defaultAdding=true makes the panel mount with the create form
  // already expanded — used when the user arrived here via the
  // canvas right-click "Add cron…" menu item, so they don't have to
  // click the "Add cron" button after just clicking "Add cron…".
  defaultAdding?: boolean;
}

// ServiceCronsPanel — list + create + delete + sync crons attached to
// this service. The CRD's `service` field is the FQN
// (`<project>-<short>`) but the user only sees the cron's short name.
// The server resolves the parent's image + envFromSecrets at create
// time so every cron run has the same connection envs as the live
// service pod. "Sync" re-resolves after a redeploy so the cron picks
// up the new image.
export function ServiceCronsPanel({ project, service, env, runsHere, defaultAdding }: Props) {
  const qc = useQueryClient();
  // Delete/sync are editor-level; creating a service cron mounts the
  // service's secrets, so the server requires secrets:read (admin).
  const canWrite = useCanChangeService(project, service);
  const canRun = useCanOnProject(project, Perms.Deploy);
  const canCreate = useCanOnProject(project, Perms.SecretsRead);
  const [adding, setAdding] = useState(!!defaultAdding && canCreate);
  const addRef = useRef<HTMLButtonElement>(null);
  const closeForm = () => {
    setAdding(false);
    addRef.current?.focus();
  };

  // Shared with the overlay shell's tab-visibility logic: same query
  // key + queryFn, so opening the Crons tab doesn't double-fetch the
  // list the shell already grabbed to decide whether to show the tab.
  const list = useServiceCrons(project, service);

  return (
    <div className="space-y-3">
      {!canWrite && <ProductionGateNote project={project} />}
      <header className="flex items-center justify-between">
        <div>
          <h2 className="text-sm font-semibold text-[var(--text-primary)]">Crons</h2>
          <p className="text-xs text-[var(--text-secondary)]">
            Recurring jobs that run the parent service&apos;s image with a custom command.
          </p>
        </div>
        {/* Stays mounted while the form is open so focus has somewhere to
            come back to. */}
        {canCreate && (
          <Button ref={addRef} size="sm" variant="outline" aria-expanded={adding} onClick={() => setAdding(true)}>
            <Plus className="h-3.5 w-3.5" /> Add cron
          </Button>
        )}
      </header>

      {!runsHere && (
        <p className="rounded-md border border-[var(--warning)]/40 bg-[var(--warning-subtle)] px-3 py-2 text-[13px] text-[var(--text-primary)]">
          Crons run in production, with production&apos;s variables and data. None run in {env}.
        </p>
      )}

      {adding && (
        <CronCreateForm
          project={project}
          service={service}
          onClose={closeForm}
          onCreated={() => {
            closeForm();
            qc.invalidateQueries({
              queryKey: ["projects", project],
            });
          }}
        />
      )}

      {list.isPending ? (
        <Skeleton className="h-24 w-full" />
      ) : list.isError ? (
        <QueryErrorState what="crons" error={list.error} onRetry={() => void list.refetch()} />
      ) : (list.data ?? []).length === 0 ? (
        adding ? null : (
          <EmptyState
            size="sm"
            title="No crons yet"
            description={canCreate ? undefined : "Adding a cron requires the admin role."}
          />
        )
      ) : (
        <ul className="divide-y divide-[var(--border-subtle)] rounded-md border border-[var(--border-subtle)]">
          {(list.data ?? []).map((c) => (
            <CronRow key={c.metadata.name} project={project} service={service} cron={c} canWrite={canWrite} canRun={canRun} />
          ))}
        </ul>
      )}
    </div>
  );
}

function CronRow({
  project,
  service,
  cron,
  canWrite,
  canRun,
}: {
  project: string;
  service: string;
  cron: KusoCron;
  canWrite: boolean;
  canRun: boolean;
}) {
  const qc = useQueryClient();
  // The CR name is "<project>-<service-short>-<cron-short>"; the
  // user sees the trailing short. We strip the "<project>-<svc>-"
  // prefix for display + use the FQN for the API path.
  const fqn = cron.metadata.name;
  const short = displayShort(project, service, fqn);
  const [confirming, setConfirming] = useState(false);
  const [open, setOpen] = useState(false);
  const runNow = useRunCronNow(project, cronPath(project, cron));
  const [editing, setEditing] = useState(false);
  const lastRun = cron.status?.lastRun;

  const del = useMutation({
    mutationFn: () => deleteCron(project, service, fqn),
    onSuccess: () => {
      toast.success(`Cron ${short} deleted`);
      setConfirming(false);
      qc.invalidateQueries({ queryKey: ["projects", project] });
    },
    onError: (e) => {
      toastError(e, "Delete failed");
      setConfirming(false);
    },
  });

  const sync = useMutation({
    mutationFn: () => syncCron(project, service, fqn),
    onSuccess: () => {
      toast.success(`Cron ${short} synced`);
      qc.invalidateQueries({ queryKey: ["projects", project] });
    },
    onError: (e) => toastError(e, "Sync failed"),
  });

  return (
    <li>
      {/* The name keeps 12rem; on a narrow screen the run state and
          actions wrap to a second line instead of crushing it. */}
      <div className="flex flex-wrap items-center gap-x-3 gap-y-1.5 px-3 py-2">
        <Clock className="h-3.5 w-3.5 shrink-0 text-[var(--text-tertiary)]" />
        <button
          type="button"
          onClick={() => setOpen((v) => !v)}
          aria-expanded={open}
          title="Runs, their output, and the source file this cron runs"
          className="group flex min-w-48 flex-1 items-center gap-1.5 text-left"
        >
          <ChevronRight
            className={cn(
              "h-3 w-3 shrink-0 text-[var(--text-tertiary)] transition-transform group-hover:text-[var(--text-primary)]",
              open && "rotate-90"
            )}
          />
          <span className="min-w-0 flex-1">
            <span data-identity className="block font-mono text-xs font-medium [overflow-wrap:anywhere]">{short}</span>
            <span className="block truncate font-mono text-xs text-[var(--text-tertiary)]">
              <span className="font-sans text-[var(--text-secondary)]" title={scheduleTitle(cron.spec.schedule)}>
                {describeCron(cron.spec.schedule)}
              </span>
              {" · "}
              {formatCommand(cron.spec.command ?? [])}
            </span>
          </span>
        </button>
        <button
          type="button"
          onClick={() => setOpen((v) => !v)}
          aria-expanded={open}
          title={lastRun ? cronRunSummary(lastRun) : undefined}
          className="inline-flex shrink-0 items-center gap-1.5 rounded px-1 py-0.5 text-xs text-[var(--text-secondary)] hover:bg-[var(--bg-tertiary)]"
        >
          {lastRun ? (
            <>
              <CronRunChip run={lastRun} /> <span className="hidden sm:inline">{cronRunSummary(lastRun)}</span>
            </>
          ) : (
            "No runs yet"
          )}
        </button>
        {cron.spec.suspend && (
          <StatusChip tone="warning">Paused</StatusChip>
        )}
        {canRun && (
          <div className="flex items-center gap-1">
            <Button
              type="button"
              size="sm"
              variant="outline"
              className="h-7 px-2 text-xs"
              disabled={runNow.isPending}
              onClick={() =>
                runNow.mutate(undefined, {
                  onSuccess: () => {
                    toast.success("Run started");
                    setOpen(true);
                  },
                  onError: (e) => toastError(e, "Couldn't start a run"),
                })
              }
            >
              <Play className="h-3 w-3" /> {runNow.isPending ? "Starting…" : "Run now"}
            </Button>
            {canWrite && <>
            <button
              type="button"
              onClick={() => setEditing(true)}
              title="Edit or pause"
              aria-label={`Edit cron ${short}`}
              className="rounded p-1 text-[var(--text-tertiary)] hover:bg-[var(--bg-tertiary)] hover:text-[var(--text-primary)]"
            >
              <Pencil className="h-3.5 w-3.5" />
            </button>
            <button
              type="button"
              onClick={() => sync.mutate()}
              disabled={sync.isPending}
              title="Re-sync image + env from production (doesn't refresh this list)"
              aria-label="Re-sync image and env from production"
              className="rounded p-1 text-[var(--text-tertiary)] hover:bg-[var(--bg-tertiary)] hover:text-[var(--text-primary)] disabled:opacity-40"
            >
              <RefreshCw className={cn("h-3.5 w-3.5", sync.isPending && "animate-spin")} />
            </button>
            <button
              type="button"
              onClick={() => setConfirming(true)}
              disabled={del.isPending}
              className="rounded p-1 text-[var(--text-tertiary)] hover:bg-[var(--error-subtle)] hover:text-[var(--error)] disabled:opacity-40"
              title="Delete cron"
              aria-label="Delete cron"
            >
              <Trash2 className="h-3.5 w-3.5" />
            </button>
            <ConfirmDialog
              open={confirming}
              title={`Delete cron ${short}`}
              body={`No more runs (${describeCron(cron.spec.schedule)}).`}
              confirmLabel="Delete cron"
              pending={del.isPending}
              onConfirm={() => del.mutate()}
              onCancel={() => setConfirming(false)}
            />
            </>}
          </div>
        )}
      </div>
      {open && (
        <div className="border-t border-[var(--border-subtle)] p-3">
          <CronRuns project={project} path={cronPath(project, cron)} canRun={false} />
        </div>
      )}
      {editing && <EditCronDialog project={project} cron={cron} onClose={() => setEditing(false)} />}
      {open && canRun && (
        <CronSourceView project={project} service={service} name={fqn} imageTag={cron.spec.image?.tag ?? ""} />
      )}
    </li>
  );
}

function CronSourceView({
  project,
  service,
  name,
  imageTag,
}: {
  project: string;
  service: string;
  name: string;
  imageTag: string;
}) {
  const src = useCronSource(project, service, name, imageTag, true);
  if (src.isPending) {
    return (
      <div className="border-t border-[var(--border-subtle)] p-3">
        <Skeleton className="h-24 w-full" />
      </div>
    );
  }
  if (src.isError) {
    return (
      <div className="border-t border-[var(--border-subtle)] p-3">
        <QueryErrorState
          what="cron source"
          error={src.error}
          onRetry={() => void src.refetch()}
        />
      </div>
    );
  }
  const data = src.data;
  // Most commands (a shell line, a binary) name no file; saying so under
  // every cron is noise.
  if (!data.available) return null;
  const lines = (data.content ?? "").replace(/\n$/, "").split("\n");
  return (
    <div className="border-t border-[var(--border-subtle)] bg-[var(--bg-primary)]">
      <div className="flex items-center justify-between gap-2 px-3 py-1.5">
        <p className="min-w-0 truncate font-mono text-xs text-[var(--text-secondary)]">
          {data.path}
          <span className="text-[var(--text-tertiary)]">
            {" "}
            @ {data.commit?.slice(0, 12)}
          </span>
        </p>
        {data.htmlUrl && (
          <a
            href={data.htmlUrl}
            target="_blank"
            rel="noreferrer"
            className="flex shrink-0 items-center gap-1 font-mono text-xs text-[var(--text-tertiary)] hover:text-[var(--text-primary)]"
          >
            GitHub <ExternalLink className="h-3 w-3" />
          </a>
        )}
      </div>
      <ScrollX label="Run log" className="max-h-[28rem] overflow-y-auto border-t border-[var(--border-subtle)]">
        <table className="w-full border-collapse font-mono text-xs leading-5">
          <tbody>
            {lines.map((line, i) => (
              <tr key={i}>
                <td className="w-px select-none whitespace-nowrap px-3 text-right align-top text-[var(--text-tertiary)]">
                  {i + 1}
                </td>
                <td className="whitespace-pre pr-3 text-[var(--text-primary)]">
                  {line || " "}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </ScrollX>
      {data.truncated && (
        <p className="border-t border-[var(--border-subtle)] px-3 py-1.5 font-mono text-xs text-[var(--text-tertiary)]">
          Truncated at 256 KB. Open on GitHub for the rest.
        </p>
      )}
    </div>
  );
}

function CronCreateForm({
  project,
  service,
  onClose,
  onCreated,
}: {
  project: string;
  service: string;
  onClose: () => void;
  onCreated: () => void;
}) {
  const [name, setName] = useState("");
  const [schedule, setSchedule] = useState("0 3 * * *");
  const [cmd, setCmd] = useState("");
  const [suspend, setSuspend] = useState(false);
  const [pinImage, setPinImage] = useState(false);
  const [showOptions, setShowOptions] = useState(false);
  const [policy, setPolicy] = useState(policyForm());
  const create = useMutation({
    mutationFn: () =>
      addCron(project, service, {
        name: name.trim(),
        schedule: schedule.trim(),
        command: requireCommand(cmd),
        ...(suspend ? { suspend: true } : {}),
        ...(pinImage ? { pinImage: true } : {}),
        ...policyCreateFields(policy),
      }),
    onSuccess: () => {
      toast.success(`Cron ${name} created`);
      setName("");
      setCmd("");
      onCreated();
    },
    onError: (e) => toastError(e, "Create failed"),
  });
  useOverlayDirty("new-cron", !!(name.trim() || cmd.trim()), {
    onDiscard: () => {
      setName("");
      setCmd("");
    },
  });
  const submitDisabled =
    !name.trim() || !schedule.trim() || parseCommand(cmd).kind === "error" || create.isPending;
  return (
    <form
      onSubmit={(e) => {
        e.preventDefault();
        if (!submitDisabled) create.mutate();
      }}
      className="space-y-2 rounded-md border border-[var(--border-subtle)] bg-[var(--bg-primary)] p-3"
    >
      <div className="flex items-center justify-between">
        <p className="text-sm font-medium text-[var(--text-primary)]">
          New cron
        </p>
        <button
          type="button"
          onClick={onClose}
          aria-label="Close new cron form"
          className="rounded p-1 text-[var(--text-tertiary)] hover:bg-[var(--bg-tertiary)] hover:text-[var(--text-primary)]"
        >
          <X className="h-3 w-3" />
        </button>
      </div>
      <Labeled label="Name">
        <Input
          autoFocus
          value={name}
          onChange={(e) => setName(e.target.value)}
          placeholder="e.g. nightly-cleanup"
          className="h-7 font-mono text-xs"
        />
      </Labeled>
      <CronPicker value={schedule} onChange={setSchedule} />
      <Labeled label="Command">
        <Input
          value={cmd}
          onChange={(e) => setCmd(e.target.value)}
          placeholder="e.g. rails runner Cleanup.run"
          className="h-7 font-mono text-xs"
        />
      </Labeled>
      <CommandPreview value={cmd} />
      <button
        type="button"
        onClick={() => setShowOptions((v) => !v)}
        aria-expanded={showOptions}
        className="text-xs text-[var(--text-secondary)] hover:text-[var(--text-primary)]"
      >
        {showOptions ? "Fewer options" : "More options"}
      </button>
      {showOptions && (
        <div className="space-y-2">
          <CronPolicyFields value={policy} onChange={setPolicy} />
          <label className="flex cursor-pointer items-center gap-2 text-xs text-[var(--text-secondary)]">
            <input
              type="checkbox"
              checked={pinImage}
              onChange={(e) => setPinImage(e.target.checked)}
              className="h-3.5 w-3.5 cursor-pointer accent-[var(--accent)]"
            />
            Pin the image — stay on the current build instead of following {service}&apos;s deploys
          </label>
          <label className="flex cursor-pointer items-center gap-2 text-xs text-[var(--text-secondary)]">
            <input
              type="checkbox"
              checked={suspend}
              onChange={(e) => setSuspend(e.target.checked)}
              className="h-3.5 w-3.5 cursor-pointer accent-[var(--accent)]"
            />
            Create paused — no Jobs run until you unpause it
          </label>
        </div>
      )}
      <div className="flex items-center justify-end gap-2">
        <Button size="sm" variant="ghost" onClick={onClose} type="button" disabled={create.isPending}>
          Cancel
        </Button>
        <Button size="sm" type="submit" disabled={submitDisabled} disabledReason={create.isPending ? undefined : !name.trim() ? "Enter a name" : !schedule.trim() ? "Enter a schedule" : "Enter a command"}>
          {create.isPending ? "Creating…" : "Create cron"}
        </Button>
      </div>
    </form>
  );
}

// displayShort strips the "<project>-<service-short>-" prefix off the
// CR name so the user sees just the short cron name they typed.
function displayShort(project: string, serviceFQN: string, cronFQN: string): string {
  // serviceFQN is already "<project>-<short>"; the cron CR adds another "-<short>".
  const svcShort = serviceFQN.startsWith(project + "-") ? serviceFQN.slice(project.length + 1) : serviceFQN;
  const prefix = `${project}-${svcShort}-`;
  return cronFQN.startsWith(prefix) ? cronFQN.slice(prefix.length) : cronFQN;
}
