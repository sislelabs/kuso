import { api, ApiError } from "@/lib/api-client";
import { binnedItem, type BinnedItem } from "@/features/trash/api";
import { env } from "@/lib/env";
import { verifyCompleteGzip } from "@/lib/gzip-verify";
import type {
  AddonSize,
  KusoAddon,
  KusoAddonSummary,
  KusoEnvironment,
  KusoEnvironmentSummary,
  KusoProject,
  KusoService,
  KusoServiceSummary,
} from "@/types/projects";

export async function listProjects(): Promise<KusoProject[]> {
  return api<KusoProject[]>("/api/projects");
}

// ProjectSummaryMetrics mirrors the server's projectMetricsResponse
// (kubernetes_env_metrics.go) — the per-project CPU/RAM rollup shown on
// the dashboard cards.
export interface ProjectSummaryMetrics {
  project: string;
  cpuMillicores: number;
  memBytes: number;
  pods: number;
  envs: number;
}

// ProjectSummaryItem mirrors the server's projectSummaryItem: the same
// payload as GET /api/projects/{name} (describe) plus the metrics
// rollup, one item per project the caller can access.
export interface ProjectSummaryItem {
  project: KusoProject;
  services: KusoServiceSummary[];
  environments: KusoEnvironmentSummary[];
  // null: the server couldn't read them. undefined: it's too old to send them.
  addons?: KusoAddonSummary[] | null;
  metrics: ProjectSummaryMetrics;
}

// getProjectsSummary is the batched dashboard fetch: ONE request
// replaces the old per-card describe + per-card metrics fan-out (2N
// requests for N projects). The server enforces the same tenancy filter
// as /api/projects, so the items are exactly the caller's cards.
export async function getProjectsSummary(): Promise<ProjectSummaryItem[]> {
  return api<ProjectSummaryItem[]>("/api/projects/summary");
}

// ProjectsPulse mirrors the server's projectsPulseResponse: the last
// 24h of traffic and deploys across the caller's projects.
export interface ProjectsPulse {
  since: string;
  stepSeconds: number;
  /** [unixSeconds, requests per minute] */
  requests: [number, number][];
  requestsAvailable: boolean;
  deploys: { project: string; service: string; at: string }[];
}

export async function getProjectsPulse(): Promise<ProjectsPulse> {
  return api<ProjectsPulse>("/api/projects/pulse");
}

export async function getProject(name: string): Promise<{
  project: KusoProject;
  services: KusoService[];
  environments: KusoEnvironment[];
}> {
  return api(`/api/projects/${encodeURIComponent(name)}`);
}

export async function listServices(project: string): Promise<KusoService[]> {
  return api<KusoService[]>(`/api/projects/${encodeURIComponent(project)}/services`);
}

export async function listEnvironments(
  project: string
): Promise<KusoEnvironment[]> {
  return api<KusoEnvironment[]>(`/api/projects/${encodeURIComponent(project)}/envs`);
}

// stopProject hard-stops every service in the project (scale to 0).
// Server returns 202 Accepted; visitors get a 503 until start.
export async function stopProject(project: string): Promise<void> {
  return api(`/api/projects/${encodeURIComponent(project)}/stop`, {
    method: "POST",
  });
}

// startProject clears the hard-stop on every service in the project.
export async function startProject(project: string): Promise<void> {
  return api(`/api/projects/${encodeURIComponent(project)}/start`, {
    method: "POST",
  });
}

export interface CreateServiceEnvBody {
  name: string;
  branch: string;
  host?: string;
  // true = use production's addons instead of per-env copies.
  shareAddons?: boolean;
  // Seed the env's new postgres from this env's database.
  seedFrom?: string;
  // Stateful addon kinds to give their own copy; empty = all.
  addons?: string[];
}

export async function createEnvironment(
  project: string,
  service: string,
  body: CreateServiceEnvBody
): Promise<KusoEnvironment & { warnings?: string[] }> {
  return api(
    `/api/projects/${encodeURIComponent(project)}/services/${encodeURIComponent(service)}/envs`,
    { method: "POST", body }
  );
}

