"use client";

// Runs tab in ServiceOverlay. Lists recent KusoRuns + an inline
// composer to fire a new run (command + optional env-var overlay +
// timeout). Phase pills mirror builds: pending/running/succeeded/
// failed/cancelled with the same colour family so the tabs read
// consistently.

import { Labeled } from "@/components/ui/labeled";
import { QueryErrorState } from "@/components/shared/QueryErrorState";
import { useState } from "react";
import { useCanOnProject, Perms } from "@/features/auth";
import {
  useRuns,
  useCreateRun,
  useCancelRun,
  useDeleteRun,
  useRun,
  runPhase,
  runMessage,
  runCompletedAt,
  type KusoRun,
} from "@/features/services";
import { relativeTime } from "@/lib/format";
import { runResources, type RunResourceFields } from "@/features/services/runResources";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { StatusChip, type StatusChipTone } from "@/components/ui/status-chip";
import { EmptyState } from "@/components/shared/EmptyState";
import { CommandPreview } from "@/components/shared/CommandPreview";
import { LogStream } from "@/components/logs/LogStream";
import { Play, X, Terminal, AlertCircle, ChevronDown, ChevronRight, Trash2 } from "lucide-react";
import { toast } from "sonner";
import { formatCommand, parseCommand } from "@/lib/command";
import { ApiError } from "@/lib/api-client";
import { toastError } from "@/lib/errors";
import { ConfirmDialog } from "@/components/shared/ConfirmDialog";
import { cn } from "@/lib/utils";
import { useFieldErrors } from "@/lib/use-field-errors";
import { FieldError } from "@/components/ui/field-error";

interface Props {
  project: string;
  service: string;
  // The environment the page shows: its runs, and where a new one runs.
  env: string;
}

type RunPhase = "pending" | "running" | "succeeded" | "failed" | "cancelled" | "unknown";

function classify(phase: string): RunPhase {
  switch (phase) {
    case "pending":
    case "running":
    case "succeeded":
    case "failed":
    case "cancelled":
      return phase;
    default:
      return "unknown";
  }
}

const PHASE_CHIP: Record<RunPhase, { label: string; tone: StatusChipTone }> = {
  pending: { label: "Pending", tone: "neutral" },
  running: { label: "Running", tone: "building" },
  succeeded: { label: "Succeeded", tone: "success" },
  failed: { label: "Failed", tone: "danger" },
  cancelled: { label: "Cancelled", tone: "neutral" },
  unknown: { label: "Unknown", tone: "neutral" },
};

// triggerLabel mirrors ServiceDeploymentsPanel's labelling.
function triggerLabel(r: KusoRun): string {
  const src = r.spec.triggeredBy ?? "";
  const user = r.spec.triggeredByUser ?? "";
  if (src === "user") return user ? `by ${user}` : "by you";
  if (src === "api") return "via API";
  if (src === "system") return "via system";
  return "";
}

export function ServiceRunsPanel({ project, service, env }: Props) {
  const runs = useRuns(project, service, env);
  // A run executes an arbitrary command with the service's secrets
  // mounted, so the server gates creation on secrets:read (admin).
  // Cancelling stays editor-level.
  const canRun = useCanOnProject(project, Perms.SecretsRead, env ?? "production");
  const canCancel = useCanOnProject(project, Perms.ServicesWrite, env ?? "production");
  const [openRun, setOpenRun] = useState<string | null>(null);

  return (
    <div className="space-y-4">
      {canRun ? (
        <NewRunComposer project={project} service={service} env={env} />
      ) : (
        <p className="rounded-md border border-dashed border-[var(--border-subtle)] p-3 text-xs text-[var(--text-tertiary)]">
          Starting a run requires the admin role.
        </p>
      )}

      {runs.isPending ? (
        <div className="space-y-2">
          <Skeleton className="h-14 w-full" />
          <Skeleton className="h-14 w-full" />
        </div>
      ) : runs.isError ? (
        <QueryErrorState what="runs" error={runs.error} onRetry={() => void runs.refetch()} />
      ) : (runs.data ?? []).length === 0 ? (
        <EmptyState
          size="sm"
          title={env === "production" ? "No runs yet" : `No runs in ${env} yet`}
          description={canRun ? "Start one above for a migration, seed or one-off script." : undefined}
        />
      ) : (
        <ul className="space-y-2">
          {(runs.data ?? []).map((r) => (
            <RunRow
              key={r.metadata.name}
              project={project}
              service={service}
              run={r}
              canCancel={canCancel}
              isOpen={openRun === r.metadata.name}
              onToggle={() =>
                setOpenRun((cur) => (cur === r.metadata.name ? null : r.metadata.name))
              }
            />
          ))}
        </ul>
      )}
    </div>
  );
}

