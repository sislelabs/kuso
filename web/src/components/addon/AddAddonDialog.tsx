"use client";

import { Select } from "@/components/ui/select";
import { useEffect, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  connectionURLKey,
  createAddon,
  createdAddonKeys,
  noBackupNote,
  partialBackupNote,
  POSTGRES_VERSIONS,
  takeovers,
  useSubscribedAddonsForServices,
  type CreateAddonBody,
  type Takeover,
} from "@/features/addons";
import { connectServices } from "@/features/addons/connectServices";
import { api } from "@/lib/api-client";
import { AddonIcon, addonLabel } from "@/components/addon/AddonIcon";
import { RetainedAddons } from "@/components/addon/RetainedAddons";
import { ProductionGateNote } from "@/components/shared/ProductionGateNote";
import { TakeoverNote } from "@/components/addon/TakeoverNote";
import { Input } from "@/components/ui/input";
import { Button } from "@/components/ui/button";
import { Callout } from "@/components/ui/callout";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { Plus } from "lucide-react";
import { toast } from "sonner";
import { useAddons, useEnvGroups, useServices } from "@/features/projects";
import { useServiceVarSources } from "@/features/services";
import { useProductionGate, useRequestsChange } from "@/features/auth";
import { toastError } from "@/lib/errors";
import { ChangeRequested } from "@/lib/requestMode";
import { isProductionResource } from "@/lib/env-group";
import { cn, serviceShortName } from "@/lib/utils";

interface Props {
  project: string;
  open: boolean;
  onClose: () => void;
}

// Kinds the operator's helm chart actually knows how to render. The
// "unsupported" template emits a no-op for anything else, so the user
// would get a CR but no actual workload — better to gate the picker.
// Order = grid order; put implemented kinds first, reserved-only ones
// last so the picker leads with what works.
const KINDS = [
  // Implemented (real chart, real workload).
  "postgres",
  "mysql",
  "mongodb",
  "redis",
  "valkey",
  "rabbitmq",
  "s3",
  "mailpit",
  "nats",
  "meilisearch",
  "clickhouse",
  "redpanda",
  // Reserved — chart renders the unsupported marker. Hidden behind a
  // flag once we have a Coming-Soon affordance; for now they're kept
  // out of the picker entirely so users can't add them by accident.
] as const;

// AddAddonDialog opens from the canvas right-click menu and lets the
// operator drop a new addon (postgres / redis / etc) into the
// project. Two-step: pick a kind from the grid, then name it. The
// name auto-fills with the kind so single-of-each-type stays one
// click. We don't surface size / version / HA toggles yet — the server's
// defaults cover ~all indie use cases; advanced lives in
// kuso.yml.
type Mode = "managed" | "external" | "instance";

interface FieldErrors {
  kind?: string;
  name?: string;
  extURL?: string;
  instName?: string;
  submit?: string;
}

function FieldError({ msg }: { msg?: string }) {
  if (!msg) return null;
  return (
    <p role="alert" className="text-xs text-[var(--error)]">
      {msg}
    </p>
  );
}

