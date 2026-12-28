"use client";

import { useState } from "react";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { AlertTriangle, RotateCw } from "lucide-react";
import { toast } from "sonner";
import { Select } from "@/components/ui/select";
import { updateAddon } from "@/features/projects";
import { Button } from "@/components/ui/button";
import { AnsiText } from "@/components/logs/AnsiText";
import { LoadingState } from "@/components/ui/loading-state";
import { ConfirmDialog } from "@/components/shared/ConfirmDialog";
import { QueryErrorState } from "@/components/shared/QueryErrorState";
import { EventRows } from "@/components/service/overlay/ServiceEventsSection";
import { collapseEvents } from "@/components/service/overlay/podEvents";
import { lastWords, useAddonEvents, useAddonLogs, useRestartAddon, POSTGRES_VERSIONS, type AddonLog } from "@/features/addons";
import { useCanOnProject, Perms } from "@/features/auth";
import { ApiError } from "@/lib/api-client";
import { toastError } from "@/lib/errors";
import type { KusoAddon } from "@/types/projects";

// addonHasPods: the addon runs pods of its own. An external database or one
// on the shared instance server has none to read or restart.
export function addonHasPods(cr: KusoAddon | undefined): boolean {
  if (!cr || cr.spec.useInstanceAddon) return false;
  return !cr.spec.external || !!cr.spec.pooler?.enabled;
}

export function LogsTab({ project, addon }: { project: string; addon: string }) {
  const canRead = useCanOnProject(project, Perms.Deploy);
  const logs = useAddonLogs(project, addon, { enabled: canRead, tail: 300 });
  const events = useAddonEvents(project, addon, true);
  const old = logs.error instanceof ApiError && logs.error.status === 404;
  return (
    <div className="space-y-4 p-5">
      <section aria-labelledby="addon-logs-h" className="space-y-2">
        <div className="flex items-center justify-between gap-2">
          <h2 id="addon-logs-h" className="text-sm font-semibold text-[var(--text-primary)]">
            Logs <span className="font-normal text-[var(--text-secondary)]">· last lines per container</span>
          </h2>
          {canRead && <RestartAddonButton project={project} addon={addon} />}
        </div>
        {!canRead ? (
          <p className="text-xs text-[var(--text-secondary)]">
            Reading a datastore&apos;s logs needs editor access: they can contain the data in a failed statement.
          </p>
        ) : logs.isPending ? (
          <LoadingState kind="inline" />
        ) : old ? (
          <p className="text-xs text-[var(--text-secondary)]">This server doesn&apos;t serve addon logs yet.</p>
        ) : logs.isError ? (
          <QueryErrorState what="addon logs" error={logs.error} onRetry={() => void logs.refetch()} />
        ) : logs.data.length === 0 ? (
          <p className="text-xs text-[var(--text-secondary)]">Nothing has started yet, so there is nothing to read. The events below say why.</p>
        ) : (
          logs.data.map((l) => <LogBlock key={`${l.pod}/${l.container}/${l.previous ? "p" : "c"}`} log={l} />)
        )}
      </section>
      <section aria-labelledby="addon-events-h" className="rounded-md border border-[var(--border-subtle)] bg-[var(--bg-secondary)]">
        <h2 id="addon-events-h" className="border-b border-[var(--border-subtle)] px-3 py-2 text-xs font-medium text-[var(--text-tertiary)]">
          Events
        </h2>
        {events.isPending ? (
          <LoadingState kind="inline" className="px-3 py-3" />
        ) : events.isError ? (
          <p className="px-3 py-3 text-xs text-[var(--text-secondary)]">Couldn&apos;t load events.</p>
        ) : events.data.length === 0 ? (
          <p className="px-3 py-3 text-xs text-[var(--text-tertiary)]">No recent events for this addon.</p>
        ) : (
          <EventRows events={collapseEvents(events.data)} />
        )}
      </section>
    </div>
  );
}

function LogBlock({ log }: { log: AddonLog }) {
  return (
    <div className="overflow-hidden rounded-md border border-[var(--border-subtle)] bg-[var(--bg-secondary)]">
      <p className="border-b border-[var(--border-subtle)] px-3 py-1.5 font-mono text-xs text-[var(--text-secondary)]">
        {log.pod} · {log.container}
        {log.previous && <span className="text-[var(--warning)]"> · before its last restart</span>}
      </p>
      {log.lines.length > 0 ? (
        <pre tabIndex={0} role="region" aria-label={`Log of ${log.pod}`} className="max-h-96 overflow-auto whitespace-pre-wrap break-words p-3 font-mono text-xs text-[var(--text-primary)]">
          <AnsiText text={log.lines.join("\n")} />
        </pre>
      ) : (
        <p className="px-3 py-3 text-xs text-[var(--text-secondary)]">{log.error ?? "Nothing logged yet."}</p>
      )}
    </div>
  );
}

