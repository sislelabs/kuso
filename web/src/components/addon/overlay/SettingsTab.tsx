"use client";

import { addonReaders } from "@/features/addons/readers";
import { useEnvironments } from "@/features/projects";
import { Labeled } from "@/components/ui/labeled";
import { Select } from "@/components/ui/select";
import { useEffect, useState } from "react";
import { useQueryClient, useMutation } from "@tanstack/react-query";
import {
  deleteAddon,
  disableAddonPublicTCP,
  enableAddonPublicTCP,
  resyncExternalAddon,
  resyncInstanceAddon,
  setAddonPlacement,
  updateAddon,
  type UpdateAddonBody,
} from "@/features/projects";
import { Button } from "@/components/ui/button";
import { SaveButton } from "@/components/shared/SaveButton";
import { Input } from "@/components/ui/input";
import { ConfirmDialog } from "@/components/shared/ConfirmDialog";
import { api } from "@/lib/api-client";
import {
  AlertTriangle,
  Globe,
  Lock,
  MapPin,
  Plus,
  RefreshCw,
  Settings,
  Trash2,
  X,
} from "lucide-react";
import { useNodes } from "@/features/cluster";
import { cn, serviceShortName } from "@/lib/utils";
import { toast } from "sonner";
import { toastError } from "@/lib/errors";
import { useAddonOverlayDirty } from "@/components/addon/AddonOverlay";
import { nodeMatchesLabels, placementLabels } from "./placementLabels";
import { useCan, useCanOnProject, Perms } from "@/features/auth";
import { POSTGRES_VERSIONS } from "@/features/addons";
import { addonBlast } from "@/lib/blast-radius";
import { poolerForm, poolerPatch } from "./poolerPatch";
import { UpgradeSection } from "./UpgradeSection";
import { ENV_GROUP_LABEL } from "@/lib/env-group";

// addonReconcileState reads the addon CR's real helm-reconcile condition
// instead of inferring health from the form's dirty flag. "in sync" must
// mean the deployed release actually matches the spec — NOT merely "the
// form has no unsaved edits". An addon stuck in ReleaseFailed (the
// cluster-wide-outage condition) has a clean form but is emphatically not
// in sync; conflating the two is exactly the kind of status that lies.
type ReconcileState = "failed" | "synced" | "unknown";
function addonReconcileState(cr?: import("@/types/projects").KusoAddon): ReconcileState {
  const conds = (cr?.status?.conditions as
    | Array<{ type?: string; status?: string }>
    | undefined) ?? undefined;
  if (!conds) return "unknown";
  const releaseFailed = conds.find((c) => c.type === "ReleaseFailed");
  if (releaseFailed && String(releaseFailed.status).toLowerCase() === "true") {
    return "failed";
  }
  const deployed = conds.find((c) => c.type === "Deployed");
  if (deployed && String(deployed.status).toLowerCase() === "true") {
    return "synced";
  }
  // Conditions present but neither failed nor deployed-true → can't claim
  // "in sync"; say nothing rather than assert a false green.
  return "unknown";
}

export function SettingsTab({
  project,
  addon,
  cr,
  onClose,
}: {
  project: string;
  addon: string;
  cr?: import("@/types/projects").KusoAddon;
  onClose: () => void;
}) {
  const qc = useQueryClient();
  const [confirming, setConfirming] = useState(false);
  const [purgeData, setPurgeData] = useState(false);
  const short = serviceShortName(project, addon);
  const del = useMutation({
    mutationFn: () =>
      purgeData
        ? api(
            `/api/projects/${encodeURIComponent(project)}/addons/${encodeURIComponent(addon)}?confirm=${encodeURIComponent(addon)}&purgeData=true`,
            { method: "DELETE" },
          )
        : deleteAddon(project, addon),
    onSuccess: () => {
      toast.success(`Addon ${short} deleted`);
      qc.invalidateQueries({ queryKey: ["projects", project] });
      qc.invalidateQueries({ queryKey: ["projects", project, "addons"] });
      // Connection details (DSN, TLS, pooler) render from this cache.
      qc.invalidateQueries({ queryKey: ["addons", project] });
      onClose();
    },
    onError: (e) => toastError(e, "Delete failed"),
  });
  // An external addon is a pointer to someone else's database. kuso runs no
  // pod for it, so everything that configures a pod — placement, public TCP,
  // password resync, engine version, tier, storage, HA — has nothing to act
  // on. Showing those controls implies kuso can change a managed provider's
  // database, which it can't.
  const isExternal = !!cr?.spec.external?.secretName;
  const canWrite = useCanOnProject(project, Perms.AddonsWrite, cr?.metadata.labels?.[ENV_GROUP_LABEL]);
  const envs = useEnvironments(project);
  const readers = cr ? addonReaders(envs.data ?? [], project, cr.metadata.name) : [];
  const lost = !envs.data
    ? "Services in this project lose the connection immediately."
    : readers.length === 0
      ? "No service reads it."
      : `${readers.map((r) => `${r.service} (${r.env})`).join(", ")} ${readers.length === 1 ? "loses" : "lose"} the connection immediately.`;

  return (
    <div className="space-y-4 p-5">
      {isExternal ? (
        <ExternalSummarySection project={project} addon={addon} cr={cr} />
      ) : (
        <>
          <ConfigurationSection project={project} addon={addon} cr={cr} />
          {cr?.spec.useInstanceAddon && (
            <ResyncInstanceSection project={project} addon={addon} instance={cr.spec.useInstanceAddon} />
          )}
          {cr && <UpgradeSection project={project} addon={addon} cr={cr} canWrite={canWrite} />}
          <PlacementSection project={project} addon={addon} cr={cr} />
          <PublicTCPSection project={project} addon={addon} cr={cr} />
          <RepairPasswordSection project={project} addon={addon} cr={cr} />
        </>
      )}
      <section className="rounded-md border border-[var(--error)]/30 bg-[var(--error-subtle)] p-4">
        <h2 className="text-sm font-semibold">
          {isExternal ? "Disconnect addon" : "Delete addon"}
        </h2>
        <p className="mt-1 text-xs text-[var(--text-secondary)]">
          {isExternal
            ? "Removes the connection. The external database is untouched."
            : "Removes the addon. Its data is kept unless you also delete it."}
        </p>
        <Button
          variant="outline"
          size="sm"
          className="mt-3"
          onClick={() => {
            setPurgeData(false);
            setConfirming(true);
          }}
        >
          <Trash2 className="h-3.5 w-3.5" />{" "}
          {isExternal ? "Disconnect addon" : "Delete addon"}
        </Button>
        <ConfirmDialog
          open={confirming}
          title={isExternal ? `Disconnect ${short}?` : `Delete ${short}?`}
          body={
            isExternal ? (
              <p>{lost}</p>
            ) : (
              <div className="space-y-2">
                <p>{lost}</p>
                <label className="flex items-center gap-2 text-xs">
                  <input
                    type="checkbox"
                    checked={purgeData}
                    onChange={(e) => setPurgeData(e.target.checked)}
                    className="h-3.5 w-3.5"
                  />
                  Also delete data
                </label>
                <p className="text-xs text-[var(--text-tertiary)]">
                  {purgeData
                    ? "Data and credentials are deleted. No undo."
                    : `Data is kept. Bring ${short} back from Add addon; the name can't be used for a new addon until the data is deleted.`}
                </p>
              </div>
            )
          }
          typeToConfirm={short}
          confirmLabel={isExternal ? "Disconnect" : purgeData ? "Delete with data" : "Delete"}
          pending={del.isPending}
          onConfirm={() => del.mutate()}
          onCancel={() => setConfirming(false)}
        />
      </section>
    </div>
  );
}