// deleteEnvironment deletes ONE env CR (full name, e.g. shop-api-staging)
// plus its per-env secret, cloned addon data and volume PVCs. Production
// envs are refused server-side.
// Resolves to the recycle-bin entry, or null when deleted for good.
export async function deleteEnvironment(project: string, envCRName: string): Promise<BinnedItem | null> {
  const res = await api<unknown>(`/api/projects/${encodeURIComponent(project)}/envs/${encodeURIComponent(envCRName)}`, {
    method: "DELETE",
  });
  return binnedItem(res);
}

// EnvGroupSummary mirrors projects.EnvGroupSummary on the server. An
// "env group" is the project-level environment concept (production /
// staging / client-demo) that spans every service + addon. The group
// is grouped-by-label, not its own CRD — see env_groups.go.
export interface EnvGroupSummary {
  name: string;
  project: string;
  // "production" | "preview" | "custom"
  kind: string;
  services: string[];
  addons: string[];
  addonPolicy?: Record<string, "fresh" | "shared">;
  createdAt?: string;
  // Create-only: "<clone-svc>: KEY" literals the server retargeted from
  // a sibling's production URL to its clone in the new env.
  rewrittenEnvVars?: string[];
  // Create-only: literals that still name a host under the project's
  // domain and couldn't be mapped — they may still reach production.
  warnings?: string[];
  // The create or delete under way, or the last one for an hour.
  operation?: {
    kind: "create" | "delete";
    state: "running" | "succeeded" | "failed";
    done: number;
    total: number;
    error?: string;
  };
}

export async function listEnvGroups(project: string): Promise<EnvGroupSummary[]> {
  return api(`/api/projects/${encodeURIComponent(project)}/env-groups`);
}

export async function createEnvGroup(
  project: string,
  body: {
    name: string;
    addonPolicy?: Record<string, "fresh" | "shared">;
    // "none": clones don't inherit production's project shared secrets.
    sharedKeys?: "inherit" | "none";
  },
): Promise<EnvGroupSummary> {
  const g = await api<EnvGroupSummary>(`/api/projects/${encodeURIComponent(project)}/env-groups`, {
    method: "POST",
    body,
  });
  return (await envGroupSettled(project, g)) ?? g;
}

const ENV_GROUP_POLL_MS = 2000;

// envGroupSettled follows an operation the server answered 202 for until it is
// over. Null: the group is gone, as a delete leaves it.
async function envGroupSettled(project: string, g: EnvGroupSummary): Promise<EnvGroupSummary | null> {
  while (g.operation?.state === "running") {
    await new Promise((r) => setTimeout(r, ENV_GROUP_POLL_MS));
    try {
      g = await api<EnvGroupSummary>(
        `/api/projects/${encodeURIComponent(project)}/env-groups/${encodeURIComponent(g.name)}`,
      );
    } catch (e) {
      if (e instanceof ApiError && e.status === 404) return null;
      throw e;
    }
  }
  if (g.operation?.state === "failed") throw new Error(g.operation.error || `The ${g.operation.kind} failed`);
  return g;
}

// deleteEnvGroup resolves true when the environment went to the recycle
// bin, false when it was deleted for good (a preview, or the bin is off).
export async function deleteEnvGroup(project: string, name: string): Promise<boolean> {
  const res = await api<(EnvGroupSummary & { inBin?: undefined }) | { inBin: true } | undefined>(
    `/api/projects/${encodeURIComponent(project)}/env-groups/${encodeURIComponent(name)}?confirm=${encodeURIComponent(name)}`,
    { method: "DELETE" },
  );
  if (res?.inBin) return true;
  if (res?.operation) await envGroupSettled(project, res);
  return false;
}

export async function setEnvGroupServiceBranch(
  project: string,
  envName: string,
  serviceShort: string,
  branch: string,
): Promise<void> {
  await api(
    `/api/projects/${encodeURIComponent(project)}/env-groups/${encodeURIComponent(envName)}/services/${encodeURIComponent(serviceShort)}/branch`,
    { method: "PATCH", body: { branch } },
  );
}

