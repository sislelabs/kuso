"use client";

import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { toast } from "sonner";
import {
  canRollBack,
  canSwitch,
  getUpgrade,
  rollbackUpgrade,
  startUpgrade,
  switchUpgrade,
  upgradePhaseText,
  upgradeQueryKey,
  upgradeSupported,
  upgradeTargets,
  type AddonUpgrade,
} from "@/features/addons";
import { addonsQueryKey } from "@/features/projects/hooks";
import { Button } from "@/components/ui/button";
import { Callout } from "@/components/ui/callout";
import { Input } from "@/components/ui/input";
import { Select } from "@/components/ui/select";
import { ConfirmDialog } from "@/components/shared/ConfirmDialog";
import { toastError } from "@/lib/errors";
import { useNoWriteReason } from "@/features/auth";
import { ENV_GROUP_LABEL } from "@/lib/env-group";
import type { KusoAddon } from "@/types/projects";

const NAME_RE = /^[a-z0-9]([a-z0-9-]*[a-z0-9])?$/;

// UpgradeSection copies a Postgres addon into a new one and switches to it.
export function UpgradeSection({
  project,
  addon,
  cr,
  canWrite,
}: {
  project: string;
  addon: string;
  cr: KusoAddon;
  canWrite: boolean;
}) {
  const qc = useQueryClient();
  const [confirming, setConfirming] = useState<"switch" | "rollback" | null>(null);
  const [again, setAgain] = useState(false);
  const [saveFirst, setSaveFirst] = useState(true);
  const q = useQuery({
    queryKey: upgradeQueryKey(project, addon),
    queryFn: () => getUpgrade(project, addon),
    refetchInterval: (query) => (query.state.data?.busy ? 5_000 : false),
  });
  const done = (u: AddonUpgrade) => {
    qc.setQueryData(upgradeQueryKey(project, addon), u);
    qc.invalidateQueries({ queryKey: addonsQueryKey(project) });
    qc.invalidateQueries({ queryKey: ["projects", project] });
    setConfirming(null);
    setAgain(false);
  };
  const act = useMutation({
    mutationFn: (what: "switch" | "rollback") =>
      what === "switch"
        ? switchUpgrade(project, addon, q.data?.holdsData ? { confirmReplace: q.data.targetAddon, skipSnapshot: !saveFirst } : {})
        : rollbackUpgrade(project, addon),
    onSuccess: (u) => {
      toast.success(u.phase === "rolling-back" ? "Rolling back" : "Switch started");
      done(u);
    },
    onError: (e) => toastError(e, "Upgrade failed"),
  });

  if (q.isPending) return null;
  const supported = upgradeSupported(cr.spec, cr.metadata.labels?.["kuso.sislelabs.com/env"]);
  const u = q.data ?? null;
  if (!u && (!supported || q.isError)) return null;
  const isSource = !u || u.sourceAddon === shortName(project, addon);
  const restartable = u && !u.busy && isSource && u.phase !== "switched";

  return (
    <section className="rounded-md border border-[var(--border-subtle)] bg-[var(--bg-secondary)] p-4">
      <h2 className="text-sm font-semibold">Upgrade, move to a bigger disk or to high availability</h2>
      <p className="mt-1 text-xs text-[var(--text-tertiary)]">
        Copies this database into a new addon and compares the two. Services move only when you switch.
      </p>
      <div className="mt-3 space-y-3">
        {u && <UpgradeStatus u={u} />}
        {u && (canSwitch(u) || canRollBack(u)) && (
          <div className="flex flex-wrap gap-2">
            {canSwitch(u) && (
              <Button size="sm" disabled={!canWrite || act.isPending} onClick={() => setConfirming("switch")}>
                Switch services to {u.targetAddon}
              </Button>
            )}
            {canRollBack(u) && (
              <Button size="sm" variant="outline" disabled={!canWrite || act.isPending} onClick={() => setConfirming("rollback")}>
                Roll back to {u.sourceAddon}
              </Button>
            )}
          </div>
        )}
        {restartable && !again && (
          <Button size="sm" variant="outline" disabled={!canWrite} onClick={() => setAgain(true)}>
            Copy again
          </Button>
        )}
        {supported && (!u || (restartable && again)) && (
          <StartForm project={project} addon={addon} cr={cr} canWrite={canWrite} previous={u} onStarted={done} />
        )}
      </div>
      {u && (
        <ConfirmDialog
          open={confirming !== null}
          title={confirming === "rollback" ? `Roll back to ${u.sourceAddon}?` : `Switch to ${u.targetAddon}?`}
          body={
            confirming === "rollback" ? (
              <p>
                Services go back to {u.sourceAddon}. What they wrote to {u.targetAddon} since the switch is not copied back.
              </p>
            ) : (
              <>
                <p>
                  {u.sourceAddon} becomes read-only, so writes fail until it is copied once more and services have
                  restarted. The copy is compared first; if it doesn&apos;t match, nothing moves.
                </p>
                {u.holdsData && <ReplaceWarning u={u} saveFirst={saveFirst} onSaveFirst={setSaveFirst} />}
              </>
            )
          }
          typeToConfirm={confirming === "rollback" ? u.sourceAddon : u.targetAddon}
          confirmLabel={confirming === "rollback" ? "Roll back" : "Switch"}
          pending={act.isPending}
          onConfirm={() => confirming && act.mutate(confirming)}
          onCancel={() => setConfirming(null)}
        />
      )}
    </section>
  );
}