// ConfigurationSection lets the operator change the addon's tier
// (size), engine version, HA toggle, and storage size after the
// initial create. The fields are pulled from the live CR so the
// form always reflects current state. Save sends a PATCH.
function ConfigurationSection({
  project,
  addon,
  cr,
}: {
  project: string;
  addon: string;
  cr?: import("@/types/projects").KusoAddon;
}) {
  const qc = useQueryClient();
  const initial = {
    version: cr?.spec.version ?? "",
    size: (cr?.spec.size ?? "small") as "small" | "medium" | "large",
    ha: !!cr?.spec.ha,
    storageSize: cr?.spec.storageSize ?? "",
    database: cr?.spec.database ?? "",
    pooler: !!cr?.spec.pooler?.enabled,
    poolSize: cr?.spec.pooler?.poolSize ? String(cr.spec.pooler.poolSize) : "",
    requireTLS: cr?.spec.tls === "require",
  };

  const [version, setVersion] = useState(initial.version);
  const [size, setSize] = useState<typeof initial.size>(initial.size);
  const [ha, setHa] = useState(initial.ha);
  const [storageSize, setStorageSize] = useState(initial.storageSize);
  const [database, setDatabase] = useState(initial.database);
  const [pooler, setPooler] = useState(initial.pooler);
  const [poolSize, setPoolSize] = useState(initial.poolSize);
  const [requireTLS, setRequireTLS] = useState(initial.requireTLS);

  // Re-baseline whenever the CR changes (e.g. after a successful save
  // or a parallel edit landed on the server). Without this, the form
  // would diverge from the source of truth and the dirty indicator
  // would lie.
  useEffect(() => {
    setVersion(initial.version);
    setSize(initial.size);
    setHa(initial.ha);
    setStorageSize(initial.storageSize);
    setDatabase(initial.database);
    setPooler(initial.pooler);
    setPoolSize(initial.poolSize);
    setRequireTLS(initial.requireTLS);
  }, [
    initial.version,
    initial.size,
    initial.ha,
    initial.storageSize,
    initial.database,
    initial.pooler,
    initial.poolSize,
    initial.requireTLS,
  ]);

  const versionOpen = cr?.status?.neverStarted === true && cr.spec.kind === "postgres";
  const dirty =
    version !== initial.version ||
    size !== initial.size ||
    ha !== initial.ha ||
    storageSize !== initial.storageSize ||
    database !== initial.database ||
    pooler !== initial.pooler ||
    poolSize !== initial.poolSize ||
    requireTLS !== initial.requireTLS;

  const save = useMutation({
    mutationFn: () => {
      // Only include changed fields in the patch — that way unset
      // fields can stay unset on the CR rather than being clobbered
      // with empty strings.
      const body: UpdateAddonBody = {};
      if (version !== initial.version) body.version = version.trim();
      if (size !== initial.size) body.size = size;
      if (ha !== initial.ha) body.ha = ha;
      if (storageSize !== initial.storageSize) body.storageSize = storageSize.trim();
      if (database !== initial.database) body.database = database.trim();
      const pp = poolerPatch(
        { enabled: pooler, host: "", port: "", poolSize },
        { enabled: initial.pooler, host: "", port: "", poolSize: initial.poolSize },
        false,
      );
      if (pp && "error" in pp) throw new Error(pp.error);
      if (pp) body.pooler = pp.pooler;
      if (requireTLS !== initial.requireTLS) body.tls = requireTLS ? "require" : "disable";
      return updateAddon(project, addon, body);
    },
    onSuccess: () => {
      toast.success("Configuration saved");
      qc.invalidateQueries({ queryKey: ["projects", project, "addons"] });
      // Connection details (DSN, TLS, pooler) render from this cache.
      qc.invalidateQueries({ queryKey: ["addons", project] });
    },
    onError: (e) => toastError(e, "Save failed"),
  });

  const reset = () => {
    setVersion(initial.version);
    setSize(initial.size);
    setHa(initial.ha);
    setStorageSize(initial.storageSize);
    setDatabase(initial.database);
    setPooler(initial.pooler);
    setPoolSize(initial.poolSize);
    setRequireTLS(initial.requireTLS);
  };
  // Register with the overlay shell so the unified SaveBar at the
  // bottom fires onSave + a tab-switch discards local edits cleanly
  // instead of silently leaving them dangling.
  useAddonOverlayDirty("addon-configuration", dirty, {
    onSave: () => save.mutateAsync(),
    onDiscard: reset,
    saving: save.isPending,
    saveError: save.error instanceof Error ? save.error.message : undefined,
  });

  return (
    <section className="overflow-hidden rounded-md border border-[var(--border-subtle)] bg-[var(--bg-secondary)]">
      <header className="flex items-center justify-between border-b border-[var(--border-subtle)] px-3 py-2">
        <div className="flex items-center gap-2">
          <Settings className="h-3.5 w-3.5 text-[var(--text-tertiary)]" />
          <h2 className="text-sm font-semibold">Configuration</h2>
        </div>
        {(() => {
          // Truthful status: dirty form → "unsaved"; otherwise reflect the
          // ACTUAL reconcile state, not an assumed green. A failed helm
          // upgrade shows "upgrade failed" (with the reason on hover), so
          // the badge can't claim "in sync" while the release is broken.
          if (dirty) {
            return (
              <span className="font-mono text-xs text-[var(--warning)]">unsaved</span>
            );
          }
          const rs = addonReconcileState(cr);
          if (rs === "failed") {
            const msg =
              ((cr?.status?.conditions as Array<{ type?: string; message?: string }> | undefined)
                ?.find((c) => c.type === "ReleaseFailed")?.message) || "helm upgrade failed";
            return (
              <span
                title={msg}
                className="inline-flex items-center gap-1 font-mono text-xs text-[var(--error)]"
              >
                <AlertTriangle className="h-3 w-3" /> upgrade failed
              </span>
            );
          }
          if (rs === "synced") {
            return (
              <span
                title="The settings below are applied. Whether the addon is healthy is on the Overview."
                className="font-mono text-xs text-[var(--text-tertiary)]"
              >
                settings applied
              </span>
            );
          }
          // Unknown reconcile state (no conditions yet) — don't assert green.
          return <span className="font-mono text-xs text-[var(--text-tertiary)]">—</span>;
        })()}
      </header>
      <div className="space-y-3 p-3">
        <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
          <div className="space-y-1">
            <label htmlFor="addon-settings-version" className="text-xs font-medium text-[var(--text-tertiary)]">
              Version {!versionOpen && <FixedTag />}
            </label>
            {versionOpen ? (
              <Select
                id="addon-settings-version"
                size="sm"
                aria-label="Version"
                value={version}
                onChange={(e) => setVersion(e.target.value)}
              >
                {!POSTGRES_VERSIONS.some((v) => v === version) && <option value={version}>{version || "Default"}</option>}
                {POSTGRES_VERSIONS.map((v) => (
                  <option key={v} value={v}>
                    {v}
                  </option>
                ))}
              </Select>
            ) : (
              <Input
                id="addon-settings-version"
                value={version}
                placeholder="Chart default"
                disabled
                className="h-7 font-mono text-xs opacity-60"
              />
            )}
            <p className="text-hint">
              {versionOpen
                ? "It never started, so the version can still change."
                : addonBlast("version")?.message}
            </p>
          </div>
          <div className="space-y-1">
            <label htmlFor="addon-settings-tier" className="text-xs font-medium text-[var(--text-tertiary)]">
              Tier
            </label>
            <Select
              id="addon-settings-tier"
              size="sm"
              aria-label="Tier"
              value={size}
              onChange={(e) => {
                const v = e.target.value;
                if (v === "small" || v === "medium" || v === "large") setSize(v);
              }}
              className="font-mono"
            >
              <option value="small">Small</option>
              <option value="medium">Medium</option>
              <option value="large">Large</option>
            </Select>
            <p className="text-hint">
              {addonBlast("size")?.message}
            </p>
          </div>
        </div>
        <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
          <div className="space-y-1">
            <label htmlFor="addon-settings-storage-size" className="text-xs font-medium text-[var(--text-tertiary)]">
              Storage size
            </label>
            <Input
              id="addon-settings-storage-size"
              value={storageSize}
              placeholder="e.g. 10Gi"
              onChange={(e) => setStorageSize(e.target.value)}
              className="h-7 font-mono text-xs"
            />
            <p className="text-hint">
              {addonBlast("storageSize")?.message}
            </p>
          </div>
          <div className="space-y-1">
            <label htmlFor="addon-settings-default-database" className="text-xs font-medium text-[var(--text-tertiary)]">
              Default database <FixedTag />
            </label>
            <Input
              id="addon-settings-default-database"
              value={database}
              placeholder="Project name"
              disabled
              className="h-7 font-mono text-xs opacity-60"
            />
            <p className="text-hint">
              {addonBlast("database")?.message}
            </p>
          </div>
        </div>
        <div className="rounded-md border border-[var(--border-subtle)] bg-[var(--bg-primary)] px-3 py-2">
          <label className="flex items-center gap-2">
            <input
              type="checkbox"
              checked={ha}
              disabled
              className="h-3.5 w-3.5 accent-[var(--accent)]"
            />
            <span className="text-xs font-medium text-[var(--text-secondary)]">High availability</span>
            <span className="ml-auto">
              <FixedTag />
            </span>
          </label>
          <p className="mt-1 text-hint">
            {addonBlast("ha")?.message}
          </p>
        </div>
        {(cr?.spec.kind ?? "").toLowerCase() === "postgres" && (
          <label className="flex cursor-pointer items-center gap-2 rounded-md border border-[var(--border-subtle)] bg-[var(--bg-primary)] px-3 py-2">
            <input
              type="checkbox"
              checked={pooler}
              onChange={(e) => setPooler(e.target.checked)}
              className="h-3.5 w-3.5 accent-[var(--accent)]"
            />
            <span className="text-xs font-medium">
              Connection pooling (PgBouncer)
            </span>
            <span className="ml-auto text-xs text-[var(--text-tertiary)]">
              Point apps at <span className="font-mono">{"${{ <addon>.POOLER_URL }}"}</span>
            </span>
          </label>
        )}
        {(cr?.spec.kind ?? "").toLowerCase() === "postgres" && pooler && (
          <label className="flex items-center gap-2 rounded-md border border-[var(--border-subtle)] bg-[var(--bg-primary)] px-3 py-2">
            <span className="text-xs font-medium">Pool size</span>
            <Input
              type="number"
              min={1}
              value={poolSize}
              onChange={(e) => setPoolSize(e.target.value)}
              placeholder="25"
              aria-label="Pool size"
              className="ml-auto h-7 w-24 font-mono text-xs"
            />
            <span className="text-xs text-[var(--text-tertiary)]">server connections per database/user</span>
          </label>
        )}
        {(cr?.spec.kind ?? "").toLowerCase() === "postgres" && (
          <div className="rounded-md border border-[var(--border-subtle)] bg-[var(--bg-primary)] px-3 py-2">
            <label className="flex cursor-pointer items-center gap-2">
              <input
                type="checkbox"
                checked={requireTLS}
                onChange={(e) => setRequireTLS(e.target.checked)}
                className="h-3.5 w-3.5 accent-[var(--accent)]"
              />
              <span className="text-xs font-medium">
                Require TLS on the wire
              </span>
              <span className="ml-auto font-mono text-xs text-[var(--text-tertiary)]">
                {requireTLS ? "sslmode=require" : "sslmode=disable"}
              </span>
            </label>
            {requireTLS !== initial.requireTLS && (
              <p className="mt-1.5 pl-5 text-xs leading-relaxed text-[var(--warning)]">
                The DB pod restarts {requireTLS ? "serving" : "without"} TLS and the
                conn secret re-renders with the new sslmode — but services keep the
                OLD value until their pods restart. Redeploy or restart every
                subscribed service after saving.
              </p>
            )}
            <p className="mt-1.5 pl-5 text-xs leading-relaxed text-[var(--text-tertiary)]">
              Data is untouched (pod template + conn secret only). Go/pgx and libpq
              accept the self-signed cert under require; default node-postgres
              rejects it.
            </p>
          </div>
        )}
      </div>
      <footer className="flex items-center justify-end gap-2 border-t border-[var(--border-subtle)] px-3 py-2">
        <Button
          size="sm"
          variant="ghost"
          disabled={!dirty || save.isPending}
          onClick={reset}
        >
          Reset
        </Button>
        <SaveButton dirty={dirty} saving={save.isPending} onClick={() => save.mutate()} label="Save configuration" />
      </footer>
    </section>
  );
}

