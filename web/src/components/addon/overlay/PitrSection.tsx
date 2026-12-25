"use client";

import { useState } from "react";
import Link from "next/link";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { toast } from "sonner";
import {
  getPitr,
  inWindows,
  localInstants,
  pitrQueryKey,
  purgePitr,
  restorePitr,
  setPitr,
  toLocalInput,
  utcText,
  windowBounds,
  type PitrState,
  type PitrStatus,
} from "@/features/addons";
import { addonsQueryKey } from "@/features/projects/hooks";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Callout } from "@/components/ui/callout";
import { Input } from "@/components/ui/input";
import { Select } from "@/components/ui/select";
import { Switch } from "@/components/ui/switch";
import { ConfirmDialog } from "@/components/shared/ConfirmDialog";
import { useProjectRole } from "@/features/auth";
import { relativeTime } from "@/lib/format";
import { toastError } from "@/lib/errors";

const STATE_BADGE: Record<PitrState, { label: string; variant: "neutral" | "success" | "warning" | "danger" | "info" }> = {
  off: { label: "Off", variant: "neutral" },
  starting: { label: "Starting", variant: "info" },
  archiving: { label: "Archiving", variant: "success" },
  behind: { label: "Behind", variant: "danger" },
  failed: { label: "Failing", variant: "danger" },
  gap: { label: "Gap", variant: "warning" },
};

// PitrSection is the Backups tab's point-in-time recovery block: the
// toggle, what can be restored, and the form that restores into a new addon.
export function PitrSection({ project, addon, canWrite, noWrite }: { project: string; addon: string; canWrite: boolean; noWrite: string }) {
  const qc = useQueryClient();
  const [confirmOff, setConfirmOff] = useState(false);
  const [confirmPurge, setConfirmPurge] = useState(false);
  const isAdmin = useProjectRole(project) === "admin";
  const q = useQuery({
    queryKey: pitrQueryKey(project, addon),
    queryFn: () => getPitr(project, addon),
    refetchInterval: (query) => {
      const d = query.state.data;
      return d?.restore?.phase === "running" || (d?.enabled && d.windows.length === 0) ? 10_000 : 60_000;
    },
  });
  const toggle = useMutation({
    mutationFn: (enabled: boolean) => setPitr(project, addon, enabled),
    onSuccess: (st) => {
      toast.success(st.enabled ? "Point-in-time recovery on" : "Point-in-time recovery off");
      setConfirmOff(false);
      qc.setQueryData(pitrQueryKey(project, addon), st);
      qc.invalidateQueries({ queryKey: addonsQueryKey(project) });
    },
    onError: (e) => toastError(e, "Couldn't change point-in-time recovery"),
  });

  const purge = useMutation({
    mutationFn: () => purgePitr(project, addon),
    onSuccess: (r) => {
      toast.success(`Deleted ${r.objects} archived objects`);
      setConfirmPurge(false);
      qc.invalidateQueries({ queryKey: pitrQueryKey(project, addon) });
    },
    onError: (e) => toastError(e, "Couldn't delete the archive"),
  });

  if (q.isPending) return null;
  if (q.isError) {
    return (
      <Callout tone="warning" title="Couldn't read point-in-time recovery">
        <span className="font-mono text-xs">{q.error instanceof Error ? q.error.message : "load failed"}</span>
      </Callout>
    );
  }
  const st = q.data;
  if (!st.supported && !st.enabled && !st.restore) return null;
  const badge = STATE_BADGE[st.state] ?? STATE_BADGE.off;

  return (
    <section className="rounded-md border border-[var(--border-subtle)] bg-[var(--bg-secondary)] p-4">
      <header className="mb-3 flex items-center justify-between">
        <h2 className="font-heading text-sm font-semibold tracking-tight">Point-in-time recovery</h2>
        {st.supported && <Badge variant={badge.variant}>{badge.label}</Badge>}
      </header>
      <div className="space-y-3">
        {st.restore && <RestoreResult restore={st.restore} />}
        {st.supported && (
          <div className="space-y-1">
            <div className="flex items-center gap-2 text-sm">
              <Switch
                on={st.enabled}
                labelledBy="pitr-label"
                describedBy="pitr-cost"
                disabled={!canWrite || toggle.isPending}
                onChange={(on) => (on ? toggle.mutate(true) : setConfirmOff(true))}
              />
              <span id="pitr-label">Archive every change to S3</span>
            </div>
            <p id="pitr-cost" className="text-xs text-[var(--text-tertiary)]">
              Adds one small helper process, a 2 GiB volume, and bucket space for daily base backups plus WAL. The database is not
              restarted.
            </p>
          </div>
        )}
        {st.detail && (st.state === "behind" || st.state === "failed" || st.state === "gap") ? (
          <Callout tone={st.state === "gap" ? "warning" : "danger"}>{st.detail}</Callout>
        ) : (
          st.detail && <p className="text-xs text-[var(--text-tertiary)]">{st.detail}</p>
        )}
        {st.enabled && st.lastArchivedAt && (
          <p className="text-xs text-[var(--text-secondary)]" title={utcText(new Date(st.lastArchivedAt))}>
            Archived up to {relativeTime(st.lastArchivedAt)}
          </p>
        )}
        {st.windows.length > 0 ? (
          <RestoreForm project={project} addon={addon} status={st} canWrite={canWrite} noWrite={noWrite} />
        ) : (
          st.enabled && (
            <p className="text-xs text-[var(--text-tertiary)]">
              Nothing to restore to yet. The first restorable time is when the first base backup finishes.
            </p>
          )
        )}
        {!st.enabled && st.windows.length > 0 && isAdmin && (
          <Button size="sm" variant="outline" disabled={purge.isPending} onClick={() => setConfirmPurge(true)}>
            Delete the archive
          </Button>
        )}
      </div>
      <ConfirmDialog
        open={confirmPurge}
        title="Delete the recovery archive?"
        body="Every base backup and WAL segment archived for this addon is deleted. It can't be restored to a point in time after this. Scheduled backups are kept."
        typeToConfirm={addon}
        confirmLabel="Delete archive"
        pending={purge.isPending}
        onConfirm={() => purge.mutate()}
        onCancel={() => setConfirmPurge(false)}
      />
      <ConfirmDialog
        open={confirmOff}
        title="Turn off point-in-time recovery?"
        body="Changes from now on can't be recovered to a point in time. What is already archived stays restorable."
        confirmLabel="Turn off"
        destructive
        pending={toggle.isPending}
        onConfirm={() => toggle.mutate(false)}
        onCancel={() => setConfirmOff(false)}
      />
    </section>
  );
}