// NewRunComposer — single textarea for command + KEY=VAL env list +
// timeout slider. Deliberately spartan; this is an admin/operator
// surface, not a dev tool.
function NewRunComposer({ project, service, env }: { project: string; service: string; env: string }) {
  const [cmd, setCmd] = useState("");
  const [envText, setEnvText] = useState("");
  const [timeoutSec, setTimeoutSec] = useState(1800);
  const [res, setRes] = useState<RunResourceFields>({ cpuRequest: "", cpuLimit: "", memRequest: "", memLimit: "" });
  const create = useCreateRun(project, service, env);
  const f = useFieldErrors<"command" | "env" | "resources">();
  // The server refuses a run in an environment that reads production's
  // addon until the user says so.
  const [sharedData, setSharedData] = useState<string | null>(null);

  const onFire = async (allowProductionData = false) => {
    const parsed = parseCommand(cmd);
    const envOverlay = parseEnv(envText);
    const ok = f.check({
      command: !cmd.trim() ? "Enter a command" : parsed.kind === "error" && parsed.error,
      env: envOverlay === null && "Write one KEY=VALUE per line",
    });
    if (!ok || envOverlay === null || parsed.kind === "error") return;
    const sized = runResources(res);
    if ("error" in sized) {
      f.check({ resources: sized.error });
      return;
    }
    try {
      await create.mutateAsync({
        command: parsed.argv,
        ...(allowProductionData ? { allowProductionData: true } : {}),
        env: envOverlay.length > 0 ? envOverlay : undefined,
        timeoutSeconds: timeoutSec || undefined,
        ...sized,
      });
      toast.success(`Run started in ${env}`);
      setCmd("");
      setEnvText("");
      setSharedData(null);
    } catch (e) {
      if (!allowProductionData && e instanceof ApiError && e.status === 409 && /production data/.test(e.message)) {
        setSharedData(e.message);
        return;
      }
      setSharedData(null);
      toastError(e, "Failed to start run");
    }
  };

  return (
    <div className="space-y-3 rounded-md border border-[var(--border-subtle)] bg-[var(--bg-secondary)] p-4">
      <h2 className="flex items-center gap-2 text-sm font-semibold text-[var(--text-primary)]">
        <Terminal aria-hidden className="h-3.5 w-3.5" />
        One-off run{env === "production" ? "" : ` in ${env}`}
      </h2>
      <div>
        <label htmlFor="run-command" className="text-xs font-medium text-[var(--text-secondary)]">
          Command
        </label>
        <textarea
          id="run-command"
          value={cmd}
          onChange={(e) => setCmd(e.target.value)}
          placeholder={`python manage.py migrate\nrake db:seed && echo done`}
          rows={5}
          className="mt-1 w-full resize-y rounded-md border bg-[var(--bg-primary)] px-3 py-2 font-mono text-xs text-[var(--text-primary)] focus:border-[var(--focus)] focus:outline-none aria-invalid:border-[var(--danger)]"
          spellCheck={false}
          {...f.field("command", "run-command-hint")}
        />
        <FieldError {...f.error("command")} />
        <p id="run-command-hint" className="mt-1 text-xs text-[var(--text-secondary)]">
          Runs with {env}&apos;s variables and data.
        </p>
        <CommandPreview value={cmd} />
      </div>
      <div>
        <label htmlFor="run-env-overlay" className="text-xs font-medium text-[var(--text-secondary)]">
          Environment overrides <span className="font-normal text-[var(--text-tertiary)]">(optional; one KEY=VALUE per line)</span>
        </label>
        <textarea
          id="run-env-overlay"
          value={envText}
          onChange={(e) => setEnvText(e.target.value)}
          placeholder="MIGRATE_VERSION=20260518"
          rows={2}
          className="mt-1 w-full resize-y rounded-md border bg-[var(--bg-primary)] px-3 py-2 font-mono text-xs text-[var(--text-primary)] focus:border-[var(--focus)] focus:outline-none aria-invalid:border-[var(--danger)]"
          spellCheck={false}
          {...f.field("env")}
        />
        <FieldError {...f.error("env")} />
      </div>
      <div>
        <p className="text-xs font-medium text-[var(--text-secondary)]">
          Resources <span className="font-normal text-[var(--text-tertiary)]">(optional; blank = default)</span>
        </p>
        <div className="mt-1 grid grid-cols-2 gap-2 sm:grid-cols-4">
          {(
            [
              ["cpuRequest", "CPU request", "250m"],
              ["cpuLimit", "CPU limit", "1"],
              ["memRequest", "Memory request", "256Mi"],
              ["memLimit", "Memory limit", "1Gi"],
            ] as const
          ).map(([key, label, ph]) => (
            <Labeled label={label} key={key}>
              <input
                value={res[key]}
                onChange={(e) => setRes((r) => ({ ...r, [key]: e.target.value }))}
                placeholder={`e.g. ${ph}`}
                spellCheck={false}
                className="rounded-md border bg-[var(--bg-primary)] px-2 py-1 font-mono text-xs aria-invalid:border-[var(--danger)]"
                {...(f.message("resources")?.toLowerCase().startsWith(label.toLowerCase()) ? f.field("resources") : {})}
                onInput={() => f.clear("resources")}
              />
            </Labeled>
          ))}
        </div>
        <FieldError {...f.error("resources")} />
      </div>
      <div className="flex items-center justify-between gap-3">
        <label className="flex items-center gap-2 text-xs text-[var(--text-secondary)]">
          Timeout
          <input
            type="number"
            value={timeoutSec}
            onChange={(e) => setTimeoutSec(Number(e.target.value) || 1800)}
            min={1}
            max={86400}
            className="w-20 rounded-md border bg-[var(--bg-primary)] px-2 py-1 font-mono text-xs"
          />
          seconds
        </label>
        <Button size="sm" onClick={() => void onFire()} disabled={create.isPending}>
          <Play className="h-3.5 w-3.5" />
          {create.isPending ? "Starting…" : "Start run"}
        </Button>
      </div>
      <ConfirmDialog
        open={sharedData !== null}
        title={`Run against production data from ${env}?`}
        body={`${env} reads one of production's addons, so this command would change production data.`}
        confirmLabel="Run anyway"
        pending={create.isPending}
        onCancel={() => setSharedData(null)}
        onConfirm={() => void onFire(true)}
      />
    </div>
  );
}