// AddonProblemCard sits on the overview of an addon that isn't serving: the
// cause, what it last logged, and a restart.
export function AddonProblemCard({
  project,
  addon,
  label,
  detail,
  changeVersion,
  onLogs,
}: {
  project: string;
  addon: string;
  label: string;
  detail?: string;
  // The version of a Postgres that never started, which may still change.
  changeVersion?: string;
  onLogs: () => void;
}) {
  const canRead = useCanOnProject(project, Perms.Deploy);
  const logs = useAddonLogs(project, addon, { enabled: canRead });
  const words = logs.data ? lastWords(logs.data, 12) : null;
  return (
    <section role="status" aria-label={label} className="rounded-lg border border-[var(--danger)]/40 bg-[var(--error-subtle)] p-4">
      <div className="flex items-start gap-3">
        <AlertTriangle aria-hidden className="mt-0.5 h-4 w-4 shrink-0 text-[var(--danger)]" />
        <div className="min-w-0 flex-1 space-y-2">
          <p className="text-sm font-semibold text-[var(--text-primary)]">{label}</p>
          {detail && <p className="break-words text-sm text-[var(--text-primary)]">{detail}</p>}
          {words && (
            <div>
              <p className="text-xs text-[var(--text-secondary)]">
                Last log lines of <span className="font-mono">{words.pod}</span>
                {words.previous ? " before its last restart" : ""}
              </p>
              <pre tabIndex={0} role="region" aria-label="Last log lines" className="mt-1 max-h-60 overflow-auto whitespace-pre-wrap break-words rounded-md border border-[var(--border-subtle)] bg-[var(--bg-primary)] p-2.5 font-mono text-xs text-[var(--text-primary)]">
                <AnsiText text={words.lines.join("\n")} />
              </pre>
            </div>
          )}
          <div className="flex flex-wrap gap-2">
            <Button size="sm" variant="secondary" onClick={onLogs}>
              Logs and events
            </Button>
            {canRead && changeVersion !== undefined && (
              <ChangeVersionButton project={project} addon={addon} version={changeVersion} />
            )}
            {canRead && <RestartAddonButton project={project} addon={addon} />}
          </div>
        </div>
      </div>
    </section>
  );
}

// ChangeVersionButton picks another Postgres for an addon whose image never
// started; nothing was written yet, so no data is at stake.
export function ChangeVersionButton({ project, addon, version }: { project: string; addon: string; version: string }) {
  const qc = useQueryClient();
  const [open, setOpen] = useState(false);
  const choices = POSTGRES_VERSIONS.filter((v) => v !== version);
  const [next, setNext] = useState<string>(choices[0]);
  const change = useMutation({
    meta: { skipGlobalErrorToast: true },
    mutationFn: () => updateAddon(project, addon, { version: next }),
    onSuccess: () => {
      toast.success(`${addon} is starting on Postgres ${next}`);
      qc.invalidateQueries({ queryKey: ["projects", project, "addons"] });
      setOpen(false);
    },
    onError: (e) => toastError(e, "Couldn't change the version"),
  });
  return (
    <>
      <Button size="sm" variant="secondary" onClick={() => setOpen(true)}>
        Change version
      </Button>
      <ConfirmDialog
        open={open}
        title={`Change ${addon}'s version`}
        destructive={false}
        confirmLabel="Change version"
        body={
          <div className="space-y-2">
            <p>Postgres {version || "(default)"} never started, so nothing is lost by picking another version.</p>
            <Select aria-label="Postgres version" size="sm" value={next} onChange={(e) => setNext(e.target.value)}>
              {choices.map((v) => (
                <option key={v} value={v}>
                  Postgres {v}
                </option>
              ))}
            </Select>
          </div>
        }
        pending={change.isPending}
        onCancel={() => setOpen(false)}
        onConfirm={() => change.mutate()}
      />
    </>
  );
}

export function RestartAddonButton({ project, addon }: { project: string; addon: string }) {
  const restart = useRestartAddon(project, addon);
  const [confirm, setConfirm] = useState(false);
  return (
    <>
      <Button size="sm" variant="secondary" onClick={() => setConfirm(true)} disabled={restart.isPending}>
        <RotateCw className="h-3.5 w-3.5" />
        {restart.isPending ? "Restarting…" : "Restart"}
      </Button>
      <ConfirmDialog
        open={confirm}
        title={`Restart ${addon}?`}
        destructive={false}
        confirmLabel="Restart"
        body="Instances that aren't ready are replaced; if all are ready, they restart one at a time. Clients lose their connections meanwhile. The data volume stays."
        pending={restart.isPending}
        onCancel={() => setConfirm(false)}
        onConfirm={() =>
          restart.mutate(undefined, {
            onSuccess: () => toast.success(`Restarting ${addon}`),
            onError: (e) => toastError(e, `Couldn't restart ${addon}`),
            onSettled: () => setConfirm(false),
          })
        }
      />
    </>
  );
}