export function AddAddonDialog({ project, open, onClose }: Props) {
  const [kind, setKind] = useState<string>("");
  const [name, setName] = useState<string>("");
  const [mode, setMode] = useState<Mode>("managed");
  const gated = useProductionGate(project) !== undefined;
  const requests = useRequestsChange(project);
  const envGroups = useEnvGroups(open ? project : "");
  // Each named environment gets its own copy of a new managed addon.
  const copyGroups = (envGroups.data ?? []).filter((g) => g.kind === "custom").map((g) => g.name);
  const [extURL, setExtURL] = useState<string>("");
  const [fieldErrors, setFieldErrors] = useState<FieldErrors>({});
  const clearError = (k: keyof FieldErrors) =>
    setFieldErrors((prev) => (prev[k] ? { ...prev, [k]: undefined } : prev));
  const [instName, setInstName] = useState<string>("");
  const [showAdvanced, setShowAdvanced] = useState(false);
  const [version, setVersion] = useState<string>("");
  const [ha, setHA] = useState(false);
  const [storageSize, setStorageSize] = useState<string>("");
  const [variant, setVariant] = useState<"" | "pgvector" | "postgis">("");
  // requireTLS opts a managed postgres addon into in-cluster wire TLS
  // (spec.tls=require) so its conn string advertises sslmode=require —
  // for apps that mandate encrypted DB connections in production.
  const [requireTLS, setRequireTLS] = useState(false);
  const qc = useQueryClient();

  // Pull the list of admin-registered instance addons so the picker
  // can show a dropdown instead of a free-text input. Hits the
  // /names variant (gated by addons:write rather than settings:admin)
  // so non-admins can still see what's available. Empty list when no
  // shared servers are registered — UI falls back to the legacy
  // free-text input then.
  const instAddons = useQuery({
    queryKey: ["instance-addons", "names"],
    queryFn: () =>
      api<{ addons: { name: string; kind: string }[] }>("/api/instance-addons/names"),
    enabled: open,
    staleTime: 30_000,
  });
  const availableInstanceNames = (instAddons.data?.addons ?? [])
    .filter((a) => a.kind === kind)
    .map((a) => a.name);

  useEffect(() => {
    if (open) {
      setKind("");
      setName("");
      setMode("managed");
      setExtURL("");
      setFieldErrors({});
      setInstName("");
      setShowAdvanced(false);
      setVersion("");
      setHA(false);
      setStorageSize("");
      setVariant("");
      setRequireTLS(false);
      setConnectTo(null);
    }
  }, [open]);

  // When the user picks postgres AND there's a cluster-shared PG
  // registered, default to "instance" mode with the addon pre-selected.
  // That's the one-click path: pick "postgres" → see the form already
  // pointed at the cluster PG, just click Create. The user can still
  // flip back to managed (own StatefulSet) if they want isolation.
  //
  // Skipped for non-postgres kinds since instance mode is pg-only.
  useEffect(() => {
    if (!open) return;
    if (kind !== "postgres") return;
    if (availableInstanceNames.length === 0) return;
    // Only auto-flip on initial kind-pick. If the user already moved
    // off "managed" we respect that choice — don't ping-pong their
    // mode on every re-render.
    if (mode !== "managed") return;
    setMode("instance");
    // Prefer "pg" if registered; else use whatever's first.
    const preferred = availableInstanceNames.includes("pg") ? "pg" : availableInstanceNames[0];
    setInstName(preferred);
    // We intentionally exclude `mode` from deps: re-running the effect
    // every time the user toggles mode would lock them back into
    // "instance" the moment they tried to pick another mode. The
    // length-only dep on availableInstanceNames is enough — by the
    // time names change, we want to re-evaluate.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [kind, open, availableInstanceNames.length]);

  const newBody = (): CreateAddonBody => {
    const body: CreateAddonBody = { name, kind };
    if (mode === "external") {
      body.externalCredentials = { [connectionURLKey(kind)]: extURL.trim() };
    } else if (mode === "instance") {
      body.useInstanceAddon = instName.trim();
    } else {
      if (version.trim()) body.version = version.trim();
      if (ha) body.ha = true;
      if (storageSize.trim()) body.storageSize = storageSize.trim();
      if (kind === "postgres" && requireTLS) body.tls = "require";
      if (kind === "postgres" && variant) body.variant = variant;
    }
    return body;
  };

  const serviceList = useServices(project);
  const services = (serviceList.data ?? [])
    .filter((s) => isProductionResource(s.metadata.labels))
    .map((s) => serviceShortName(project, s.metadata.name))
    .sort();
  // What connecting would take away from the databases each service uses now;
  // undefined while that isn't known.
  const addonList = useAddons(open ? project : "");
  const wanted = open && !!kind ? services : [];
  const varSources = useServiceVarSources(project, wanted, "production", open);
  const subscriptions = useSubscribedAddonsForServices(project, wanted);
  const takes = new Map<string, Takeover[] | undefined>(
    wanted.map((svc, i) => {
      const vars = varSources[i]?.data?.envVars;
      const subscribed = subscriptions[i]?.data?.subscribed;
      if (!vars || !subscribed || !addonList.data) return [svc, undefined];
      const connected = addonList.data
        .map((a) => ({ name: serviceShortName(project, a.metadata.name), kind: a.spec.kind ?? "" }))
        .filter((a) => subscribed.includes(a.name));
      return [svc, takeovers(name.trim(), createdAddonKeys(newBody()), vars, connected)];
    }),
  );
  const unchecked = wanted.filter((_, i) => varSources[i]?.isError || subscriptions[i]?.isError || addonList.isError);
  // A lone service most likely wants it, unless that would move it off a
  // database it already uses; with several, the user picks.
  const [connectTo, setConnectTo] = useState<ReadonlySet<string> | null>(null);
  const connect = connectTo ?? new Set(services.length === 1 && takes.get(services[0])?.length === 0 ? services : []);

  const create = useMutation({
    mutationFn: () => createAddon(project, newBody()),
    onSuccess: async () => {
      const verb = mode === "external" ? "added" : mode === "instance" ? "provisioned" : "created";
      const failed = await connectServices(project, name, services, connect);
      const on = services.filter((s) => connect.has(s) && !failed.includes(s));
      toast.success(`${addonLabel(kind)} "${name}" ${verb}`, {
        description:
          on.length > 0 ? `Connected to ${on.join(", ")}.` : "No service uses it yet. Connect one from its Overview.",
      });
      if (failed.length > 0) {
        toast.error(`Couldn't connect ${failed.join(", ")}`, { description: `Connect it from ${name}'s Overview.` });
      }
      qc.invalidateQueries({ queryKey: ["projects", project] });
      qc.invalidateQueries({ queryKey: ["projects", project, "addons"] });
      onClose();
    },
    onError: (e) => {
      if (e instanceof ChangeRequested) {
        toastError(e, "Failed to add it");
        onClose();
        return;
      }
      setFieldErrors((prev) => ({
        ...prev,
        submit: e instanceof Error ? e.message : "Failed to add it",
      }));
    },
  });

  const onSubmit = () => {
    const errs: FieldErrors = {};
    if (!kind) errs.kind = "Pick a type.";
    if (!name.trim()) errs.name = "Name is required.";
    else if (!/^[a-z0-9](?:[a-z0-9-]{0,30}[a-z0-9])?$/.test(name.trim()))
      errs.name = "Lowercase letters, digits and dashes, up to 32 characters.";
    if (mode === "external") {
      const u = extURL.trim();
      if (!u) errs.extURL = "Connection URL is required.";
      else if (kind !== "redpanda" && !/^[a-z][a-z0-9+.-]*:\/\//i.test(u))
        errs.extURL = "Must be a URL, e.g. postgres://user:pass@host:5432/db";
    }
    if (mode === "instance" && !instName.trim()) errs.instName = "Pick a shared server.";
    if (mode === "instance" && kind !== "postgres") errs.instName = "Shared servers support Postgres only.";
    setFieldErrors(errs);
    if (Object.values(errs).some(Boolean)) return;
    create.mutate();
  };

  return (
    <Dialog
      open={open}
      onOpenChange={(next) => {
        // Closing mid-create would hide the result of a request that is
        // still running, so Escape and backdrop clicks wait for it.
        if (!next && !create.isPending) onClose();
      }}
      disablePointerDismissal={create.isPending}
    >
      <DialogContent className="max-h-[90vh] gap-0 overflow-y-auto p-0 sm:max-w-lg" showCloseButton={!create.isPending}>
            <DialogHeader className="gap-0.5 border-b border-[var(--border-subtle)] px-4 py-3 pr-10">
              <DialogTitle className="font-heading">Add a database</DialogTitle>
              <DialogDescription className="text-xs text-[var(--text-tertiary)]">
                Add a database or service to{" "}
                <span className="font-mono text-[var(--text-secondary)]">{project}</span>.
              </DialogDescription>
            </DialogHeader>

            <ProductionGateNote project={project} className="px-4 pt-3" />
            <RetainedAddons project={project} open={open} onDone={onClose} />

            {/* Kind picker grid */}
            <div className="grid grid-cols-3 gap-2 border-b border-[var(--border-subtle)] p-3">
              {KINDS.map((k) => {
                const active = kind === k;
                return (
                  <button
                    key={k}
                    type="button"
                    aria-pressed={active}
                    onClick={() => {
                      if (k !== kind) {
                        // These were picked for the other kind.
                        setVersion("");
                        setVariant("");
                        setHA(false);
                        setConnectTo(null);
                        if (mode === "instance" && k !== "postgres") {
                          setMode("managed");
                          setInstName("");
                        }
                      }
                      setKind(k);
                      clearError("kind");
                      clearError("name");
                      // Auto-fill the name with the kind for the
                      // common one-of-each case. Don't overwrite if
                      // the user already typed something.
                      if (!name.trim()) setName(k);
                    }}
                    className={cn(
                      "flex h-16 flex-col items-start gap-1 rounded-md border px-3 py-2 text-left transition-colors",
                      active
                        ? "border-[var(--accent)]/40 bg-[var(--accent-subtle)]"
                        : "border-[var(--border-subtle)] bg-[var(--bg-secondary)] hover:bg-[var(--bg-tertiary)]/50"
                    )}
                  >
                    <AddonIcon kind={k} decorative />
                    <span className="text-xs font-medium">{addonLabel(k)}</span>
                  </button>
                );
              })}
              {mode === "managed" && noBackupNote(kind) && (
                <div className="col-span-3">
                  <Callout tone="warning" title="No backups">
                    {noBackupNote(kind)}
                  </Callout>
                </div>
              )}
              {mode === "managed" && partialBackupNote(kind) && (
                <p className="col-span-3 text-xs text-[var(--text-tertiary)]">{partialBackupNote(kind)}</p>
              )}
              {fieldErrors.kind && (
                <div className="col-span-3">
                  <FieldError msg={fieldErrors.kind} />
                </div>
              )}
            </div>

            {/* Name field */}
            <div className="space-y-2 border-b border-[var(--border-subtle)] p-3">
              <label
                htmlFor="addon-name"
                className="text-xs font-medium text-[var(--text-tertiary)]"
              >
                name
              </label>
              <Input
                id="addon-name"
                value={name}
                onChange={(e) => {
                  setName(e.target.value);
                  clearError("name");
                }}
                placeholder={kind || "filled in when you pick a type"}
                onKeyDown={(e) => {
                  if (e.key === "Enter") onSubmit();
                }}
                aria-invalid={fieldErrors.name ? true : undefined}
                className="h-8 font-mono text-xs"
                spellCheck={false}
                autoFocus={!!kind}
              />
              {fieldErrors.name ? (
                <FieldError msg={fieldErrors.name} />
              ) : (
                <p className="font-mono text-xs text-[var(--text-tertiary)]">
                  Lowercase letters, digits and dashes, up to 32 characters.
                </p>
              )}
              {mode === "managed" && copyGroups.length > 0 && (
                <p className="text-xs text-[var(--text-secondary)]">
                  {copyGroups.join(", ")} {copyGroups.length === 1 ? "gets its" : "each get their"} own copy (
                  <span className="font-mono">{`${name.trim() || kind || "db"}-${copyGroups[0]}`}</span>
                  {copyGroups.length > 1 ? ", …" : ""}), with separate data.
                </p>
              )}
            </div>

            {/* Mode picker: kuso-managed / external / instance-shared.
                Three approaches to where the actual datastore lives.
                Managed = a fresh per-addon StatefulSet; External =
                connect to a managed cloud DB by its connection URL;
                Instance = provision a database on an admin-registered
                shared server (Model 2). */}
            <div className="space-y-3 border-b border-[var(--border-subtle)] p-3">
              <div className="grid grid-cols-3 gap-1 rounded-md bg-[var(--bg-secondary)] p-0.5">
                {(["managed", "external", "instance"] as Mode[]).map((m) => {
                  const active = mode === m;
                  const labelMap: Record<Mode, string> = {
                    managed: "Managed",
                    external: "External",
                    instance: "Instance",
                  };
                  const subMap: Record<Mode, string> = {
                    managed: "kuso provisions",
                    external: "connection URL",
                    instance: "shared server",
                  };
                  // Instance-shared mode is postgres-only today (chart
                  // emits the conn-secret bridge only for that kind).
                  // Disable the chip rather than waiting for a submit-
                  // time toast.
                  const disabled = m === "instance" && kind !== "" && kind !== "postgres";
                  return (
                    <button
                      key={m}
                      type="button"
                      onClick={() => {
                        if (disabled) return;
                        setMode(m);
                        setFieldErrors((prev) => ({ kind: prev.kind, name: prev.name }));
                      }}
                      disabled={disabled}
                      title={disabled ? "Instance-shared mode is postgres-only" : undefined}
                      className={cn(
                        "flex flex-col items-start rounded-sm px-2 py-1.5 text-left transition-colors",
                        active
                          ? "bg-[var(--bg-elevated)] shadow-[var(--shadow-sm)]"
                          : "hover:bg-[var(--bg-tertiary)]/50",
                        disabled && "cursor-not-allowed opacity-40 hover:bg-transparent"
                      )}
                    >
                      <span className="text-xs font-medium">{labelMap[m]}</span>
                      <span className="font-mono text-xs text-[var(--text-tertiary)]">{subMap[m]}</span>
                    </button>
                  );
                })}
              </div>

              {mode === "external" && (
                <div className="space-y-1">
                  <label
                    htmlFor="addon-ext-url"
                    className="text-xs font-medium text-[var(--text-tertiary)]"
                  >
                    connection URL
                  </label>
                  <Input
                    id="addon-ext-url"
                    type="password"
                    autoComplete="off"
                    value={extURL}
                    onChange={(e) => {
                      setExtURL(e.target.value);
                      clearError("extURL");
                    }}
                    placeholder={kind === "redpanda" ? "broker-1:9092" : "postgres://user:pass@host:5432/db"}
                    aria-invalid={fieldErrors.extURL ? true : undefined}
                    className="h-7 font-mono text-xs"
                    spellCheck={false}
                  />
                  {fieldErrors.extURL ? (
                    <FieldError msg={fieldErrors.extURL} />
                  ) : (
                    <p className="text-xs text-[var(--text-tertiary)]">
                      Services get it as{" "}
                      <span className="text-[var(--text-secondary)]">{connectionURLKey(kind)}</span>.
                    </p>
                  )}
                </div>
              )}

              {mode === "managed" && kind && (
                <div className="space-y-2 border-t border-[var(--border-subtle)] pt-3">
                  <button
                    type="button"
                    onClick={() => setShowAdvanced((v) => !v)}
                    className="text-xs font-medium text-[var(--text-tertiary)] hover:text-[var(--text-primary)]"
                  >
                    {showAdvanced ? "▾" : "▸"} advanced
                  </button>
                  {showAdvanced && (
                    <div className="space-y-2">
                      <p className="text-xs text-[var(--text-tertiary)]">
                        These default to the chart's recommended values.
                        <span className="text-[var(--warning)]"> Storage size cannot be reduced after create.</span>
                      </p>
                      <div className="grid grid-cols-2 gap-2">
                        <div>
                          <label
                            htmlFor="addon-version"
                            className="text-xs font-medium text-[var(--text-tertiary)]"
                          >
                            version
                          </label>
                          {kind === "postgres" ? (
                            <Select
                              id="addon-version"
                              size="sm"
                              value={version}
                              onChange={(e) => setVersion(e.target.value)}
                              wrapperClassName="mt-1"
                            >
                              <option value="">Default</option>
                              {POSTGRES_VERSIONS.map((v) => (
                                <option key={v} value={v}>
                                  {v}
                                </option>
                              ))}
                            </Select>
                          ) : (
                            <Input
                              id="addon-version"
                              value={version}
                              onChange={(e) => setVersion(e.target.value)}
                              placeholder="(newest supported)"
                              className="mt-1 h-7 font-mono text-xs"
                              spellCheck={false}
                            />
                          )}
                        </div>
                        <div>
                          <label
                            htmlFor="addon-storage"
                            className="text-xs font-medium text-[var(--text-tertiary)]"
                          >
                            storage size
                          </label>
                          <Input
                            id="addon-storage"
                            value={storageSize}
                            onChange={(e) => setStorageSize(e.target.value)}
                            placeholder="10Gi"
                            className="mt-1 h-7 font-mono text-xs"
                            spellCheck={false}
                          />
                        </div>
                      </div>
                      {kind === "postgres" && (
                        <div>
                          <label htmlFor="addon-variant" className="text-xs font-medium text-[var(--text-tertiary)]">
                            variant
                          </label>
                          <Select
                            id="addon-variant"
                            size="sm"
                            value={variant}
                            onChange={(e) => {
                              const v = e.target.value;
                              if (v === "" || v === "pgvector" || v === "postgis") setVariant(v);
                            }}
                          >
                            <option value="">Standard</option>
                            <option value="pgvector">pgvector</option>
                            <option value="postgis">PostGIS (amd64 nodes)</option>
                          </Select>
                          <p className="mt-1 text-xs text-[var(--text-tertiary)]">
                            The extension is created for you. Versions 16 to 18, not with high availability.
                          </p>
                        </div>
                      )}
                      <label className="flex items-center gap-2 font-mono text-xs text-[var(--text-secondary)]">
                        <input
                          type="checkbox"
                          checked={ha}
                          onChange={(e) => setHA(e.target.checked)}
                          className="h-3.5 w-3.5"
                        />
                        High availability (multi-replica + anti-affinity)
                      </label>
                      {kind === "postgres" && (
                        <div>
                          <label className="flex items-center gap-2 font-mono text-xs text-[var(--text-secondary)]">
                            <input
                              type="checkbox"
                              checked={requireTLS}
                              onChange={(e) => setRequireTLS(e.target.checked)}
                              className="h-3.5 w-3.5"
                            />
                            Require TLS on the wire (sslmode=require)
                          </label>
                          <p className="mt-1 pl-5 text-xs leading-relaxed text-[var(--text-tertiary)]">
                            Default is plaintext in-cluster (sslmode=disable) — works with every
                            driver. Enable only if your app mandates encrypted DB connections
                            (Go/pgx, Rails); note default node-postgres rejects the self-signed
                            cert under require.
                          </p>
                        </div>
                      )}
                    </div>
                  )}
                </div>
              )}

              {mode === "instance" && (
                <div className="space-y-2">
                  <p className="text-xs leading-snug text-[var(--text-tertiary)]">
                    Creates a separate database for this project on a
                    Postgres server an admin registered in Settings →
                    Cluster database. Postgres only.
                  </p>
                  <div>
                    <label
                      htmlFor="addon-inst-name"
                      className="text-xs font-medium text-[var(--text-tertiary)]"
                    >
                      shared server
                    </label>
                    {availableInstanceNames.length > 0 ? (
                      <Select
                        size="sm"
                        id="addon-inst-name"
                        value={instName}
                        onChange={(e) => setInstName(e.target.value)}
                        className="font-mono"
                        wrapperClassName="mt-1"
                      >
                        <option value="">(pick one)</option>
                        {availableInstanceNames.map((n) => (
                          <option key={n} value={n}>
                            {n}
                          </option>
                        ))}
                      </Select>
                    ) : (
                      <Input
                        id="addon-inst-name"
                        value={instName}
                        onChange={(e) => setInstName(e.target.value)}
                        placeholder="pg"
                        className="mt-1 h-7 font-mono text-xs"
                        spellCheck={false}
                      />
                    )}
                    <FieldError msg={fieldErrors.instName} />
                    <p className="mt-1 font-mono text-xs text-[var(--text-tertiary)]">
                      {availableInstanceNames.length > 0
                        ? `${availableInstanceNames.length} ${kind} server${availableInstanceNames.length === 1 ? "" : "s"} registered for this instance.`
                        : `No ${kind} shared servers registered. Ask an admin or type the name manually.`}
                    </p>
                  </div>
                </div>
              )}
            </div>

            {requests ? (
              <p className="px-4 pt-3 text-xs text-[var(--text-secondary)]">
                Once an admin has approved it, connect services from the database&apos;s Overview.
              </p>
            ) : (
              <ConnectServices
                services={services}
                connect={connect}
                addon={name.trim() || kind || "the new database"}
                takes={takes}
                unchecked={unchecked}
                onToggle={(svc, on) =>
                  setConnectTo((prev) => {
                    const next = new Set(prev ?? connect);
                    if (on) next.add(svc);
                    else next.delete(svc);
                    return next;
                  })
                }
              />
            )}
            {fieldErrors.submit && (
              <div className="px-4 pt-3">
                <FieldError msg={fieldErrors.submit} />
              </div>
            )}
            <DialogFooter className="m-0 rounded-b-2xl px-4 py-3">
              <Button variant="ghost" size="sm" onClick={onClose} disabled={create.isPending}>
                Cancel
              </Button>
              <Button
                size="sm"
                onClick={onSubmit}
                disabled={create.isPending || gated}
              >
                <Plus className="h-3 w-3" />
                {create.isPending
                  ? mode === "external"
                    ? "Connecting…"
                    : mode === "instance"
                      ? "Provisioning…"
                      : "Creating…"
                  : mode === "external"
                    ? "Connect database"
                    : mode === "instance"
                      ? "Provision DB"
                      : "Add database"}
              </Button>
            </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

// ConnectServices: which services get the new addon's connection variables.
function ConnectServices({
  services,
  connect,
  addon,
  takes,
  unchecked,
  onToggle,
}: {
  services: readonly string[];
  connect: ReadonlySet<string>;
  addon: string;
  // Per service, the variables connecting it moves off another database.
  takes: ReadonlyMap<string, Takeover[] | undefined>;
  // Services whose current variables couldn't be read.
  unchecked: readonly string[];
  onToggle: (service: string, on: boolean) => void;
}) {
  if (services.length === 0) return null;
  const n = services.filter((s) => connect.has(s)).length;
  const moving = services.filter((s) => connect.has(s) && takes.get(s)?.length);
  const unknown = services.filter((s) => connect.has(s) && unchecked.includes(s));
  // Why the only service isn't ticked.
  const kept = services.length === 1 && n === 0 ? takes.get(services[0]) : undefined;
  return (
    <fieldset className="space-y-1.5 px-4 pt-3">
      <legend className="text-xs font-medium text-[var(--text-primary)]">Connect to</legend>
      <div className="flex flex-wrap gap-x-4 gap-y-1">
        {services.map((s) => (
          <label key={s} className="flex items-center gap-1.5 font-mono text-xs text-[var(--text-primary)]">
            <input
              type="checkbox"
              checked={connect.has(s)}
              onChange={(e) => onToggle(s, e.target.checked)}
              className="h-3.5 w-3.5 accent-[var(--accent)]"
            />
            {s}
          </label>
        ))}
      </div>
      <p className="text-xs text-[var(--text-secondary)]">
        {n === 0
          ? kept?.length
            ? `Off because ${services[0]} already uses ${kept.map((t) => t.from).join(" and ")} for the same variables.`
            : "No service gets its connection variables. Connect one later from the database's Overview."
          : `${n === 1 ? "It restarts" : `These ${n} restart`} once to get the connection variables. The running version serves until the new one is ready.`}
      </p>
      {moving.length > 0 && (
        <Callout tone="warning" role="status" title={`${moving.join(", ")} ${moving.length === 1 ? "switches" : "switch"} database`}>
          <div className="space-y-3">
            {moving.map((s) => (
              <TakeoverNote key={s} service={s} addon={addon} items={takes.get(s) ?? []} />
            ))}
          </div>
        </Callout>
      )}
      {unknown.length > 0 && (
        <Callout tone="warning" role="status">
          Couldn&apos;t check which variables {unknown.join(", ")} {unknown.length === 1 ? "has" : "have"} now. If another
          database sets the same ones, connecting replaces them.
        </Callout>
      )}
    </fieldset>
  );
}