export async function listAddons(project: string): Promise<KusoAddon[]> {
  const addons = await api<KusoAddon[]>(`/api/projects/${encodeURIComponent(project)}/addons`);
  // A deleted addon lingers while its release is uninstalled.
  return addons.filter((a) => !a.metadata.deletionTimestamp);
}

export async function addAddon(
  project: string,
  body: {
    name: string;
    kind: string;
    external?: { secretName: string; secretKeys?: string[] };
    useInstanceAddon?: string;
    version?: string;
    ha?: boolean;
    storageSize?: string;
    // tls=require opts a managed postgres addon into in-cluster wire TLS
    // (sslmode=require). Omit / "disable" = plaintext default.
    tls?: "disable" | "require";
  }
): Promise<KusoAddon> {
  return api(
    `/api/projects/${encodeURIComponent(project)}/addons`,
    { method: "POST", body }
  );
}

// resyncExternalAddon re-mirrors the upstream Secret. Use after
// rotating credentials on the managed datastore side.
export async function resyncExternalAddon(
  project: string,
  addon: string
): Promise<void> {
  return api(
    `/api/projects/${encodeURIComponent(project)}/addons/${encodeURIComponent(addon)}/resync-external`,
    { method: "POST" }
  );
}

// resyncInstanceAddon re-provisions the per-project DB on a shared
// instance addon and rotates the password.
export async function resyncInstanceAddon(
  project: string,
  addon: string
): Promise<void> {
  return api(
    `/api/projects/${encodeURIComponent(project)}/addons/${encodeURIComponent(addon)}/resync-instance`,
    { method: "POST" }
  );
}

// repairAddonPassword fixes the helm-chart password drift bug —
// ALTER USER inside the running pod to match the conn secret. Use
// when the SQL console returns "password authentication failed".
export async function repairAddonPassword(
  project: string,
  addon: string
): Promise<void> {
  return api(
    `/api/projects/${encodeURIComponent(project)}/addons/${encodeURIComponent(addon)}/repair-password`,
    { method: "POST" }
  );
}

// PublicTCPOptions restricts a public TCP endpoint. An omitted field keeps
// the addon's current value; [] / 0 clears it.
export interface PublicTCPOptions {
  sourceRanges?: string[];
  maxConnections?: number;
}

// enableAddonPublicTCP allocates a port from the cluster's configured
// pool, flips spec.publicTCP on the addon, and returns the allocated
// port. Admin-only server-side. Idempotent: re-enabling keeps the
// existing port and applies only the passed options.
export async function enableAddonPublicTCP(
  project: string,
  addon: string,
  opts?: PublicTCPOptions,
): Promise<{ port: number; sourceRanges?: string[]; maxConnections?: number }> {
  return api(
    `/api/projects/${encodeURIComponent(project)}/addons/${encodeURIComponent(addon)}/public-tcp`,
    opts ? { method: "POST", body: opts } : { method: "POST" },
  );
}

// disableAddonPublicTCP frees the addon's allocated port back to the
// pool and the operator unrenders the IngressRouteTCP on next
// reconcile. Admin-only, idempotent.
export async function disableAddonPublicTCP(
  project: string,
  addon: string,
): Promise<void> {
  return api(
    `/api/projects/${encodeURIComponent(project)}/addons/${encodeURIComponent(addon)}/public-tcp`,
    { method: "DELETE" },
  );
}

// A deleted addon whose data volumes were kept.
export interface RetainedAddon {
  name: string;
  kind: string;
  version?: string;
  deletedAt?: string;
  volumes: string[];
  needsAdmin: boolean;
  needsVersion: boolean;
  // Its connection Secret is gone; the kind must be given too (CLI).
  needsKind?: boolean;
}

export async function listRetainedAddons(project: string): Promise<RetainedAddon[]> {
  return api<RetainedAddon[]>(`/api/projects/${encodeURIComponent(project)}/retained-addons`);
}

export async function reattachAddon(
  project: string,
  addon: string,
  body: { confirm: string; version?: string },
): Promise<void> {
  return api(
    `/api/projects/${encodeURIComponent(project)}/addons/${encodeURIComponent(addon)}/reattach`,
    { method: "POST", body },
  );
}

