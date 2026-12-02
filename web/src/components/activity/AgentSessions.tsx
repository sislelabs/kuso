"use client";

import { useState } from "react";
import { toast } from "sonner";
import { Bot } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { relativeTime } from "@/lib/format";
import { toastError } from "@/lib/errors";
import { cn } from "@/lib/utils";
import { useAgentSessions, useSessionUndoPlan, useUndoSession, type UndoReport, type UndoStepStatus } from "@/features/sessions";

// Changes made by coding agents, grouped by their session, each one
// reviewable and undoable as a unit (kuso session undo).
export function AgentSessions() {
  const sessions = useAgentSessions();
  const [open, setOpen] = useState<string | null>(null);

  if (sessions.isPending) return <Skeleton className="h-16 w-full" />;
  if (sessions.isError || sessions.data.length === 0) return null;

  return (
    <section aria-labelledby="agent-sessions" className="space-y-2">
      <h2 id="agent-sessions" className="text-sm font-medium text-[var(--text-primary)]">
        Agent sessions
      </h2>
      <p className="text-xs text-[var(--text-secondary)]">
        Changes coding agents made, one row per session. Review one to undo all of its changes at once.
      </p>
      <ul className="divide-y divide-[var(--border-subtle)] overflow-hidden rounded-md border border-[var(--border-subtle)] bg-[var(--bg-secondary)]">
        {sessions.data.map((s) => (
          <li key={s.session} className="px-4 py-2.5 text-sm">
            <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
              <Bot className="h-4 w-4 shrink-0 text-[var(--text-secondary)]" aria-hidden />
              <span className="font-medium text-[var(--text-primary)]">{s.agent}</span>
              <span className="min-w-0 truncate font-mono text-xs text-[var(--text-secondary)]" title={s.session}>
                {s.session}
              </span>
              <span className="text-xs text-[var(--text-secondary)]">
                {s.changes} change{s.changes === 1 ? "" : "s"}
                {s.projects.length > 0 && <> in {s.projects.join(", ")}</>} · {s.user} · {relativeTime(s.last)}
              </span>
              <Button
                variant="ghost"
                size="xs"
                className="ml-auto"
                aria-expanded={open === s.session}
                onClick={() => setOpen(open === s.session ? null : s.session)}
              >
                {open === s.session ? "Close" : "Review undo"}
              </Button>
            </div>
            {open === s.session && <UndoPanel session={s.session} onDone={() => setOpen(null)} />}
          </li>
        ))}
      </ul>
    </section>
  );
}

const statusText: Record<UndoStepStatus, string> = {
  planned: "Will undo",
  undone: "Undone",
  refused: "Can't undo",
  failed: "Failed",
  skipped: "Skipped",
};

function UndoPanel({ session, onDone }: { session: string; onDone: () => void }) {
  const plan = useSessionUndoPlan(session);
  const undo = useUndoSession();

  if (plan.isPending) return <Skeleton className="mt-2 h-12 w-full" />;
  if (plan.isError) return <p className="mt-2 text-xs text-[var(--error)]">Couldn&apos;t plan the undo: {plan.error.message}</p>;

  const report: UndoReport = undo.data ?? plan.data;
  const planned = report.steps.filter((s) => s.status === "planned").reduce((n, s) => n + s.covers, 0);

  return (
    <div className="mt-2 space-y-2 rounded-md border border-[var(--border-subtle)] bg-[var(--bg-primary)] p-3 text-xs">
      {report.steps.length === 0 ? (
        <p className="text-[var(--text-secondary)]">No setting or variable changes to undo.</p>
      ) : (
        <ul className="space-y-1">
          {report.steps.map((s) => (
            <li key={s.revision} className="flex flex-wrap gap-x-2">
              <span
                className={cn(
                  "font-medium",
                  s.status === "refused" || s.status === "failed" ? "text-[var(--warning)]" : "text-[var(--text-primary)]",
                )}
              >
                {statusText[s.status]}
              </span>
              <span className="font-mono">
                {s.project}/{s.name}
              </span>
              <span className="text-[var(--text-secondary)]">{s.summary}</span>
              {s.reason && <span className="w-full text-[var(--text-secondary)]">{s.reason}</span>}
            </li>
          ))}
        </ul>
      )}
      {report.notUndone.length > 0 && (
        <div>
          <p className="font-medium text-[var(--text-primary)]">Left as they are</p>
          <ul className="space-y-0.5 text-[var(--text-secondary)]">
            {report.notUndone.map((s, i) => (
              <li key={`${s.at}-${i}`}>
                {s.action} {[s.project, s.service].filter(Boolean).join("/")}: {s.reason}
              </li>
            ))}
          </ul>
        </div>
      )}
      {!undo.data && planned > 0 && (
        <Button
          variant="destructive-subtle"
          size="sm"
          disabled={undo.isPending}
          onClick={() =>
            undo.mutate(session, {
              onSuccess: (r) => {
                if (r.stopped) toast.error(`Undid ${r.undone} change(s), then a step failed; the rest didn't run.`);
                else toast.success(`Undid ${r.undone} change(s) of ${session}.`);
                if (!r.stopped) onDone();
              },
              onError: (e) => toastError(e, "Couldn't undo the session"),
            })
          }
        >
          {undo.isPending ? "Undoing…" : `Undo ${planned} change${planned === 1 ? "" : "s"}`}
        </Button>
      )}
    </div>
  );
}