// ExternalSummarySection is the whole settings surface for an addon that
// points at a database kuso does not run. There is nothing to configure —
// engine version, tier, storage, HA and placement all belong to the provider —
// so the panel states what kuso actually does here instead of showing a column
// of disabled inputs that imply otherwise.
function ExternalSummarySection({
  project,
  addon,
  cr,
}: {
  project: string;
  addon: string;
  cr?: import("@/types/projects").KusoAddon;
}) {
  const qc = useQueryClient();
  const secretName = cr?.spec.external?.secretName ?? "";
  const isPostgres = (cr?.spec.kind ?? "").toLowerCase() === "postgres";
  const base = poolerForm(cr?.spec.pooler);
  const baseKey = JSON.stringify(base);
  const [form, setForm] = useState(base);
  useEffect(() => {
    setForm(JSON.parse(baseKey) as typeof base);
  }, [baseKey]);
  const dirty = JSON.stringify(form) !== baseKey;

  const invalidate = () => {
    qc.invalidateQueries({ queryKey: ["projects", project, "addons"] });
    // Connection details (DSN, TLS, pooler) render from this cache.
    qc.invalidateQueries({ queryKey: ["addons", project] });
  };
  const resync = useMutation({
    mutationFn: () => resyncExternalAddon(project, addon),
    onSuccess: () => {
      toast.success("Credentials re-mirrored — services pick them up on their next restart");
      invalidate();
    },
    onError: (e) => toastError(e, "Resync failed"),
  });
  const save = useMutation({
    mutationFn: () => {
      const pp = poolerPatch(form, base, true);
      if (pp && "error" in pp) throw new Error(pp.error);
      return updateAddon(project, addon, pp ? { pooler: pp.pooler } : {});
    },
    onSuccess: () => {
      toast.success("Pooler saved");
      invalidate();
    },
    onError: (e) => toastError(e, "Save failed"),
  });
  useAddonOverlayDirty("addon-external-pooler", dirty, {
    onSave: () => save.mutateAsync(),
    onDiscard: () => setForm(base),
    saving: save.isPending,
    saveError: save.error instanceof Error ? save.error.message : undefined,
  });

  return (
    <section className="space-y-3 rounded-md border border-[var(--border-subtle)] p-4">
      <div>
        <h2 className="text-sm font-semibold">Externally managed</h2>
        <p className="mt-1 text-xs text-[var(--text-secondary)]">
          This addon points at a database kuso doesn&apos;t run. Engine version,
          tier, storage, backups and availability are all managed by the
          provider — kuso only stores the credentials and hands them to every
          subscribed service.
        </p>
      </div>

      <dl className="grid grid-cols-[auto_1fr] gap-x-4 gap-y-1.5 font-mono text-xs">
        <dt className="text-[var(--text-tertiary)]">credentials</dt>
        <dd className="truncate">{secretName || "—"}</dd>
      </dl>

      {isPostgres && (
        <div className="space-y-2 rounded-md border border-[var(--border-subtle)] bg-[var(--bg-primary)] px-3 py-2">
          <label className="flex cursor-pointer items-center gap-2">
            <input
              type="checkbox"
              checked={form.enabled}
              onChange={(e) => setForm({ ...form, enabled: e.target.checked })}
              className="h-3.5 w-3.5 accent-[var(--accent)]"
            />
            <span className="text-xs font-medium">Connection pooling (PgBouncer)</span>
            <span className="ml-auto text-xs text-[var(--text-tertiary)]">
              Point apps at <span className="font-mono">{"${{ <addon>.POOLER_URL }}"}</span>
            </span>
          </label>
          {form.enabled && (
            <div className="flex flex-wrap items-end gap-2 pl-5">
              <Labeled label="Provider host" className="min-w-40 flex-1">
                <Input
                  value={form.host}
                  onChange={(e) => setForm({ ...form, host: e.target.value })}
                  placeholder="db.provider.com"
                  spellCheck={false}
                  className="h-7 font-mono text-xs"
                />
              </Labeled>
              <Labeled label="Port">
                <Input
                  type="number"
                  value={form.port}
                  onChange={(e) => setForm({ ...form, port: e.target.value })}
                  placeholder="5432"
                  className="h-7 w-20 font-mono text-xs"
                />
              </Labeled>
              <Labeled label="Pool size">
                <Input
                  type="number"
                  value={form.poolSize}
                  onChange={(e) => setForm({ ...form, poolSize: e.target.value })}
                  placeholder="25"
                  title="Server connections per database and user"
                  className="h-7 w-20 font-mono text-xs"
                />
              </Labeled>
            </div>
          )}
          <div className="flex justify-end gap-2">
            <Button size="sm" variant="ghost" onClick={() => setForm(base)} disabled={!dirty || save.isPending}>
              Reset
            </Button>
            <SaveButton dirty={dirty} saving={save.isPending} onClick={() => save.mutate()} label="Save pooler" />
          </div>
        </div>
      )}

      <div className="flex items-center gap-3">
        <p className="flex-1 text-xs text-[var(--text-secondary)]">
          Rotated the password upstream? Re-mirror the credentials so new pods
          get them.
        </p>
        <Button variant="outline" size="sm" disabled={resync.isPending} onClick={() => resync.mutate()}>
          <RefreshCw className="h-3.5 w-3.5" />
          {resync.isPending ? "Resyncing…" : "Resync credentials"}
        </Button>
      </div>
    </section>
  );
}