export async function deleteAddon(project: string, addon: string, purgeData = false): Promise<BinnedItem | null> {
  // ?confirm=<addon> is required server-side to acknowledge data
  // loss. The UI's confirm dialog already has the user type the
  // addon name; we pass that value verbatim. The server compares
  // it against the path param and rejects on mismatch.
  const res = await api<unknown>(
    `/api/projects/${encodeURIComponent(project)}/addons/${encodeURIComponent(addon)}?confirm=${encodeURIComponent(addon)}${purgeData ? "&purgeData=true" : ""}`,
    { method: "DELETE" }
  );
  return binnedItem(res);
}

// updateAddon applies a partial update to spec.{version,size,ha,
// storageSize,database,backup,pooler}. Pass undefined for fields you
// don't want to change.
export interface UpdateAddonBody {
  version?: string;
  size?: AddonSize;
  ha?: boolean;
  storageSize?: string;
  database?: string;
  // backup.schedule = "" disables scheduled backups (the chart drops
  // the CronJob). retentionDays = 0 keeps backups forever; the chart
  // skips the prune step in that case.
  backup?: {
    schedule?: string;
    retentionDays?: number;
  };
  // pooler.enabled toggles the opt-in PgBouncer pooler (postgres
  // addons only). Omit to leave the current setting unchanged.
  pooler?: {
    enabled?: boolean;
    // externalBackend pools an external managed database; host/port
    // are that provider's endpoint. poolSize 0 = chart default (25).
    externalBackend?: boolean;
    host?: string;
    port?: number;
    poolSize?: number;
  };
  // tls flips in-cluster wire TLS (postgres only). The DB pod
  // restarts serving/dropping TLS and the conn secret re-renders
  // with the matching sslmode; subscribed services keep the OLD
  // sslmode until their pods restart. Omit to leave unchanged.
  tls?: "disable" | "require";
}

export async function updateAddon(
  project: string,
  addon: string,
  body: UpdateAddonBody
): Promise<KusoAddon> {
  return api(
    `/api/projects/${encodeURIComponent(project)}/addons/${encodeURIComponent(addon)}`,
    { method: "PATCH", body }
  );
}

// setAddonPlacement pins the addon's StatefulSet to a subset of nodes.
// Pass an empty body to clear (schedule anywhere). Server validates
// that at least one cluster node matches the labels — a 400 with
// "no cluster node matches placement" comes back when the selector
// is unsatisfiable.
export async function setAddonPlacement(
  project: string,
  addon: string,
  body: { labels?: Record<string, string>; nodes?: string[] }
): Promise<void> {
  return api(
    `/api/projects/${encodeURIComponent(project)}/addons/${encodeURIComponent(addon)}/placement`,
    { method: "PUT", body }
  );
}

export interface BackupObject {
  key: string;
  size: number;
  when: string;
  // "pre-restore": the copy a restore took of the data it overwrote.
  kind?: "pre-restore";
  restoredKey?: string;
  restoredBy?: string;
}

export async function listBackups(project: string, addon: string): Promise<BackupObject[]> {
  return api<BackupObject[]>(
    `/api/projects/${encodeURIComponent(project)}/addons/${encodeURIComponent(addon)}/backups`
  );
}

export async function restoreBackup(
  project: string,
  addon: string,
  key: string,
  // Optional destination addon. Empty/undefined = restore in-place
  // (overwrites the source — destructive). Set to a sibling addon's
  // short name to restore non-destructively into that addon.
  into?: string,
  // For an in-place restore the server requires `confirm` to equal the
  // destination addon name (acknowledging data loss, mirroring delete).
  // Ignored when restoring into a distinct sibling addon.
  confirm?: string,
  // Postgres: drop everything in the destination first, in the same
  // transaction.
  replace?: boolean
): Promise<{ job: string; snapshotJob?: string; warning?: string }> {
  return api(
    `/api/projects/${encodeURIComponent(project)}/addons/${encodeURIComponent(addon)}/backups/restore`,
    { method: "POST", body: { key, into, confirm, replace: replace || undefined } }
  );
}