// parseEnv parses the "KEY=VAL" textarea. Empty lines + lines
// starting with `#` are ignored. Returns null on a malformed line so
// the caller can surface a clear error.
function parseEnv(s: string): { name: string; value: string }[] | null {
  const out: { name: string; value: string }[] = [];
  for (const raw of s.split("\n")) {
    const line = raw.trim();
    if (!line || line.startsWith("#")) continue;
    const i = line.indexOf("=");
    if (i <= 0) return null;
    out.push({ name: line.slice(0, i), value: line.slice(i + 1) });
  }
  return out;
}

function RunRow({
  project,
  service,
  run,
  canCancel,
  isOpen,
  onToggle,
}: {
  project: string;
  service: string;
  run: KusoRun;
  canCancel: boolean;
  isOpen: boolean;
  onToggle: () => void;
}) {
  const phase = classify(runPhase(run));
  const name = run.metadata.name;
  const created = run.metadata.creationTimestamp;
  const cmd = formatCommand(run.spec.command ?? []);
  const msg = runMessage(run);
  const completed = runCompletedAt(run);
  const inflight = phase === "pending" || phase === "running";
  return (
    <li
      className={cn(
        "overflow-hidden rounded-md border bg-[var(--bg-secondary)]",
        phase === "failed" && "border-[var(--error)]/30",
        phase === "succeeded" && "border-[var(--success)]/30",
        phase === "running" && "border-[var(--warning)]/30",
        !["failed", "succeeded", "running"].includes(phase) && "border-[var(--border-subtle)]",
      )}
    >
      <div className="flex items-center gap-1 px-3 py-2.5">
        <button
          type="button"
          onClick={onToggle}
          className="flex flex-1 items-center gap-3 text-left"
        >
          <StatusChip tone={PHASE_CHIP[phase].tone}>{PHASE_CHIP[phase].label}</StatusChip>
          <div className="min-w-0 flex-1">
            <div className="truncate font-mono text-xs text-[var(--text-primary)]" title={cmd}>
              {cmd || <span className="text-[var(--text-tertiary)]">(no command)</span>}
            </div>
            <div className="mt-0.5 text-xs text-[var(--text-secondary)]">
              {created ? relativeTime(created) : "—"}
              {completed && phase !== "running" && phase !== "pending" && (
                <>
                  {" · finished "}
                  {relativeTime(completed)}
                </>
              )}
              {triggerLabel(run) && (
                <>
                  {" · "}
                  <span>{triggerLabel(run)}</span>
                </>
              )}
              {(run.spec.env?.length ?? 0) > 0 && (
                <>
                  {" · "}
                  <span title={(run.spec.env ?? []).map((e) => `${e.name}=${e.value}`).join(" ")}>
                    {run.spec.env!.length} env override{run.spec.env!.length === 1 ? "" : "s"}
                  </span>
                </>
              )}
            </div>
            {phase === "failed" && msg && (
              <div className="mt-1 flex items-start gap-1 font-mono text-xs text-[var(--error)]" title={msg}>
                <AlertCircle className="mt-[1px] h-3 w-3 shrink-0" />
                <span className="truncate">{msg}</span>
              </div>
            )}
          </div>
        </button>
        {inflight && canCancel && (
          <CancelRunButton project={project} service={service} runName={name} />
        )}
        {!inflight && phase !== "unknown" && canCancel && (
          <DeleteRunButton project={project} service={service} runName={name} />
        )}
        <button
          type="button"
          onClick={onToggle}
          className="rounded p-1 text-[var(--text-tertiary)] hover:bg-[var(--bg-tertiary)] hover:text-[var(--text-primary)]"
          title={isOpen ? "Hide logs" : "Show logs"}
          aria-label={`${isOpen ? "Hide" : "Show"} logs of run ${name}`}
          aria-expanded={isOpen}
        >
          {isOpen ? (
            <ChevronDown className="h-4 w-4 shrink-0" />
          ) : (
            <ChevronRight className="h-4 w-4 shrink-0" />
          )}
        </button>
      </div>
      {isOpen && (
        <div className="min-w-0 border-t border-[var(--border-subtle)] bg-[var(--bg-primary)]">
          <RunDetail project={project} runName={name} />
          <div className="h-[360px]">
            <LogStream
              project={project}
              service={service}
              env={`run:${name}`}
              height="100%"
            />
          </div>
        </div>
      )}
    </li>
  );
}

