"use client";

import { useEffect, useState, type ReactNode } from "react";
import { useQuery, useMutation, useQueryClient } from "@tanstack/react-query";
import { api } from "@/lib/api-client";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { QueryErrorState } from "@/components/shared/QueryErrorState";
import { toast } from "sonner";
import { useUnsavedGuard } from "@/lib/unsaved-guard";
import { toastError } from "@/lib/errors";
import { plural, relativeTime } from "@/lib/format";
import { AlertTriangle, Check, OctagonAlert, Save, ShieldAlert, ShieldCheck } from "lucide-react";
import { SettingsPage } from "@/components/settings/SettingsPage";
import { StatusPill } from "@/components/ui/status-pill";
import { RUN_STATUS, type StatusMeta } from "@/lib/status";
import { SettingsField, SettingsNotice, SettingsSection } from "@/components/settings/SettingsSection";
import { cn } from "@/lib/utils";
import { useCan, Perms } from "@/features/auth";
import { ControlPlaneBackupSection } from "@/components/settings/ControlPlaneBackupSection";
import { addonBackupCoverageText, summarizeAddonBackups } from "@/components/health/backupCoverage";
import { useFieldErrors } from "@/lib/use-field-errors";
import { addonBadge, coverageDetail, volumeBadge, type CoverageBadge } from "@/components/settings/backupBadges";
import { FieldError } from "@/components/ui/field-error";

interface HealthEntry {
  healthy: boolean;
  schedule?: string;
  lastSuccessAt?: string;
  detail: string;
}
interface AddonBackupRow {
  addon: string;
  schedule?: string;
  cronJobPresent?: boolean;
  secretPresent?: boolean;
  project?: string;
  namespace: string;
  kind?: string;
  instanceShared?: boolean;
  covered: boolean;
  healthy: boolean;
  unprotected?: boolean;
  unsupported?: boolean;
  exempt?: boolean;
  lastSuccessAt?: string;
  lastScheduleAt?: string;
  detail?: string;
}
interface ServiceVolumeRow {
  service: string;
  project?: string;
  volumes: string[];
  // An environment clone: its volumes are copies and never scheduled.
  exempt?: boolean;
  detail?: string;
  // Absent on servers that can't back volumes up.
  items?: VolumeItem[];
}
interface VolumeItem {
  volume: string;
  scheduled: boolean;
  healthy: boolean;
  unprotected: boolean;
  lastSuccessAt?: string;
  detail?: string;
}
interface BackupHealthResp {
  backup: HealthEntry;
  registryGC: HealthEntry;
  addonBackups?: AddonBackupRow[];
  addonBackupsComplete?: boolean;
  serviceVolumes?: ServiceVolumeRow[];
  serviceVolumesComplete?: boolean;
  backupKeysUnexported?: string[];
  backupKeys?: { healthy: boolean; overdue: string[]; controlPlaneOverdue?: boolean; detail: string };
  bucket?: BucketSafety | null;
}
interface BucketSafety {
  bucket: string;
  insecureEndpoint: boolean;
  versioning: string;
  objectLock: string;
  scopedProjects: string[];
  warnings?: string[];
}

function volumeRows(v: ServiceVolumeRow): { key: string; name: string; badge: CoverageBadge; age?: string; detail?: string }[] {
  const id = `${v.project ?? ""}/${v.service}`;
  if (!v.items?.length) {
    return [{ key: id, name: `${v.service} · ${v.volumes.join(", ")}`, badge: v.exempt ? "not-covered" : "unprotected", detail: coverageDetail(v.detail) }];
  }
  return v.items.map((i) => ({
    key: `${id}/${i.volume}`,
    name: `${v.service} · ${i.volume}`,
    badge: volumeBadge(i),
    age: i.lastSuccessAt ? relativeTime(i.lastSuccessAt) : undefined,
    detail: coverageDetail(i.detail),
  }));
}

// Green means the last scheduled run landed; overdue means a scheduled
// run hasn't succeeded since (failed, or the job can't run). The two
// coverage states are facts about the setup, so they stay neutral, except
// a database with no dump yet, which is a data risk.
const BADGE: Record<CoverageBadge, StatusMeta> = {
  "on-schedule": { ...RUN_STATUS.succeeded, label: "On schedule" },
  overdue: { ...RUN_STATUS.failed, label: "Overdue" },
  "first-pending": { label: "First backup pending", tone: "neutral" },
  unprotected: { label: "Unprotected", tone: "warning" },
  unsupported: { label: "No backup support", tone: "warning" },
  "via-instance": { label: "Via instance", tone: "neutral" },
  "not-covered": { label: "Not backed up", tone: "neutral" },
};