// downloadAddonBackup streams an on-demand dump of the addon (postgres →
// gzipped SQL, s3 → gzipped tar) and triggers a browser save. Independent
// of the S3-scheduled-backup config, so it works even when listBackups
// returns 503 "backup not configured". We fetch the raw body rather than
// go through api() (which parses JSON) because the response is binary.
export async function downloadAddonBackup(project: string, addon: string): Promise<void> {
  const res = await fetch(
    `${env.apiBase}/api/projects/${encodeURIComponent(project)}/addons/${encodeURIComponent(addon)}/backups/download`,
    { credentials: "include" }
  );
  if (!res.ok) {
    // Error bodies are short text (the handler's http.Error); surface it.
    const detail = await res.text().catch(() => "");
    throw new Error(detail.trim() || `${res.status} ${res.statusText}`);
  }
  const blob = await res.blob();
  // Refuse to save a truncated dump: the server's X-Kuso-Backup-Status
  // trailer is invisible to fetch(), so check the gzip itself.
  await verifyCompleteGzip(blob);
  const filename =
    filenameFromDisposition(res.headers.get("Content-Disposition")) ??
    `${project}-${addon}.gz`;
  const url = URL.createObjectURL(blob);
  const a = document.createElement("a");
  a.href = url;
  a.download = filename;
  document.body.appendChild(a);
  a.click();
  a.remove();
  URL.revokeObjectURL(url);
}

// filenameFromDisposition extracts the attachment filename the server set
// (e.g. `attachment; filename="proj-addon-20260704T....sql.gz"`).
function filenameFromDisposition(cd: string | null): string | null {
  if (!cd) return null;
  const m = /filename\*?=(?:UTF-8'')?"?([^";]+)"?/i.exec(cd);
  return m ? decodeURIComponent(m[1]) : null;
}

export interface SQLTable {
  schema: string;
  name: string;
}
export async function listSQLTables(
  project: string,
  addon: string,
  database?: string
): Promise<SQLTable[]> {
  return api<SQLTable[]>(
    `/api/projects/${encodeURIComponent(project)}/addons/${encodeURIComponent(addon)}/sql/tables${dbQS(database)}`
  );
}

// Multi-DB postgres addons (one server, a logical database per tenant):
// the picker lists databases here and every other /sql call carries the
// picked name via ?database= (dbQS). Absent/empty = the addon's default.
export async function listSQLDatabases(project: string, addon: string): Promise<string[]> {
  const res = await api<{ databases: string[] | null }>(
    `/api/projects/${encodeURIComponent(project)}/addons/${encodeURIComponent(addon)}/sql/databases`
  );
  return res.databases ?? [];
}

function dbQS(database?: string, sep: "?" | "&" = "?"): string {
  return database ? `${sep}database=${encodeURIComponent(database)}` : "";
}

export interface SQLQueryResponse {
  columns: string[];
  rows: string[][];
  // nulls[r][c] is true when the cell is SQL NULL (rows carry "" for
  // both NULL and the empty string). Absent on older servers.
  nulls?: boolean[][];
  // types[c] is the database's name for column c's type. Absent on older servers.
  types?: string[];
  truncated: boolean;
  elapsed: string;
}
export async function runSQL(
  project: string,
  addon: string,
  query: string,
  limit?: number,
  database?: string
): Promise<SQLQueryResponse> {
  const res = await api<SQLQueryResponse>(
    `/api/projects/${encodeURIComponent(project)}/addons/${encodeURIComponent(addon)}/sql/query${dbQS(database)}`,
    { method: "POST", body: { query, limit } }
  );
  // Statements like SET return no columns, which Go encodes as null.
  return { ...res, columns: res.columns ?? [], rows: res.rows ?? [] };
}

// --- Structured data browser/editor ---------------------------------
//
// The grid reads paginated rows for one table and writes single rows by
// primary key. A value crosses the wire as { value, isNull } so NULL is
// distinct from "" / 0 / false; the server binds it as a parameter and
// lets Postgres do the final type coercion.