function shortName(project: string, addon: string): string {
  return addon.startsWith(`${project}-`) ? addon.slice(project.length + 1) : addon;
}

function ReplaceWarning({
  u,
  saveFirst,
  onSaveFirst,
}: {
  u: AddonUpgrade;
  saveFirst: boolean;
  onSaveFirst: (v: boolean) => void;
}) {
  return (
    <div className="mt-2 space-y-2">
      <p className="font-medium text-[var(--danger)]">
        {u.targetAddon} holds what services wrote to it after the last switch. Copying again erases that data.
      </p>
      <label className="flex items-center gap-2 text-xs">
        <input type="checkbox" checked={saveFirst} onChange={(e) => onSaveFirst(e.target.checked)} />
        Back it up first (needs a backup schedule on {u.targetAddon})
      </label>
    </div>
  );
}

function UpgradeStatus({ u }: { u: AddonUpgrade }) {
  const { tone, title } = upgradePhaseText(u);
  return (
    <Callout tone={tone} role="status" title={title}>
      <div className="space-y-1">
        {u.message && <p>{u.message}</p>}
        {u.snapshot && <p>Backing up what {u.targetAddon} holds first.</p>}
        {u.phase === "rolled-back" && <p>{u.targetAddon} still holds what was written to it since the switch.</p>}
        {u.tables !== undefined && u.rows !== undefined && (
          <p>
            {u.tables} tables, {u.rows} rows ({u.targetHA ? "HA " : ""}Postgres {u.targetVersion}).{" "}
            {u.drift ? "The old database changed during the copy; the switch copies again." : "Everything matches."}
          </p>
        )}
        {u.services && u.services.length > 0 && <p>Moved: {u.services.join(", ")}</p>}
        {u.warnings?.map((w) => <p key={w}>{w}</p>)}
        {u.blockers.length > 0 && (
          <>
            <p>Can&apos;t switch yet:</p>
            <ul className="list-disc pl-4">
              {u.blockers.map((b) => (
                <li key={b}>{b}</li>
              ))}
            </ul>
          </>
        )}
      </div>
    </Callout>
  );
}