export function RestoreResult({ restore }: { restore: NonNullable<PitrStatus["restore"]> }) {
  const target = utcText(new Date(restore.targetTime));
  if (restore.phase === "done") {
    return (
      <Callout tone="success" role="status" title={`Restored from ${restore.sourceAddon} to ${target}`}>
        {restore.recoveredTo
          ? `Last transaction in this copy: ${utcText(new Date(restore.recoveredTo))}.`
          : "No transaction after the base backup was needed."}
      </Callout>
    );
  }
  if (restore.phase === "failed") {
    return (
      <Callout tone="danger" title={`Restore from ${restore.sourceAddon} to ${target} failed`}>
        {restore.message}
      </Callout>
    );
  }
  return (
    <Callout tone="info" role="status" title={`Restoring from ${restore.sourceAddon} to ${target}`}>
      {restore.message || "Starting"}
    </Callout>
  );
}

const NAME_RE = /^[a-z0-9]([a-z0-9-]*[a-z0-9])?$/;

function RestoreForm({
  project,
  addon,
  status,
  canWrite,
  noWrite,
}: {
  project: string;
  addon: string;
  status: PitrStatus;
  canWrite: boolean;
  noWrite: string;
}) {
  const qc = useQueryClient();
  const short = addon.startsWith(`${project}-`) ? addon.slice(project.length + 1) : addon;
  const [when, setWhen] = useState("");
  const [second, setSecond] = useState(false);
  const [into, setInto] = useState(`${short}-restored`);
  const [started, setStarted] = useState<string | null>(null);
  // In the hour repeated when clocks go back, the field's time names two
  // instants; the reader picks which.
  const instants = localInstants(when);
  const target = (second ? instants[1] : undefined) ?? instants[0] ?? null;
  const bounds = status.windows.map(windowBounds);
  const ok = target !== null && inWindows(target, status.windows);
  const nameOk = NAME_RE.test(into);
  const restore = useMutation({
    mutationFn: () => {
      if (!target) throw new Error("pick a time");
      return restorePitr(project, addon, target.toISOString(), into);
    },
    onSuccess: (res) => {
      setStarted(res.addon);
      qc.invalidateQueries({ queryKey: addonsQueryKey(project) });
    },
    onError: (e) => toastError(e, "Restore failed"),
  });

  return (
    <form
      className="space-y-3 border-t border-[var(--border-subtle)] pt-3"
      onSubmit={(e) => {
        e.preventDefault();
        if (ok && nameOk && canWrite && !restore.isPending) restore.mutate();
      }}
    >
      <div>
        <h3 className="text-xs font-medium text-[var(--text-secondary)]">Restore to a point in time</h3>
        <p className="mt-0.5 text-xs text-[var(--text-tertiary)]">
          Creates a new addon with the data as it was. {short} is not changed and no service is moved.
        </p>
      </div>
      <ul className="space-y-0.5 text-xs text-[var(--text-secondary)]">
        {bounds.map((b, i) => (
          <li key={status.windows[i].generation} title={`${utcText(b.min)} to ${utcText(b.max)}`}>
            {b.min.toLocaleString()} to {b.max.toLocaleString()}
          </li>
        ))}
      </ul>
      <div className="flex flex-wrap items-end gap-3">
        <div className="space-y-1">
          <label htmlFor="pitr-when" className="block text-xs font-medium text-[var(--text-secondary)]">
            Time (your time zone)
          </label>
          <Input
            id="pitr-when"
            type="datetime-local"
            step={1}
            min={toLocalInput(bounds[0].min)}
            max={toLocalInput(bounds[bounds.length - 1].max)}
            value={when}
            onChange={(e) => {
              setWhen(e.target.value);
              setSecond(false);
            }}
            aria-invalid={when !== "" && !ok}
            className="h-8 w-56 text-xs"
          />
        </div>
        {instants.length > 1 && (
          <div className="space-y-1">
            <label htmlFor="pitr-occurrence" className="block text-xs font-medium text-[var(--text-secondary)]">
              This time happens twice
            </label>
            <Select
              id="pitr-occurrence"
              size="sm"
              value={second ? "second" : "first"}
              onChange={(e) => setSecond(e.target.value === "second")}
              wrapperClassName="w-56"
            >
              <option value="first">First: {utcText(instants[0])}</option>
              <option value="second">Second: {utcText(instants[1])}</option>
            </Select>
          </div>
        )}
        <div className="space-y-1">
          <label htmlFor="pitr-into" className="block text-xs font-medium text-[var(--text-secondary)]">
            New addon name
          </label>
          <Input
            id="pitr-into"
            value={into}
            onChange={(e) => setInto(e.target.value.trim())}
            aria-invalid={!nameOk}
            className="h-8 w-48 font-mono text-xs"
          />
        </div>
        <Button
          type="submit"
          size="sm"
          variant="outline"
          disabled={!canWrite || !ok || !nameOk || restore.isPending}
          title={canWrite ? undefined : noWrite}
        >
          {restore.isPending ? "Starting…" : "Restore into new addon"}
        </Button>
      </div>
      {target && (
        <p className={ok ? "text-xs text-[var(--text-tertiary)]" : "text-xs text-[var(--error)]"}>
          {ok ? utcText(target) : `${utcText(target)} is outside the restorable times above.`}
        </p>
      )}
      {!nameOk && <p className="text-xs text-[var(--error)]">Use lowercase letters, digits and dashes.</p>}
      {started && (
        <Callout tone="info" role="status" title={`Restoring into ${started}`}>
          <Link
            href={`/projects/${encodeURIComponent(project)}?addon=${encodeURIComponent(`${project}-${started}`)}&tab=backups`}
            className="text-[var(--link)] underline underline-offset-2"
          >
            Open {started}
          </Link>{" "}
          to follow it. Nothing uses the copy until you subscribe a service.
        </Callout>
      )}
    </form>
  );
}