export interface SQLCellValue {
  value: unknown;
  isNull: boolean;
}

export interface SQLColumn {
  name: string;
  dataType: string;
  udtName: string;
  nullable: boolean;
  default?: string;
  ordinal: number;
  isEnum: boolean;
  enumValues?: string[];
}

export interface SQLColumnsResponse {
  columns: SQLColumn[];
  primaryKey: string[];
  editable: boolean;
}

export async function getSQLColumns(
  project: string,
  addon: string,
  schema: string,
  table: string,
  database?: string
): Promise<SQLColumnsResponse> {
  const params = new URLSearchParams({ schema, table });
  if (database) params.set("database", database);
  const qs = params.toString();
  return api<SQLColumnsResponse>(
    `/api/projects/${encodeURIComponent(project)}/addons/${encodeURIComponent(addon)}/sql/columns?${qs}`
  );
}

export interface SQLRowsResponse {
  columns: string[];
  rows: string[][];
  nulls: boolean[][];
  total: number;
  truncated: boolean;
  elapsed: string;
}

export async function getSQLRows(
  project: string,
  addon: string,
  opts: {
    schema: string;
    table: string;
    limit?: number;
    offset?: number;
    orderBy?: string;
    dir?: "asc" | "desc";
    database?: string;
  }
): Promise<SQLRowsResponse> {
  const qs = new URLSearchParams({ schema: opts.schema, table: opts.table });
  if (opts.database) qs.set("database", opts.database);
  if (opts.limit != null) qs.set("limit", String(opts.limit));
  if (opts.offset != null) qs.set("offset", String(opts.offset));
  if (opts.orderBy) qs.set("orderBy", opts.orderBy);
  if (opts.dir) qs.set("dir", opts.dir);
  return api<SQLRowsResponse>(
    `/api/projects/${encodeURIComponent(project)}/addons/${encodeURIComponent(addon)}/sql/rows?${qs.toString()}`
  );
}

function rowsURL(project: string, addon: string, database?: string): string {
  return `/api/projects/${encodeURIComponent(project)}/addons/${encodeURIComponent(addon)}/sql/rows${dbQS(database)}`;
}

export interface SQLWriteResult {
  columns: string[];
  row: string[];
}

export async function insertSQLRow(
  project: string,
  addon: string,
  schema: string,
  table: string,
  values: Record<string, SQLCellValue>,
  database?: string
): Promise<SQLWriteResult> {
  return api<SQLWriteResult>(rowsURL(project, addon, database), {
    method: "POST",
    body: { schema, table, values },
  });
}

export async function updateSQLRow(
  project: string,
  addon: string,
  schema: string,
  table: string,
  pk: Record<string, SQLCellValue>,
  set: Record<string, SQLCellValue>,
  database?: string
): Promise<SQLWriteResult> {
  return api<SQLWriteResult>(rowsURL(project, addon, database), {
    method: "PATCH",
    body: { schema, table, pk, set },
  });
}

export async function deleteSQLRow(
  project: string,
  addon: string,
  schema: string,
  table: string,
  pk: Record<string, SQLCellValue>,
  database?: string
): Promise<{ deleted: number }> {
  return api<{ deleted: number }>(rowsURL(project, addon, database), {
    method: "DELETE",
    body: { schema, table, pk },
  });
}

// --- Config-as-code -------------------------------------------------
//
// getProjectSpec / applyConfig don't go through the `api()` wrapper:
// that helper JSON-stringifies every non-FormData body and is built
// around JSON request/response. The /spec endpoint returns text/yaml
// and /apply takes a raw application/yaml body. Auth still rides the
// HttpOnly session cookie exactly like api() — credentials:"include",
// no Authorization header (see lib/api-client.ts).