function CoverageRow({
  name,
  badge,
  age,
  detail,
}: {
  name: string;
  badge: CoverageBadge;
  age?: string;
  detail?: string;
}) {
  return (
    <li className="flex flex-wrap items-center gap-x-3 gap-y-1 px-4 py-2 text-sm sm:px-5">
      <span className="min-w-0 flex-1 basis-40">
        <span data-identity className="block font-mono text-[13px] text-[var(--text-primary)] [overflow-wrap:anywhere]">
          {name}
        </span>
        {detail && badge !== "on-schedule" && (
          <span className="mt-0.5 block text-xs text-[var(--text-secondary)] [overflow-wrap:anywhere]">{detail}</span>
        )}
      </span>
      {age && (
        <span className="shrink-0 text-xs text-[var(--text-tertiary)]" title="Last run that succeeded">
          {age}
        </span>
      )}
      <StatusPill status={BADGE[badge]} variant="tinted" />
    </li>
  );
}

function AddonBackupList({
  addons,
  volumes,
  complete,
}: {
  addons: AddonBackupRow[];
  volumes: ServiceVolumeRow[];
  complete: boolean;
}) {
  const listed = addons.filter((a) => !a.exempt);
  if (listed.length === 0 && volumes.length === 0) return null;
  const rank: Record<CoverageBadge, number> = {
    overdue: 0,
    unprotected: 1,
    unsupported: 2,
    "first-pending": 3,
    "not-covered": 4,
    "on-schedule": 5,
    "via-instance": 6,
  };
  const sorted = [...listed].sort(
    (a, b) => rank[addonBadge(a)] - rank[addonBadge(b)] || a.addon.localeCompare(b.addon),
  );
  return (
    <SettingsSection
      id="addon-backups"
      title="Addon and volume backups"
      description={
        <>
          Overdue first, then addons with no schedule, then scheduled ones still waiting for their first run. Ages are the last run that succeeded.
          {!complete && <span className="ml-1 text-[var(--warning)]">Partial list: some namespaces couldn&apos;t be read.</span>}
        </>
      }
      flush
    >
      <ul className="divide-y divide-[var(--border-subtle)]">
        {sorted.map((a) => (
          <CoverageRow
            key={`${a.namespace}/${a.addon}`}
            name={a.addon}
            badge={addonBadge(a)}
            age={a.lastSuccessAt ? relativeTime(a.lastSuccessAt) : undefined}
            detail={coverageDetail(a.detail)}
          />
        ))}
        {volumes.flatMap(volumeRows).map(({ key, ...row }) => (
          <CoverageRow key={key} {...row} />
        ))}
      </ul>
    </SettingsSection>
  );
}

function HealthRow({ title, h }: { title: string; h: HealthEntry }) {
  const Icon = h.healthy ? ShieldCheck : ShieldAlert;
  return (
    <div className="flex items-start gap-3">
      <Icon
        className={cn("mt-0.5 h-4 w-4 shrink-0", h.healthy ? "text-[var(--success)]" : "text-[var(--warning)]")}
      />
      <div className="min-w-0">
        <p className="text-sm font-medium text-[var(--text-primary)]">{title}</p>
        <p className={cn("mt-0.5 text-sm", h.healthy ? "text-[var(--text-secondary)]" : "text-[var(--warning)]")}>
          {h.detail}
        </p>
        {h.lastSuccessAt && (
          <p className="mt-0.5 text-xs text-[var(--text-tertiary)]">
            Last success {new Date(h.lastSuccessAt).toLocaleString()}
            {h.schedule && (
              <>
                {" · schedule "}
                <span className="font-mono">{h.schedule}</span>
              </>
            )}
          </p>
        )}
      </div>
    </div>
  );
}