// ResyncInstanceSection re-runs the provisioner for an addon whose
// database lives on an instance-shared postgres: recreates the per-project
// database/role if missing and rewrites the conn Secret. The password is
// kept; consuming envs restart only if the Secret content changed.
function ResyncInstanceSection({
  project,
  addon,
  instance,
}: {
  project: string;
  addon: string;
  instance: string;
}) {
  const qc = useQueryClient();
  const resync = useMutation({
    mutationFn: () => resyncInstanceAddon(project, addon),
    onSuccess: () => {
      toast.success("Database re-provisioned on the shared instance");
      qc.invalidateQueries({ queryKey: ["projects", project, "addons"] });
      qc.invalidateQueries({ queryKey: ["addons", project] });
    },
    onError: (e) => toastError(e, "Resync failed"),
  });
  return (
    <section className="rounded-md border border-[var(--border-subtle)] p-4">
      <h2 className="text-sm font-semibold">Shared instance</h2>
      <p className="mt-1 text-xs text-[var(--text-secondary)]">
        This addon&apos;s database lives on the instance-shared postgres{" "}
        <span className="font-mono">{instance}</span>. Resync re-creates the
        project&apos;s database and role there if they went missing and rewrites
        the connection secret. The password is kept; subscribed services restart
        only if the connection details changed.
      </p>
      <Button variant="outline" size="sm" className="mt-3" disabled={resync.isPending} onClick={() => resync.mutate()}>
        <RefreshCw className="h-3.5 w-3.5" />
        {resync.isPending ? "Resyncing…" : "Resync database"}
      </Button>
    </section>
  );
}