// ConfigPlan mirrors spec.Plan on the server — the diff between a
// kuso.yaml document and the live project. WouldDelete is the advisory
// list of resources present live but absent from the YAML; the apply
// path skips deletes by default, so they surface here instead.
export interface ConfigPlan {
  servicesToCreate: string[];
  servicesToUpdate: string[];
  servicesToDelete: string[];
  addonsToCreate: string[];
  addonsToUpdate: string[];
  addonsToDelete: string[];
  cronsToCreate: string[];
  cronsToUpdate: string[];
  cronsToDelete: string[];
  environmentsToCreate: string[];
  environmentsToUpdate: string[];
  wouldDelete?: string[];
  changes?: ConfigResourceChange[];
}

// Mirrors spec.ResourceChange: the fields behind one planned update.
// notApplied is drift apply leaves alone.
export interface ConfigResourceChange {
  resource: string;
  fields: { field: string; from: string; to: string; destructive?: boolean }[];
  notApplied?: boolean;
}

// planLosesSomething: the plan deletes a resource, or changes a field in a
// way that loses data, traffic or access.
export function planLosesSomething(plan: ConfigPlan): boolean {
  return (
    plan.servicesToDelete.length + plan.addonsToDelete.length + plan.cronsToDelete.length > 0 ||
    (plan.changes ?? []).some((c) => !c.notApplied && c.fields.some((f) => f.destructive))
  );
}

const PLAN_BUCKETS = [
  "servicesToCreate",
  "servicesToUpdate",
  "servicesToDelete",
  "addonsToCreate",
  "addonsToUpdate",
  "addonsToDelete",
  "cronsToCreate",
  "cronsToUpdate",
  "cronsToDelete",
  "environmentsToCreate",
  "environmentsToUpdate",
] as const;

type WirePlan = { [K in (typeof PLAN_BUCKETS)[number]]?: string[] | null } & {
  wouldDelete?: string[] | null;
  changes?: ConfigResourceChange[] | null;
};

// normalizePlan turns the server's nil slices (serialised as null, or
// absent) into [] so callers can map over every bucket.
export function normalizePlan(raw: WirePlan | null | undefined): ConfigPlan {
  const plan = {} as ConfigPlan;
  for (const k of PLAN_BUCKETS) plan[k] = raw?.[k] ?? [];
  if (raw?.wouldDelete) plan.wouldDelete = raw.wouldDelete;
  if (raw?.changes) plan.changes = raw.changes;
  return plan;
}

// ConfigStepError mirrors spec.StepError — one failed apply step.
export interface ConfigStepError {
  resource: string;
  op: string;
  message: string;
}

// ConfigApplyResult mirrors spec.ApplyResult — the executed plan plus
// any per-step errors. Returned by a non-dry-run apply.
export interface ConfigApplyResult {
  plan: ConfigPlan;
  errors?: ConfigStepError[];
}

// getProjectSpec fetches the project's current state as a kuso.yaml
// document (text, not JSON).
export async function getProjectSpec(project: string): Promise<string> {
  const res = await fetch(
    `${env.apiBase}/api/projects/${encodeURIComponent(project)}/spec`,
    { credentials: "include" },
  );
  if (!res.ok) throw new Error((await res.text()) || `export failed: ${res.status}`);
  return res.text();
}

// applyConfig POSTs a kuso.yaml body. With dryRun the server returns
// the bare ConfigPlan; without it, a ConfigApplyResult (plan + errors).
export async function applyConfig(
  project: string,
  body: string,
  dryRun: true,
): Promise<ConfigPlan>;
export async function applyConfig(
  project: string,
  body: string,
  dryRun: false,
): Promise<ConfigApplyResult>;
export async function applyConfig(
  project: string,
  body: string,
  dryRun: boolean,
): Promise<ConfigPlan | ConfigApplyResult> {
  const res = await fetch(
    `${env.apiBase}/api/projects/${encodeURIComponent(project)}/apply${dryRun ? "?dryRun=1" : ""}`,
    {
      method: "POST",
      headers: { "Content-Type": "application/yaml" },
      body,
      credentials: "include",
    },
  );
  if (!res.ok) {
    const text = await res.text();
    let parsed: unknown = text;
    try {
      parsed = JSON.parse(text);
    } catch {
      /* a plain-text body is the message */
    }
    throw new ApiError(res.status, parsed, `apply failed: ${res.status}`);
  }
  if (dryRun) return normalizePlan((await res.json()) as WirePlan | null);
  const result = (await res.json()) as { plan?: WirePlan | null; errors?: ConfigStepError[] | null };
  return { plan: normalizePlan(result.plan), errors: result.errors ?? undefined };
}

