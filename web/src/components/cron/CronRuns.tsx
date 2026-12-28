"use client";

import { useState } from "react";
import { ChevronRight, Play } from "lucide-react";
import { QueryErrorState } from "@/components/shared/QueryErrorState";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { StatusChip, type StatusChipTone } from "@/components/ui/status-chip";
import { useCronRunLogs, useCronRuns, useRunCronNow, type CronRun } from "@/features/services";
import { toastError } from "@/lib/errors";
import { relativeTime } from "@/lib/format";
import { toast } from "@/lib/toast";
import { cn } from "@/lib/utils";
import { AnsiText } from "@/components/logs/AnsiText";

const PHASE_TONE: Record<string, StatusChipTone> = { Running: "building", Succeeded: "success", Failed: "danger" };

export function CronRunChip({ run }: { run: CronRun }) {
  return (
    <StatusChip tone={PHASE_TONE[run.phase] ?? "neutral"} title={run.message || undefined}>
      {run.phase}
    </StatusChip>
  );
}

// cronRunSummary: "exit 3 · 4m ago, by hand".
export function cronRunSummary(run: CronRun): string {
  const when = relativeTime(run.finishedAt || run.startedAt);
  const parts = [
    run.phase === "Failed" &&
    run.exitCode !== undefined &&
    run.exitCode !== 0 &&
    !run.message?.includes(`code ${run.exitCode}`)
      ? `exit ${run.exitCode}`
      : "",
    run.trigger === "manual" ? `${when}, by hand` : when,
  ];
  return parts.filter(Boolean).join(" · ");
}

// runningReason says why a run that's still going hasn't started its
// command: the server sends the container's waiting reason, which reads
// as kube jargon on its own.
export function runningReason(run: CronRun): string | undefined {
  if (run.phase !== "Running" || !run.message) return undefined;
  const reason = run.message.split(" ")[0];
  switch (reason) {
    case "PodInitializing":
      return "Getting ready: waiting for its setup steps";
    case "ImagePullBackOff":
    case "ErrImagePull":
      return "Can't pull its image";
    case "CrashLoopBackOff":
      return "The command keeps exiting; retrying";
    case "CreateContainerConfigError":
      return "Can't start: a variable or file it needs is missing";
    default:
      return run.message;
  }
}

// CronRuns: the runs the cluster still keeps, their logs, and Run now.
export function CronRuns({ project, path, canRun }: { project: string; path: string; canRun: boolean }) {
  const runs = useCronRuns(project, path);
  const runNow = useRunCronNow(project, path);
  const [open, setOpen] = useState<string | null>(null);
  const start = () =>
    runNow.mutate(undefined, {
      onSuccess: (r) => {
        toast.success("Run started");
        setOpen(r.name);
      },
      onError: (e) => toastError(e, "Couldn't start a run"),
    });
  return (
    <div className="space-y-2">
      <div className="flex items-center justify-between gap-2">
        <p className="text-xs font-medium text-[var(--text-secondary)]">Recent runs</p>
        {canRun && (
          <Button type="button" size="sm" variant="outline" onClick={start} disabled={runNow.isPending}>
            <Play className="h-3 w-3" /> {runNow.isPending ? "Starting…" : "Run now"}
          </Button>
        )}
      </div>
      <p className="text-xs text-[var(--text-tertiary)]">
        A scheduled run that fails is tried twice more, each time from the start. Run now tries once.
      </p>
      {runs.isPending ? (
        <Skeleton className="h-10 w-full" />
      ) : runs.isError ? (
        <QueryErrorState what="runs" error={runs.error} onRetry={() => void runs.refetch()} />
      ) : runs.data.length === 0 ? (
        <p className="text-xs text-[var(--text-tertiary)]">No runs kept yet.</p>
      ) : (
        <ul className="divide-y divide-[var(--border-subtle)] rounded-md border border-[var(--border-subtle)]">
          {runs.data.map((r) => (
            <li key={r.name} className="min-w-0">
              <button
                type="button"
                aria-expanded={open === r.name}
                onClick={() => setOpen((cur) => (cur === r.name ? null : r.name))}
                className="flex w-full items-center gap-2 px-2.5 py-2 text-left hover:bg-[var(--bg-tertiary)]/40"
              >
                <ChevronRight
                  aria-hidden
                  className={cn("h-3 w-3 shrink-0 text-[var(--text-tertiary)] transition-transform", open === r.name && "rotate-90")}
                />
                <CronRunChip run={r} />
                <span className="min-w-0 truncate text-xs text-[var(--text-secondary)]">{cronRunSummary(r)}</span>
                {r.phase === "Failed" && r.message && (
                  <span className="min-w-0 flex-1 truncate text-xs text-[var(--error)]" title={r.message}>
                    {r.message}
                  </span>
                )}
                {runningReason(r) && (
                  <span className="min-w-0 flex-1 truncate text-xs text-[var(--text-tertiary)]" title={r.message}>
                    {runningReason(r)}
                  </span>
                )}
              </button>
              {open === r.name && <RunLog project={project} path={path} run={r} />}
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}

function RunLog({ project, path, run }: { project: string; path: string; run: CronRun }) {
  const logs = useCronRunLogs(project, path, run.name, run.phase === "Running");
  const lines = logs.data?.lines ?? [];
  return (
    <div className="space-y-1 border-t border-[var(--border-subtle)] bg-[var(--bg-primary)] px-3 py-2">
      {run.message && (
        <p className={cn("text-xs", run.phase === "Running" ? "text-[var(--text-secondary)]" : "text-[var(--error)]")}>
          {runningReason(run) ?? run.message}
        </p>
      )}
      {logs.isPending ? (
        <Skeleton className="h-8 w-full" />
      ) : logs.isError ? (
        <QueryErrorState what="run logs" error={logs.error} onRetry={() => void logs.refetch()} />
      ) : lines.length === 0 ? (
        <p className="text-xs text-[var(--text-tertiary)]">
          {run.phase === "Running"
            ? "No output yet."
            : path.includes("/services/")
              ? "The run's pod is gone; search its output in the service's Logs tab."
              : "The run's pod is gone, so its output can't be read here."}
        </p>
      ) : (
        <pre tabIndex={0} role="region" aria-label="Run output" className="max-h-64 overflow-auto font-mono text-xs whitespace-pre-wrap text-[var(--text-primary)]">
          <AnsiText text={lines.join("\n")} />
        </pre>
      )}
    </div>
  );
}