function StartForm({
  project,
  addon,
  cr,
  canWrite,
  previous,
  onStarted,
}: {
  project: string;
  addon: string;
  cr: KusoAddon;
  canWrite: boolean;
  previous: AddonUpgrade | null;
  onStarted: (u: AddonUpgrade) => void;
}) {
  const noWrite = useNoWriteReason(project, cr.metadata.labels?.[ENV_GROUP_LABEL]);
  const targets = upgradeTargets(cr.spec.version);
  const [to, setTo] = useState(previous?.targetVersion ?? targets[targets.length - 1] ?? "");
  const [into, setInto] = useState(previous?.targetAddon ?? `${shortName(project, addon)}-new`);
  const [storage, setStorage] = useState("");
  const [variant, setVariant] = useState(cr.spec.variant ?? "");
  const [ha, setHA] = useState(false);
  const [confirming, setConfirming] = useState(false);
  const [saveFirst, setSaveFirst] = useState(true);
  const nameOk = NAME_RE.test(into);
  const replaces = previous?.holdsData ? previous : null;
  const start = useMutation({
    mutationFn: () =>
      startUpgrade(project, addon, {
        into,
        to,
        ...(previous ? {} : ha ? { ha } : { variant: variant || "standard" }),
        ...(storage.trim() && !previous ? { storageSize: storage.trim() } : {}),
        ...(replaces ? { confirmReplace: replaces.targetAddon, skipSnapshot: !saveFirst } : {}),
      }),
    onSuccess: (u) => {
      toast.success(`Copying into ${u.targetAddon}`);
      onStarted(u);
    },
    onError: (e) => toastError(e, "Couldn't start the copy"),
  });
  return (
    <form
      className="space-y-3"
      onSubmit={(e) => {
        e.preventDefault();
        if (!nameOk || !canWrite || start.isPending) return;
        if (replaces) setConfirming(true);
        else start.mutate();
      }}
    >
      <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
        <div className="space-y-1">
          <label htmlFor="upgrade-into" className="block text-xs font-medium text-[var(--text-secondary)]">
            New addon name
          </label>
          <Input
            id="upgrade-into"
            value={into}
            disabled={previous !== null}
            onChange={(e) => setInto(e.target.value.trim())}
            aria-invalid={!nameOk}
            className="h-8 font-mono text-xs"
          />
        </div>
        <div className="space-y-1">
          <label htmlFor="upgrade-to" className="block text-xs font-medium text-[var(--text-secondary)]">
            Postgres version
          </label>
          <Select id="upgrade-to" size="sm" value={to} disabled={previous !== null} onChange={(e) => setTo(e.target.value)} className="font-mono">
            {targets.map((v) => (
              <option key={v} value={v}>
                {v}
              </option>
            ))}
          </Select>
        </div>
        {!previous && (
          <>
            <div className="space-y-1">
              <label htmlFor="upgrade-storage" className="block text-xs font-medium text-[var(--text-secondary)]">
                Storage size
              </label>
              <Input
                id="upgrade-storage"
                value={storage}
                onChange={(e) => setStorage(e.target.value)}
                placeholder={cr.spec.storageSize || "Same as now"}
                className="h-8 font-mono text-xs"
              />
            </div>
            <div className="space-y-1">
              <label htmlFor="upgrade-variant" className="block text-xs font-medium text-[var(--text-secondary)]">
                Variant
              </label>
              <Select id="upgrade-variant" size="sm" value={ha ? "" : variant} disabled={ha} onChange={(e) => setVariant(e.target.value)}>
                <option value="">Standard</option>
                <option value="pgvector">pgvector</option>
                <option value="postgis">PostGIS (amd64 nodes)</option>
              </Select>
            </div>
          </>
        )}
      </div>
      {!previous && (
        <div>
          <label className="flex items-center gap-2 text-xs">
            <input
              type="checkbox"
              checked={ha}
              onChange={(e) => setHA(e.target.checked)}
              disabled={cr.spec.variant === "postgis"}
              className="h-3.5 w-3.5 accent-[var(--accent)]"
            />
            High availability: three servers with automatic failover
          </label>
          <p className="mt-1 pl-5 text-xs text-[var(--text-tertiary)]">
            {cr.spec.variant === "postgis"
              ? "Not available with PostGIS."
              : "Uses three times the disk and memory. pgvector is included."}
          </p>
        </div>
      )}
      <Button
        type="submit"
        size="sm"
        variant="outline"
        disabled={!canWrite || !nameOk || !to || start.isPending}
        title={canWrite ? undefined : noWrite}
      >
        {start.isPending ? "Starting…" : previous ? "Copy again" : "Copy into new addon"}
      </Button>
      {replaces && (
        <ConfirmDialog
          open={confirming}
          title={`Replace the data in ${replaces.targetAddon}?`}
          body={<ReplaceWarning u={replaces} saveFirst={saveFirst} onSaveFirst={setSaveFirst} />}
          typeToConfirm={replaces.targetAddon}
          confirmLabel="Replace and copy again"
          pending={start.isPending}
          onConfirm={() => start.mutate()}
          onCancel={() => setConfirming(false)}
        />
      )}
    </form>
  );
}