// PlacementSection edits spec.placement on a KusoAddon. Mirrors the
// shape of ServiceSettingsPanel's PlacementSection: a header strip
// with a hint badge, native selects driven by what the cluster
// actually carries, a pill-list of specific hostnames, and a live
// match preview. Server validates the selector matches ≥1 node at
// save time and 400s with "no cluster node matches placement" if not.
function PlacementSection({
  project,
  addon,
  cr,
}: {
  project: string;
  addon: string;
  cr?: import("@/types/projects").KusoAddon;
}) {
  const qc = useQueryClient();
  const initialLabels: Record<string, string> =
    (cr?.spec as { placement?: { labels?: Record<string, string> } })?.placement
      ?.labels ?? {};
  const initialNodes: string[] =
    (cr?.spec as { placement?: { nodes?: string[] } })?.placement?.nodes ?? [];

  const nodesQuery = useNodes();

  const [labels, setLabels] = useState<{ key: string; value: string }[]>(
    Object.entries(initialLabels).map(([k, v]) => ({ key: k, value: v })),
  );
  const [pickedNodes, setPickedNodes] = useState<string[]>(initialNodes);

  // Re-baseline when the CR changes (after a save lands).
  useEffect(() => {
    setLabels(Object.entries(initialLabels).map(([k, v]) => ({ key: k, value: v })));
    setPickedNodes(initialNodes);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [JSON.stringify(initialLabels), JSON.stringify(initialNodes)]);

  // Catalog of label keys + values that real cluster nodes carry, so
  // the rule editor offers them as native selects (no typo path).
  const allLabels = new Map<string, Set<string>>();
  for (const n of nodesQuery.data ?? []) {
    for (const [k, v] of Object.entries(n.kusoLabels ?? {})) {
      if (!allLabels.has(k)) allLabels.set(k, new Set());
      allLabels.get(k)!.add(v);
    }
  }
  const allHostnames = (nodesQuery.data ?? []).map((n) => n.name);

  // Live match preview — same logic as the service variant. Empty rules
  // schedule everywhere; a key with a blank value matches on presence.
  const matching = (nodesQuery.data ?? []).filter((n) => {
    if (!nodeMatchesLabels(n.kusoLabels ?? {}, labels)) return false;
    if (pickedNodes.length > 0 && !pickedNodes.includes(n.name)) return false;
    return true;
  });
  const totalNodes = (nodesQuery.data ?? []).length;
  const incompleteRules = labels.filter((r) => !r.key.trim()).length;
  const hasEffectiveRules = labels.some((r) => r.key.trim()) || pickedNodes.length > 0;

  const save = useMutation({
    mutationFn: () =>
      setAddonPlacement(project, addon, { labels: placementLabels(labels), nodes: pickedNodes }),
    onSuccess: () => {
      toast.success("Placement saved");
      qc.invalidateQueries({ queryKey: ["projects", project, "addons"] });
      // Connection details (DSN, TLS, pooler) render from this cache.
      qc.invalidateQueries({ queryKey: ["addons", project] });
    },
    onError: (e) => toastError(e, "Save failed"),
  });

  const dirty =
    JSON.stringify(placementLabels(labels)) !==
      JSON.stringify(
        placementLabels(Object.entries(initialLabels).map(([key, value]) => ({ key, value }))),
      ) ||
    JSON.stringify(pickedNodes) !== JSON.stringify(initialNodes);

  // Register with the overlay shell. Discard reverts to the
  // baseline; the SaveBar surfaces save errors inline.
  useAddonOverlayDirty("addon-placement", dirty, {
    onSave: () => save.mutateAsync(),
    onDiscard: () => {
      setLabels(Object.entries(initialLabels).map(([k, v]) => ({ key: k, value: v })));
      setPickedNodes(initialNodes);
    },
    saving: save.isPending,
    saveError: save.error instanceof Error ? save.error.message : undefined,
  });

  const addLabel = () => setLabels((cur) => [...cur, { key: "", value: "" }]);
  const updLabel = (i: number, patch: Partial<{ key: string; value: string }>) =>
    setLabels((cur) => cur.map((r, j) => (j === i ? { ...r, ...patch } : r)));
  const rmLabel = (i: number) => setLabels((cur) => cur.filter((_, j) => j !== i));
  const toggleNode = (name: string) =>
    setPickedNodes((cur) =>
      cur.includes(name) ? cur.filter((n) => n !== name) : [...cur, name],
    );

  return (
    <section className="overflow-hidden rounded-md border border-[var(--border-subtle)] bg-[var(--bg-secondary)]">
      <header className="flex items-center justify-between border-b border-[var(--border-subtle)] px-3 py-2">
        <div className="flex items-center gap-2">
          <MapPin className="h-3.5 w-3.5 text-[var(--text-tertiary)]" />
          <h2 className="text-sm font-semibold">Placement</h2>
        </div>
        <span className="font-mono text-xs text-[var(--text-tertiary)]">
          {!hasEffectiveRules
            ? "schedules anywhere"
            : incompleteRules > 0
              ? `${incompleteRules} incomplete`
              : `${matching.length}/${totalNodes} match`}
        </span>
      </header>
      <p className="border-b border-[var(--border-subtle)] px-3 py-2 text-xs text-[var(--text-secondary)]">
        Pin this addon to a subset of cluster nodes. Use{" "}
        <span className="font-mono text-[var(--text-tertiary)]">key=value</span> rules
        (e.g. <span className="font-mono">region=eu</span> or{" "}
        <span className="font-mono">tier=db</span>) to match nodes by label, or pick
        specific hostnames below. Empty rules schedule anywhere.
      </p>
      {labels.length === 0 ? (
        <p className="px-3 py-2.5 text-xs text-[var(--text-tertiary)]">
          No label rules.
        </p>
      ) : (
        labels.map((r, i) => {
          const valuesForKey = allLabels.get(r.key.trim());
          const haveAnyLabels = allLabels.size > 0;
          return (
            <div
              key={i}
              className="grid grid-cols-[140px_1fr_28px] items-center gap-1.5 border-b border-[var(--border-subtle)] px-3 py-1.5 last:border-b-0"
            >
              {haveAnyLabels ? (
                <Select
                  size="sm"
                  aria-label={`Rule ${i + 1} label key`}
                  value={r.key}
                  onChange={(e) => updLabel(i, { key: e.target.value, value: "" })}
                  className="font-mono"
                  wrapperClassName="w-auto"
                >
                  <option value="">pick label key</option>
                  {[...allLabels.keys()].sort().map((k) => (
                    <option key={k} value={k}>
                      {k}
                    </option>
                  ))}
                </Select>
              ) : (
                <Input
                  aria-label={`Rule ${i + 1} label key`}
                  value={r.key}
                  onChange={(e) => updLabel(i, { key: e.target.value })}
                  placeholder="region"
                  className="h-7 font-mono text-xs"
                />
              )}
              {valuesForKey && valuesForKey.size > 0 ? (
                <Select
                  size="sm"
                  aria-label={`Rule ${i + 1} label value`}
                  value={r.value}
                  onChange={(e) => updLabel(i, { value: e.target.value })}
                  className="font-mono"
                  wrapperClassName="w-auto"
                >
                  <option value="">any value</option>
                  {[...valuesForKey].sort().map((v) => (
                    <option key={v} value={v}>
                      {v}
                    </option>
                  ))}
                </Select>
              ) : (
                <Input
                  aria-label={`Rule ${i + 1} label value`}
                  value={r.value}
                  onChange={(e) => updLabel(i, { value: e.target.value })}
                  placeholder={r.key.trim() ? "value (blank = any)" : "eu"}
                  className="h-7 font-mono text-xs"
                  disabled={haveAnyLabels && !r.key.trim()}
                />
              )}
              <button
                type="button"
                onClick={() => rmLabel(i)}
                aria-label="Remove rule"
                className="inline-flex h-7 w-7 items-center justify-center rounded-md text-[var(--text-tertiary)] hover:bg-[var(--bg-tertiary)] hover:text-[var(--error)]"
              >
                <X className="h-3 w-3" />
              </button>
            </div>
          );
        })
      )}
      <button
        type="button"
        onClick={addLabel}
        className="flex w-full items-center gap-1.5 border-y border-[var(--border-subtle)] px-3 py-2 text-left text-xs text-[var(--accent)] hover:bg-[var(--bg-tertiary)]/40"
      >
        <Plus className="h-3 w-3" />
        add label rule
      </button>

      <div className="px-3 py-2">
        <div className="mb-1.5 flex items-center justify-between">
          <span className="text-xs text-[var(--text-secondary)]">
            specific nodes
          </span>
          <span className="font-mono text-xs text-[var(--text-tertiary)]">
            {pickedNodes.length === 0
              ? "any node matching the labels"
              : `${pickedNodes.length} pinned`}
          </span>
        </div>
        {!nodesQuery.canRead ? (
          <p className="text-xs text-[var(--text-tertiary)]">
            The node list needs instance admin.
          </p>
        ) : allHostnames.length === 0 ? (
          nodesQuery.isSuccess && (
            <p className="text-xs text-[var(--text-tertiary)]">
              No nodes visible yet.
            </p>
          )
        ) : (
          <div className="flex flex-wrap gap-1">
            {allHostnames.map((h) => {
              const picked = pickedNodes.includes(h);
              return (
                <button
                  key={h}
                  type="button"
                  onClick={() => toggleNode(h)}
                  className={cn(
                    "inline-flex h-6 items-center rounded-md border px-2 font-mono text-xs transition-colors",
                    picked
                      ? "border-[var(--accent)]/40 bg-[var(--accent-subtle)] text-[var(--text-primary)]"
                      : "border-[var(--border-subtle)] bg-[var(--bg-primary)] text-[var(--text-tertiary)] hover:text-[var(--text-primary)]",
                  )}
                >
                  {h}
                </button>
              );
            })}
          </div>
        )}
      </div>

      {hasEffectiveRules && nodesQuery.isSuccess && (
        <div className="border-t border-[var(--border-subtle)] px-3 py-2 text-xs text-[var(--text-tertiary)]">
          {incompleteRules > 0 ? (
            <span>
              fill in the {incompleteRules === 1 ? "empty rule" : "empty rules"} or
              remove {incompleteRules === 1 ? "it" : "them"} to see what matches
            </span>
          ) : (
            <span>
              {matching.length}/{totalNodes} cluster nodes match this placement
            </span>
          )}
        </div>
      )}

      <footer className="flex items-center justify-end gap-2 border-t border-[var(--border-subtle)] px-3 py-2">
        <Button
          size="sm"
          variant="ghost"
          disabled={!dirty || save.isPending}
          onClick={() => {
            setLabels(
              Object.entries(initialLabels).map(([k, v]) => ({ key: k, value: v })),
            );
            setPickedNodes(initialNodes);
          }}
        >
          Reset
        </Button>
        <SaveButton dirty={dirty} saving={save.isPending} onClick={() => save.mutate()} label="Save placement" />
      </footer>
    </section>
  );
}

// RepairPasswordSection re-syncs the running database's user password
// to the connection-secret value. Used when the StatefulSet was
// recreated empty (PVC deleted then re-rolled) and the bootstrap-time
// password is no longer what the users see in the conn secret.
//
// Today this is a postgres-only operation; the server returns
// ErrInvalid for other kinds. We hide the section entirely for those
// rather than show a button that always errors.
//
// We do NOT rotate the password here — same value flows out of the
// Secret, just re-applied via ALTER USER. A real rotate (mint a new
// random + restart consumers) is a future feature; this surface
// avoids over-promising. A clear warning calls out that any pod
// holding an open postgres connection will see auth errors until it
// reconnects.
function RepairPasswordSection({
  project,
  addon,
  cr,
}: {
  project: string;
  addon: string;
  cr?: import("@/types/projects").KusoAddon;
}) {
  const kind = (cr?.spec.kind ?? "").toLowerCase();
  const repair = useMutation({
    mutationFn: () =>
      api(
        `/api/projects/${encodeURIComponent(project)}/addons/${encodeURIComponent(addon)}/repair-password`,
        { method: "POST" }
      ),
    onSuccess: () => toast.success("Password resynced — open connections may need to reconnect"),
    onError: (e) =>
      toastError(e, "Failed to resync password"),
  });
  if (kind !== "postgres") return null;
  return (
    <section className="rounded-md border border-[var(--warning)]/30 bg-[var(--warning-subtle)] p-4">
      <h2 className="text-sm font-semibold">Resync password</h2>
      <p className="mt-1 text-xs text-[var(--text-secondary)]">
        Re-applies the connection-secret&apos;s password to the running database
        user (postgres only). Use after an empty re-bootstrap when the running
        DB drifted out of sync with what consumers think it is. Open connections
        will see auth errors until they reconnect — kuso services restart their
        pods within seconds.
      </p>
      <Button
        variant="outline"
        size="sm"
        className="mt-3"
        disabled={repair.isPending}
        onClick={() => repair.mutate()}
      >
        <RefreshCw className="h-3.5 w-3.5" />
        {repair.isPending ? "Resyncing…" : "Resync password"}
      </Button>
    </section>
  );
}

// PublicTCPSection toggles the opt-in public TCP endpoint on the
// addon. Admin-only: a public database is a real attack surface, and
// the server enforces settings:admin on the matching endpoint, so we
// hide the toggle entirely from non-admins (no dead control). The
// section reads spec.publicTCP from the CR and POSTs/DELETEs the
// /public-tcp endpoint; the server runs the allocator and stamps
// spec.publicTCP.port back onto the CR, which we observe by
// invalidating the addons query on mutation success.
function PublicTCPSection({
  project,
  addon,
  cr,
}: {
  project: string;
  addon: string;
  cr?: import("@/types/projects").KusoAddon;
}) {
  const qc = useQueryClient();
  const isAdmin = useCan(Perms.SettingsAdmin);

  const pt = cr?.spec.publicTCP;
  const enabled = !!pt?.enabled && (pt?.port ?? 0) > 0;
  const port = pt?.port ?? 0;

  // Cluster public host — best-effort derived from the browser's
  // current origin. The user opened kuso at this host, so DNS that
  // resolves it from their machine almost certainly resolves the
  // cluster's public IP too. Stripping the port leaves the bare
  // host (e.g. "kuso.sislelabs.com" → connect to host:30005).
  const host =
    typeof window !== "undefined" ? window.location.hostname : "<your-cluster-host>";

  const [confirming, setConfirming] = useState(false);
  const [confirmingEnable, setConfirmingEnable] = useState(false);

  const savedCidrs = (pt?.sourceRanges ?? []).join(", ");
  const [cidrs, setCidrs] = useState(savedCidrs);
  useEffect(() => setCidrs(savedCidrs), [savedCidrs]);
  const ranges = cidrs.split(/[\s,]+/).filter(Boolean);
  const cidrsDirty = ranges.join(",") !== (pt?.sourceRanges ?? []).join(",");

  const enableM = useMutation({
    mutationFn: () =>
      enableAddonPublicTCP(
        project,
        addon,
        ranges.length > 0 ? { sourceRanges: ranges } : undefined,
      ),
    onSuccess: (res) => {
      toast.success(`Public TCP port ${res.port} allocated`);
      qc.invalidateQueries({ queryKey: ["projects", project, "addons"] });
      // Connection details (DSN, TLS, pooler) render from this cache.
      qc.invalidateQueries({ queryKey: ["addons", project] });
      setConfirmingEnable(false);
    },
    onError: (e) =>
      toastError(e, "Failed to enable public TCP"),
  });

  const saveCidrsM = useMutation({
    mutationFn: () =>
      enableAddonPublicTCP(project, addon, { sourceRanges: ranges }),
    onSuccess: () => {
      toast.success(ranges.length > 0 ? "Allowed sources saved" : "Source allow-list removed");
      qc.invalidateQueries({ queryKey: ["projects", project, "addons"] });
    },
    onError: (e) => toastError(e, "Failed to save allowed sources"),
  });
  useAddonOverlayDirty("addon-public-tcp", enabled && cidrsDirty, {
    onSave: () => saveCidrsM.mutateAsync(),
    onDiscard: () => setCidrs(savedCidrs),
    saving: saveCidrsM.isPending,
    saveError: saveCidrsM.error instanceof Error ? saveCidrsM.error.message : undefined,
  });

  const disableM = useMutation({
    mutationFn: () => disableAddonPublicTCP(project, addon),
    onSuccess: () => {
      toast.success("Public TCP endpoint removed");
      qc.invalidateQueries({ queryKey: ["projects", project, "addons"] });
      // Connection details (DSN, TLS, pooler) render from this cache.
      qc.invalidateQueries({ queryKey: ["addons", project] });
      setConfirming(false);
    },
    onError: (e) =>
      toastError(e, "Failed to disable public TCP"),
  });

  // Hide entirely for non-admins. Showing a disabled toggle would
  // misleadingly suggest a viewer could enable it with a permission
  // bump — admin-only is the design. (Conditional return goes AFTER
  // all hooks per the rules-of-hooks contract.)
  if (!isAdmin) return null;

  return (
    <section className="overflow-hidden rounded-md border border-[var(--border-subtle)] bg-[var(--bg-secondary)]">
      <header className="flex items-center justify-between border-b border-[var(--border-subtle)] px-3 py-2">
        <div className="flex items-center gap-2">
          <Globe className="h-3.5 w-3.5 text-[var(--text-tertiary)]" />
          <h2 className="text-sm font-semibold">Public TCP endpoint</h2>
        </div>
        <span
          className={cn(
            "font-mono text-xs",
            enabled
              ? "text-[var(--warning)]"
              : "text-[var(--text-tertiary)]",
          )}
        >
          {enabled ? `live on :${port}` : "disabled"}
        </span>
      </header>
      <div className="space-y-3 p-3">
        <p className="text-xs text-[var(--text-secondary)]">
          Expose this addon on a raw TCP port reachable from the public
          internet. The addon&apos;s own protocol auth (Postgres SCRAM,
          Redis ACL, etc.) is the only access gate unless you list allowed
          sources below. Admin-only.
        </p>
        <div className="space-y-1">
          <label
            htmlFor="public-tcp-cidrs"
            className="text-xs font-medium text-[var(--text-tertiary)]"
          >
            Allowed sources (CIDRs)
          </label>
          <div className="flex items-center gap-2">
            <Input
              id="public-tcp-cidrs"
              value={cidrs}
              onChange={(e) => setCidrs(e.target.value)}
              placeholder="203.0.113.7/32, 198.51.100.0/24"
              spellCheck={false}
              className="h-7 font-mono text-xs"
            />
            {enabled && (
              <SaveButton
                dirty={cidrsDirty}
                saving={saveCidrsM.isPending}
                onClick={() => saveCidrsM.mutate()}
              />
            )}
          </div>
          <p className="text-hint">
            Empty accepts any source. Matched against the client address
            Traefik sees.
          </p>
        </div>
        {enabled ? (
          <div className="space-y-2">
            <div className="rounded-md border border-[var(--warning)]/30 bg-[var(--warning-subtle)] px-3 py-2">
              <div className="flex items-center gap-2">
                <AlertTriangle className="h-3.5 w-3.5 text-[var(--warning)]" />
                <span className="text-xs font-medium text-[var(--warning)]">
                  {(pt?.sourceRanges ?? []).length > 0
                    ? "Reachable from the allowed sources"
                    : "Reachable from the public internet"}
                </span>
              </div>
              <div className="mt-2 font-mono text-xs text-[var(--text-primary)]">
                {host}:{port}
              </div>
              <p className="mt-1 text-xs text-[var(--text-tertiary)]">
                Connect with the credentials from the Overview tab.
              </p>
            </div>
            {!confirming ? (
              <Button
                variant="outline"
                size="sm"
                onClick={() => setConfirming(true)}
                disabled={disableM.isPending}
              >
                <X className="h-3.5 w-3.5" />
                Disable public access
              </Button>
            ) : (
              <div className="flex items-center gap-2">
                <Button
                  variant="destructive"
                  size="sm"
                  onClick={() => disableM.mutate()}
                  disabled={disableM.isPending}
                >
                  {disableM.isPending ? "Removing…" : "Confirm disable"}
                </Button>
                <Button
                  variant="ghost"
                  size="sm"
                  onClick={() => setConfirming(false)}
                  disabled={disableM.isPending}
                >
                  Cancel
                </Button>
              </div>
            )}
          </div>
        ) : (
          <Button
            size="sm"
            onClick={() => setConfirmingEnable(true)}
            disabled={enableM.isPending}
          >
            <Globe className="h-3.5 w-3.5" />
            {enableM.isPending ? "Allocating…" : "Enable public TCP endpoint"}
          </Button>
        )}
      </div>
      {/* Enabling exposes the datastore to the public internet — gate it
          behind a typed-name confirm (the disable path was already
          confirmed; enable was a silent one-click that contradicted the
          asymmetry). */}
      <ConfirmDialog
        open={confirmingEnable}
        title="Expose this addon to the public internet?"
        destructive
        confirmLabel="Expose publicly"
        typeToConfirm={addon}
        body={
          <span>
            This allocates a raw TCP port on{" "}
            <span className="font-mono">{host}</span>{" "}
            {ranges.length > 0 ? (
              <>reachable only from {ranges.join(", ")}.</>
            ) : (
              <>
                reachable from anywhere. kuso adds <strong>no</strong> network
                gate — the addon&apos;s own protocol auth is the only thing
                standing between the internet and your data.
              </>
            )}{" "}
            Type <span className="font-mono">{addon}</span> to confirm.
          </span>
        }
        pending={enableM.isPending}
        onConfirm={() => enableM.mutate()}
        onCancel={() => setConfirmingEnable(false)}
      />
    </section>
  );
}

// Marks a field that can only be set when the addon is created.
function FixedTag() {
  return (
    <span className="inline-flex items-center gap-1 text-xs font-normal text-[var(--text-tertiary)]" title="Set when the addon was created; can't be changed here">
      <Lock aria-hidden className="size-3" />
      Fixed
    </span>
  );
}