// MaintenanceHealthBanners surfaces the health of the two silent
// cluster-maintenance jobs: the control-plane DB backup (opt-in, self-
// suspends silently) and the registry GC (whose failure fills the
// registry PVC until builds break). Separate from the addon-backup S3
// config form below.
// CoverageHeadline leads the page: how many addons have no schedule and
// how many scheduled ones are overdue. Green only when every addon is
// covered, nothing is overdue and S3 is set up. What else needs doing is
// listed under it, so the page has one alarm instead of a stack of them.
function CoverageHeadline({ data, s3 }: { data: BackupHealthResp; s3: "yes" | "no" | "unknown" }) {
  const volumes = data.serviceVolumes ?? [];
  const complete = data.addonBackupsComplete !== false && data.serviceVolumesComplete !== false;
  const c = summarizeAddonBackups(data.addonBackups ?? []);
  const items = volumes.flatMap((v) => v.items ?? []);
  const volumesOpen = volumes.filter((v) => !v.exempt && !v.items?.length).length + items.filter((v) => !v.scheduled).length;
  const volumesFailing = items.filter((v) => v.scheduled && !v.healthy).length;
  const firstPending =
    (data.addonBackups ?? []).filter((a) => addonBadge(a) === "first-pending").length +
    items.filter((v) => volumeBadge(v) === "first-pending").length;

  const parts = [c.total === 0 ? "No addons to back up" : addonBackupCoverageText(c)];
  if (volumesOpen > 0) parts.push(`${volumesOpen} volume${volumesOpen === 1 ? "" : "s"} not backed up`);
  if (volumesFailing > 0) parts.push(`${volumesFailing} volume backup${volumesFailing === 1 ? "" : "s"} failing`);
  const good = c.uncovered === 0 && c.failing === 0 && volumesOpen === 0 && volumesFailing === 0 && firstPending === 0 && s3 === "yes" && complete;
  if (c.failing > 0) parts.push(`${c.failing} overdue`);
  if (firstPending > 0) parts.push(`${firstPending} waiting for a first backup`);
  const Icon = good ? ShieldCheck : ShieldAlert;
  const unexported = data.backupKeysUnexported?.length ?? 0;
  const issues: { key: string; tone: "danger" | "warning"; title: string; body: ReactNode }[] = [];
  if (data.backupKeys && !data.backupKeys.healthy) {
    issues.push({
      key: "keys",
      tone: "danger",
      title: "Backup encryption keys exist only in this cluster",
      body: (
        <>
          {plural(data.backupKeys.overdue.length, "backup key")}
          {data.backupKeys.controlPlaneOverdue ? ", including the control-plane database key," : ""} have never been exported. If the
          cluster is lost, every backup they encrypted is unreadable. Run <code>kuso backup keys export --file &lt;path&gt;</code> and
          store the file off-cluster.
        </>
      ),
    });
  } else if (unexported > 0) {
    issues.push({
      key: "keys",
      tone: "warning",
      title: "New backup keys not exported yet",
      body: (
        <>
          {plural(unexported, "backup key")} {unexported === 1 ? "has" : "have"} never been exported. Run{" "}
          <code>kuso backup keys export</code> and store the file off-cluster.
        </>
      ),
    });
  }
  if (data.bucket?.warnings?.length) {
    issues.push({
      key: "bucket",
      tone: "warning",
      title: `Backup bucket ${data.bucket.bucket}`,
      body: (
        <ul className="list-disc space-y-0.5 pl-4">
          {data.bucket.warnings.map((w) => (
            <li key={w}>{coverageDetail(w)}.</li>
          ))}
        </ul>
      ),
    });
  }
  return (
    <section className="overflow-hidden rounded-md border border-[var(--border-subtle)] bg-[var(--bg-secondary)]">
      <div
        role="status"
        className={cn(
          "flex flex-wrap items-center gap-x-3 gap-y-2 px-4 py-3 sm:px-5",
          good ? "bg-[var(--success-subtle)]" : "bg-[var(--warning-subtle)]",
        )}
      >
        <Icon aria-hidden className={cn("h-5 w-5 shrink-0", good ? "text-[var(--success)]" : "text-[var(--warning)]")} />
        <div className="min-w-0 flex-1 basis-52">
          <p className="text-sm font-semibold text-[var(--text-primary)]">{parts.join(" · ")}</p>
          <p className="mt-0.5 text-xs text-[var(--text-secondary)]">
            {s3 === "no"
              ? "S3 storage isn't set up, so no scheduled backup can land anywhere."
              : good
                ? "Every addon's and volume's last scheduled backup landed."
                : c.uncovered > 0
                  ? "Addons without a schedule aren't backed up. Set one on each addon's Backups tab."
                  : volumesOpen > 0 && c.failing === 0
                    ? "Turn on backups for a volume in its service's settings, under Volumes."
                    : c.failing === 0 && volumesFailing === 0
                      ? "Nothing has failed. New schedules are covered once their first run lands."
                      : "A scheduled run hasn't succeeded since its last tick. Open the addon's Backups tab for the log."}
            {!complete && " Some namespaces couldn't be read, so the counts may be low."}
          </p>
        </div>
        {s3 === "no" && (
          <Button size="sm" render={<a href="#s3-storage" />} nativeButton={false}>
            Set up S3
          </Button>
        )}
      </div>
      {issues.length > 0 && (
        <ul className="divide-y divide-[var(--border-subtle)] border-t border-[var(--border-subtle)]">
          {issues.map((i) => (
            <li key={i.key} className="flex items-start gap-3 px-4 py-3 sm:px-5">
              {i.tone === "danger" ? (
                <OctagonAlert aria-hidden className="mt-0.5 h-4 w-4 shrink-0 text-[var(--danger)]" />
              ) : (
                <AlertTriangle aria-hidden className="mt-0.5 h-4 w-4 shrink-0 text-[var(--warning)]" />
              )}
              <div className="min-w-0 pl-1">
                <p className="text-sm font-medium text-[var(--text-primary)]">{i.title}</p>
                <p className="mt-0.5 text-xs leading-relaxed text-[var(--text-secondary)] [overflow-wrap:anywhere]">{i.body}</p>
              </div>
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}

function MaintenanceHealthBanners({ s3 }: { s3: "yes" | "no" | "unknown" }) {
  const health = useQuery({
    queryKey: ["admin", "backup-health"],
    queryFn: () => api<BackupHealthResp>("/api/admin/backup-health"),
    refetchInterval: 60_000,
  });
  if (health.isPending) return null;
  // An errored fetch must NOT silently render nothing — that reads as
  // "backups are healthy" when we actually don't know. Surface the
  // failure so an operator investigates instead of assuming green.
  if (health.isError || !health.data) {
    return (
      <SettingsNotice tone="warning" title="Couldn't load backup and registry-GC health">
        {health.error instanceof Error ? `${health.error.message}. ` : ""}Backup status is unknown; check the
        control plane.
      </SettingsNotice>
    );
  }
  const { backup, registryGC } = health.data;
  return (
    <>
      <CoverageHeadline data={health.data} s3={s3} />
      <AddonBackupList
        addons={health.data.addonBackups ?? []}
        volumes={health.data.serviceVolumes ?? []}
        complete={health.data.addonBackupsComplete !== false && health.data.serviceVolumesComplete !== false}
      />
      <SettingsSection title="Maintenance jobs" description="Silent cluster jobs that break things when they stop running.">
        <HealthRow title="Control-plane database backup" h={backup} />
        <HealthRow title="Registry garbage collection" h={registryGC} />
      </SettingsSection>
    </>
  );
}

interface BackupSettings {
  bucket: string;
  endpoint: string;
  region: string;
  accessKeyId: string;
  secretAccessKey?: string;
  hasSecret: boolean;
  allowInsecureHttp?: boolean;
}

// Backups settings page. Writes to /api/admin/backup-settings which
// upserts the kuso-backup-s3 Secret. Once configured, every addon
// with a backup.schedule kicks pg_dump → S3 every cron tick.
export default function BackupSettingsPage() {
  const qc = useQueryClient();
  const isAdmin = useCan(Perms.SettingsAdmin);
  const settings = useQuery({
    queryKey: ["admin", "backup-settings"],
    queryFn: () => api<BackupSettings>("/api/admin/backup-settings"),
  });
  const f = useFieldErrors<S3Field>();
  const [form, setForm] = useState<BackupSettings>({
    bucket: "",
    endpoint: "",
    region: "auto",
    accessKeyId: "",
    secretAccessKey: "",
    hasSecret: false,
  });
  useEffect(() => {
    if (settings.data) {
      setForm({
        ...settings.data,
        secretAccessKey: "", // never preload — empty = leave alone on save
      });
    }
  }, [settings.data]);

  const save = useMutation({
    mutationFn: (body: BackupSettings) =>
      api("/api/admin/backup-settings", { method: "PUT", body }),
    onSuccess: () => {
      toast.success("Backup settings saved");
      qc.invalidateQueries({ queryKey: ["admin", "backup-settings"] });
    },
    onError: (e) => toastError(e, "Save failed"),
  });

  const edited = !!settings.data && JSON.stringify(form) !== JSON.stringify({ ...settings.data, secretAccessKey: "" });
  useUnsavedGuard("backup-settings", edited && !(save.isSuccess && save.variables === form), { label: "S3 storage" });

  return (
    <SettingsPage
      title="Backups"
      description="Backup health across the cluster, the control-plane database, and the S3 bucket every addon backup uploads to."
    >
      <MaintenanceHealthBanners s3={settings.data ? (settings.data.hasSecret ? "yes" : "no") : "unknown"} />

      {isAdmin && <ControlPlaneBackupSection />}

      {settings.isPending ? (
        <Skeleton className="h-72 w-full rounded-md" />
      ) : settings.isError ? (
        <QueryErrorState
          what="backup settings"
          error={settings.error}
          onRetry={() => void settings.refetch()}
        />
      ) : (
        <form
          onSubmit={(e) => {
            e.preventDefault();
            const ok = f.check({
              bucket: !form.bucket && "Enter the bucket name",
              endpoint: !form.endpoint && "Enter the endpoint URL",
              accessKeyId: !form.accessKeyId && "Enter the access key ID",
              secret: !form.hasSecret && !form.secretAccessKey && "Enter the secret access key",
            });
            if (ok) save.mutate(form);
          }}
        >
          <SettingsSection
            id="s3-storage"
            title="S3 storage"
            description="Credentials every addon backup job uses. Schedule backups per addon on its Backups tab (open the addon on the project canvas)."
            footerHint={
              settings.data?.hasSecret ? (
                <span className="inline-flex items-center gap-1">
                  <Check className="h-3.5 w-3.5 text-[var(--success)]" /> Configured
                </span>
              ) : (
                "Not configured"
              )
            }
            footer={
              <Button size="sm" type="submit" disabled={save.isPending}>
                <Save className="h-3.5 w-3.5" />
                {save.isPending ? "Saving…" : "Save"}
              </Button>
            }
          >
            <div className="grid grid-cols-1 gap-5 sm:grid-cols-2">
              <Field
                label="Bucket"
                hint="S3 bucket name."
                value={form.bucket}
                errors={f}
                name="bucket"
                onChange={(v) => setForm((s) => ({ ...s, bucket: v }))}
              />
              <Field
                label="Region"
                hint="Leave “auto” for most providers."
                value={form.region}
                onChange={(v) => setForm((s) => ({ ...s, region: v }))}
              />
            </div>
            <Field
              label="Endpoint"
              hint="An https:// URL for any S3-compatible store."
              placeholder="e.g. https://s3.fr-par.scw.cloud"
              value={form.endpoint}
              errors={f}
              name="endpoint"
              onChange={(v) => setForm((s) => ({ ...s, endpoint: v }))}
            />
            {/^http:\/\//i.test(form.endpoint.trim()) && (
              <div className="flex items-start gap-3">
                <Switch
                  on={!!form.allowInsecureHttp}
                  onChange={(v) => setForm((s) => ({ ...s, allowInsecureHttp: v }))}
                  labelledBy="backup-allow-http"
                  describedBy="backup-allow-http-hint"
                  className="mt-0.5"
                />
                <div className="min-w-0">
                  <p id="backup-allow-http" className="text-sm font-medium text-[var(--text-primary)]">
                    Allow plain http
                  </p>
                  <p id="backup-allow-http-hint" className="text-xs text-[var(--text-secondary)]">
                    Every backup and the requests carrying it cross the network unencrypted. Use https unless the
                    store is on a network you trust.
                  </p>
                </div>
              </div>
            )}
            <div className="grid grid-cols-1 gap-5 sm:grid-cols-2">
              <Field
                label="Access key ID"
                value={form.accessKeyId}
                errors={f}
                name="accessKeyId"
                onChange={(v) => setForm((s) => ({ ...s, accessKeyId: v }))}
              />
              <Field
                label="Secret access key"
                hint={form.hasSecret ? "Leave empty to keep the current key." : "Required."}
                type="password"
                value={form.secretAccessKey ?? ""}
                errors={f}
                name="secret"
                onChange={(v) => setForm((s) => ({ ...s, secretAccessKey: v }))}
              />
            </div>
          </SettingsSection>
        </form>
      )}
    </SettingsPage>
  );
}

type S3Field = "bucket" | "endpoint" | "accessKeyId" | "secret";

function Field({
  label,
  hint,
  value,
  onChange,
  type = "text",
  placeholder,
  errors,
  name,
}: {
  label: string;
  hint?: string;
  errors?: ReturnType<typeof useFieldErrors<S3Field>>;
  name?: S3Field;
  value: string;
  onChange: (v: string) => void;
  type?: "text" | "password";
  placeholder?: string;
}) {
  const id = `backup-${label.toLowerCase().replace(/\s+/g, "-")}`;
  return (
    <SettingsField label={label} hint={hint} htmlFor={id}>
      <Input
        id={id}
        type={type}
        value={value}
        onChange={(e) => onChange(e.target.value)}
        placeholder={placeholder}
        className="font-mono"
        autoComplete="off"
        spellCheck={false}
        {...(errors && name ? errors.field(name) : {})}
      />
      {errors && name && <FieldError {...errors.error(name)} />}
    </SettingsField>
  );
}