// --- Per-project notification mute -----------------------------------
// Muting silences external channel delivery (Discord/Slack/webhook/…)
// for the project's events; the in-app bell feed keeps recording them.

export type ProjectNotificationMute = {
  muted: boolean;
  since?: string;
  by?: string;
};

export async function getProjectNotificationMute(
  project: string
): Promise<ProjectNotificationMute> {
  return api(`/api/projects/${encodeURIComponent(project)}/notifications/mute`);
}

export async function muteProjectNotifications(project: string): Promise<void> {
  return api(`/api/projects/${encodeURIComponent(project)}/notifications/mute`, {
    method: "PUT",
  });
}

export async function unmuteProjectNotifications(project: string): Promise<void> {
  return api(`/api/projects/${encodeURIComponent(project)}/notifications/mute`, {
    method: "DELETE",
  });
}

// ---- Project archive (spec + secrets tarball) ----

async function archiveError(res: Response): Promise<ApiError> {
  const text = await res.text().catch(() => "");
  let parsed: unknown = text;
  try {
    parsed = text ? JSON.parse(text) : undefined;
  } catch {
    /* plain-text error body */
  }
  return new ApiError(res.status, parsed, `${res.status} ${res.statusText}`);
}

// exportProjectArchive downloads the project's export tarball (specs +
// secret values, no addon data). Admin-only server-side.
export async function exportProjectArchive(project: string): Promise<void> {
  const res = await fetch(`${env.apiBase}/api/projects/${encodeURIComponent(project)}/export`, {
    method: "POST",
    credentials: "include",
  });
  if (!res.ok) throw await archiveError(res);
  const blob = await res.blob();
  // The archive streams; a mid-stream failure leaves a truncated gzip.
  await verifyCompleteGzip(blob);
  const filename =
    filenameFromDisposition(res.headers.get("Content-Disposition")) ?? `kuso-export-${project}.tar.gz`;
  const url = URL.createObjectURL(blob);
  const a = document.createElement("a");
  a.href = url;
  a.download = filename;
  document.body.appendChild(a);
  a.click();
  a.remove();
  URL.revokeObjectURL(url);
}

// error = refuse when the name exists; rename = suffix the name;
// overwrite = delete the existing project first.
export type ImportPolicy = "error" | "rename" | "overwrite";

export interface ImportProjectResult {
  project: string;
  services: number;
  environments: number;
  addons: number;
  secrets: number;
  warnings?: string[];
}

export async function importProjectArchive(file: Blob, policy: ImportPolicy): Promise<ImportProjectResult> {
  const res = await fetch(`${env.apiBase}/api/projects/import?policy=${encodeURIComponent(policy)}`, {
    method: "POST",
    credentials: "include",
    headers: { "Content-Type": "application/gzip" },
    body: file,
  });
  if (!res.ok) throw await archiveError(res);
  return (await res.json()) as ImportProjectResult;
}

// PreviewPassword is GET /api/projects/{p}/previews/password.
export interface PreviewPassword {
  enabled: boolean;
  username?: string;
  // "secret": a Secret somebody named by hand.
  source?: "generated" | "secret";
  secret?: string;
  previews: number;
  total: number;
}

function previewPasswordPath(project: string): string {
  return `/api/projects/${encodeURIComponent(project)}/previews/password`;
}

export async function getPreviewPassword(project: string): Promise<PreviewPassword> {
  return api<PreviewPassword>(previewPasswordPath(project));
}

export async function setPreviewPassword(
  project: string,
  body: { username?: string; password?: string },
): Promise<{ username: string; password?: string; generated: boolean }> {
  return api(previewPasswordPath(project), { method: "PUT", body });
}

export async function clearPreviewPassword(project: string): Promise<void> {
  await api(previewPasswordPath(project), { method: "DELETE" });
}