function CancelRunButton({
  project,
  service,
  runName,
}: {
  project: string;
  service: string;
  runName: string;
}) {
  const m = useCancelRun(project, service);
  const [confirming, setConfirming] = useState(false);
  return (
    <>
      <button
        type="button"
        onClick={() => setConfirming(true)}
        disabled={m.isPending}
        title="Cancel this run"
        className="inline-flex items-center gap-1 rounded-md border border-[var(--border-subtle)] bg-[var(--bg-primary)] px-2 py-1 text-xs text-[var(--text-secondary)] hover:border-[var(--error)]/40 hover:bg-[var(--error-subtle)] hover:text-[var(--error)] disabled:opacity-50"
      >
        <X className="h-3 w-3" />
        {m.isPending ? "Cancelling…" : "Cancel"}
      </button>
      <ConfirmDialog
        open={confirming}
        title={`Cancel run ${runName}?`}
        body="The run's pod is killed mid-way. A migration or script that was part-way through won't roll back."
        confirmLabel="Cancel run"
        pending={m.isPending}
        onCancel={() => setConfirming(false)}
        onConfirm={() =>
          m.mutate(runName, {
            onSuccess: () => {
              toast.success("Run cancelled");
              setConfirming(false);
            },
            onError: (e) => {
              toastError(e, "Cancel failed");
              setConfirming(false);
            },
          })
        }
      />
    </>
  );
}

// RunDetail shows the run CR as the server has it now (GET runs/{run}):
// the image it snapshotted, timeout, env overlay and resources.
function RunDetail({ project, runName }: { project: string; runName: string }) {
  const q = useRun(project, runName, true);
  if (q.isPending) return <Skeleton className="m-3 h-12" />;
  if (q.isError) {
    return (
      <QueryErrorState className="m-3" what="run" error={q.error} onRetry={() => void q.refetch()} />
    );
  }
  const r = q.data;
  const img = r.spec.image;
  const res = r.spec.resources;
  const fmtRes = (m?: Record<string, string>) =>
    m ? Object.entries(m).map(([k, v]) => `${k} ${v}`).join(", ") : "";
  const rows: [string, string][] = [
    ["Run", r.metadata.name],
    ["Status", PHASE_CHIP[classify(runPhase(r))].label],
    ["Image", img ? `${img.repository}${img.tag ? `:${img.tag}` : ""}` : "—"],
    ["Timeout", r.spec.timeoutSeconds ? `${r.spec.timeoutSeconds}s` : "default"],
    ["Resources", [fmtRes(res?.requests) && `requests ${fmtRes(res?.requests)}`, fmtRes(res?.limits) && `limits ${fmtRes(res?.limits)}`].filter(Boolean).join(" · ") || "default"],
    ["Variables", (r.spec.env ?? []).map((e) => e.name).join(", ") || "—"],
  ];
  const msg = runMessage(r);
  if (msg) rows.push(["Message", msg]);
  return (
    <dl className="grid grid-cols-[80px_minmax(0,1fr)] gap-x-3 gap-y-1 border-b border-[var(--border-subtle)] px-3 py-2 font-mono text-xs">
      {rows.map(([k, v]) => (
        <div key={k} className="contents">
          <dt className="font-sans text-[var(--text-tertiary)]">{k}</dt>
          <dd className="break-all text-[var(--text-secondary)]">{v}</dd>
        </div>
      ))}
    </dl>
  );
}

function DeleteRunButton({
  project,
  service,
  runName,
}: {
  project: string;
  service: string;
  runName: string;
}) {
  const m = useDeleteRun(project, service);
  const [confirming, setConfirming] = useState(false);
  return (
    <>
      <button
        type="button"
        onClick={() => setConfirming(true)}
        disabled={m.isPending}
        title="Delete this run"
        aria-label={`Delete run ${runName}`}
        className="rounded p-1 text-[var(--text-tertiary)] hover:bg-[var(--error-subtle)] hover:text-[var(--error)] disabled:opacity-50"
      >
        <Trash2 className="h-3.5 w-3.5" />
      </button>
      <ConfirmDialog
        open={confirming}
        title={`Delete run ${runName}?`}
        body="Removes the run from the list. Whatever the run changed stays changed."
        confirmLabel="Delete run"
        pending={m.isPending}
        onCancel={() => setConfirming(false)}
        onConfirm={() =>
          m.mutate(runName, {
            onSuccess: () => {
              toast.success("Run deleted");
              setConfirming(false);
            },
            onError: (e) => {
              toastError(e, "Delete failed");
              setConfirming(false);
            },
          })
        }
      />
    </>
  );
}
