import { api } from "@/lib/api-client";
import { binnedItem, usedByText, type BinnedItem } from "@/features/trash/api";
import type * as gen from "@/types/generated";
import type { DomainRules, KusoEnvVar, KusoEnvironment, KusoService, Narrow } from "@/types/projects";

export async function getService(project: string, service: string): Promise<KusoService> {
  return api(`/api/projects/${encodeURIComponent(project)}/services/${encodeURIComponent(service)}`);
}

// masked=true means the caller isn't allowed to read env VALUES
// (role-system v2: values are admin-only). The server returns the keys
// with values replaced by a sentinel; the editor must render read-only
// so a non-admin can't accidentally save the sentinel back over real
// values.
// reveal=true asks the server to resolve EVERY value to its real
// plaintext — managed <service>-secrets values AND addon/shared
// secretKeyRefs. Admin-only (secrets:read): a non-admin passing
// reveal still gets masked values, and `revealed` comes back false.
// The editor uses this to power the per-row eye on secret-backed rows,
// whose values are otherwise absent from the default (non-reveal) read.
export async function getServiceEnv(
  project: string,
  service: string,
  reveal = false,
): Promise<{ envVars: KusoEnvVar[]; masked?: boolean; revealed?: boolean }> {
  const qs = reveal ? "?reveal=true" : "";
  return api(
    `/api/projects/${encodeURIComponent(project)}/services/${encodeURIComponent(service)}/env${qs}`,
  );
}

// The service's whole list as one environment reads it: addon keys and refs
// resolve to that environment's addons, never production's.
export async function getServiceEnvFor(
  project: string,
  service: string,
  env: string,
  reveal: boolean,
): Promise<{ envVars: KusoEnvVar[]; masked?: boolean; revealed?: boolean }> {
  return api(
    `/api/projects/${encodeURIComponent(project)}/services/${encodeURIComponent(service)}/env?env=${encodeURIComponent(env)}&view=effective${reveal ? "&reveal=true" : ""}`,
  );
}

// One environment's own overrides (what `kuso env set --env` writes), not
// the merged effective set. Values are resolved for callers with
// secrets:read and masked for everyone else, like the service-level read.
export async function getServiceEnvOverrides(
  project: string,
  service: string,
  env: string,
): Promise<{ envVars: KusoEnvVar[]; masked?: boolean }> {
  const res = await api<{ envVars?: KusoEnvVar[] | null; masked?: boolean }>(
    `/api/projects/${encodeURIComponent(project)}/services/${encodeURIComponent(service)}/env?env=${encodeURIComponent(env)}&reveal=true`,
  );
  // For an env group's copy the server returns the copy's whole list (what
  // `kuso env list --env` shows); only the envOnly entries are overrides.
  return { masked: res.masked, envVars: (res.envVars ?? []).filter((v) => v.envOnly) };
}

export async function setServiceEnv(
  project: string,
  service: string,
  envVars: KusoEnvVar[]
): Promise<void> {
  // allowPending=true lets the user save a `${{ addon.KEY }}` ref
  // before the addon's connection Secret has been created. The pod
  // sits in CreateContainerConfigError until the secret materialises,
  // and the deployments tab shows it as "addon pending" instead of a
  // hard error on save. Mirrors how Vercel/Heroku let you wire env
  // vars to integrations that aren't fully provisioned yet.
  return api(
    `/api/projects/${encodeURIComponent(project)}/services/${encodeURIComponent(service)}/env`,
    { method: "POST", body: { envVars, allowPending: true } }
  );
}

// setServiceEnvValue is the "one secret primitive" write: the user types
// a value and the SERVER decides how to store it — a ${{ ref }} becomes a
// secretKeyRef (addon/shared wiring), a build-relevant name stays a CR
// literal so the build can resolve it, and everything else lands in the
// managed <service>-secrets Secret (off the CR). The editor no longer
// distinguishes "plain vs secret vs ref"; it hands the typed value here
// and lets `auto:true` route it. An empty string is a valid write.
export async function setServiceEnvValue(
  project: string,
  service: string,
  name: string,
  value: string,
): Promise<void> {
  return api(
    `/api/projects/${encodeURIComponent(project)}/services/${encodeURIComponent(service)}/env-vars/${encodeURIComponent(name)}`,
    { method: "PUT", body: { value, auto: true, force: true } },
  );
}

// unsetServiceEnvVar removes a single env var by name via the per-key
// DELETE endpoint. Handles every storage form — a CR literal, an opaque
// secretKeyRef, or a managed <service>-secrets value with no spec.envVars
// entry — so the editor can delete a row whatever the server chose to
// store it as. 404 (ErrNotFound) when the name exists nowhere.
export async function unsetServiceEnvVar(
  project: string,
  service: string,
  name: string,
): Promise<void> {
  return api(
    `/api/projects/${encodeURIComponent(project)}/services/${encodeURIComponent(service)}/env-vars/${encodeURIComponent(name)}`,
    { method: "DELETE" },
  );
}

const envScopedVarPath = (project: string, service: string, env: string, name: string) =>
  `/api/projects/${encodeURIComponent(project)}/services/${encodeURIComponent(service)}/envs/${encodeURIComponent(env)}/env-vars/${encodeURIComponent(name)}`;

// setEnvScopedVar sets a variable for one environment only; it wins over
// the service-level value there. ${{ }} references resolve against that
// environment.
export async function setEnvScopedVar(project: string, service: string, env: string, name: string, value: string): Promise<void> {
  return api(envScopedVarPath(project, service, env, name), { method: "PUT", body: { value } });
}

export async function unsetEnvScopedVar(project: string, service: string, env: string, name: string): Promise<void> {
  return api(envScopedVarPath(project, service, env, name), { method: "DELETE" });
}

export interface DetectedEnv {
  // Names surfaced by the build-time env-detect init container
  // (.env.example + source grep). Empty until the next build runs.
  names: string[];
  // RFC3339 of the build that produced `names`. Empty when no
  // detection has been emitted yet (older build pod, never built).
  detectedAt?: string;
  // Runtime crash hints from the log shipper's missing-env regex
  // matcher. Each entry pins the var name + the log line that
  // triggered the match. Newest first.
  hints?: { project: string; service: string; name: string; lastLine: string; lastSeen: string }[];
}

export async function getDetectedEnv(project: string, service: string): Promise<DetectedEnv> {
  return api(
    `/api/projects/${encodeURIComponent(project)}/services/${encodeURIComponent(service)}/env/detected`,
  );
}

// DriftReport mirrors projects.DriftReport on the server. All three
// arrays empty + rolloutPending=false means the running pods match
// the saved spec.
export interface DriftReport {
  // Service spec ↔ env CR: propagated fields out of sync. Should
  // always be empty in steady state.
  specPending: string[];
  // helm-operator hasn't observed the latest env CR generation yet
  // (brief window after a save).
  rolloutPending: boolean;
  // Env CR ↔ live Deployment pod template. Non-empty means the
  // user's edit reached the spec but kube hasn't rolled the new
  // pods yet — common after an env-var edit while a CrashLoop or
  // image-pull failure blocks the rollout. This is the surface
  // users actually feel.
  podsStale: string[];
  // RFC3339 timestamp of the youngest non-terminating pod. Used by
  // the editor to render a "Saved & rolled out Ns ago" banner that
  // survives a page refresh — without this, post-save feedback was
  // purely client-side state that was wiped on refresh.
  lastRolloutAt?: string;
  // RFC3339 timestamp of the last kuso-server spec write to the env CR.
  // Pairs with lastRolloutAt to render a single "Saved Ns ago — pod
  // started Ms after save" line in the env editor (replaces the
  // 3-state chip that used to flicker).
  lastSpecMutation?: string;
  envName?: string;
  // helm-operator's last release error (chart render failure, image
  // pull failure, helm release stuck in pending-upgrade, etc).
  // Empty when the last reconcile succeeded. Surface this in the
  // service overlay near the rolloutPending chip so users don't have
  // to kubectl-spelunk the operator pod logs to find out why their
  // edit didn't take.
  helmError?: string;
  // helm-operator phase: Deployed | Failed | Pending. The UI badges
  // anything other than Deployed.
  helmReleasePhase?: string;
}

export async function getDrift(project: string, service: string, env: string): Promise<DriftReport> {
  return api(
    `/api/projects/${encodeURIComponent(project)}/services/${encodeURIComponent(service)}/drift?env=${encodeURIComponent(env)}`,
  );
}

export interface BuildSummary {
  id: string;
  serviceName: string;
  branch?: string;
  // commitSha is set only when the build's ref is a real commit. A
  // synthetic "<branch>-<nonce>" ref (manual build, no GitHub branch
  // resolution) arrives in `ref` with commitSha omitted.
  commitSha?: string;
  ref?: string;
  commitMessage?: string;
  imageTag?: string;
  // status ∈ queued | pending | running | succeeded | failed | cancelled
  status: string;
  // queuePosition is the build's 1-based place in the cluster-wide
  // build queue; only present while status=queued. The badge renders
  // it as "QUEUED #N". Absent = not queued or position unknown.
  queuePosition?: number;
  // promoteHold: the atomic same-repo promotion gate's reason — the
  // build's Job succeeded but the image won't roll until every
  // same-repo sibling build of this commit is green. Present only
  // while held.
  promoteHold?: string;
  // liveEnvs names the env groups currently running this build.
  liveEnvs?: string[];
  // live: the build the env actually runs when it differs from this
  // (latest) one, e.g. after a rollback.
  live?: { id: string; branch?: string; commitSha?: string; ref?: string; rolledBack?: boolean };
  startedAt?: string;
  finishedAt?: string;
  // Trigger context: who/what kicked off the build. Surfaces in the
  // deployments tab so users can answer "who broke prod" without git
  // archaeology. source ∈ user | webhook | api | system.
  triggeredBy?: string;
  triggeredByUser?: string;
  // errorMessage is the extracted failure cause for status=failed
  // builds. Server-side archiveLogs scans the build's tail logs +
  // the kubelet's terminated reason and stamps the hit. The UI
  // renders it as a sticky red banner above the log viewer.
  errorMessage?: string;
  // failureClass is the structured classification of a failed build:
  // which phase/tab it failed in, a one-line summary, an optional
  // pointer to the offending log line, and (when known) a remediation
  // with a copy-pasteable fix. Surfaces in the BuildErrorBanner above
  // the log viewer. Absent on non-failed builds.
  failureClass?: BuildFailureClass;
  // stalled: why an in-flight build's pod hasn't started a minute in
  // (no node fits, the builder image can't be pulled, …). Servers that
  // predate it never send it.
  stalled?: BuildStall;
}

export interface BuildStall {
  // image_pull | unschedulable | config_error | no_pod | starting
  kind: string;
  summary: string;
  // The scheduler's / kubelet's raw text.
  detail?: string;
  since: string;
}

export interface BuildFailureRemediation {
  title: string;
  detail: string;
  // fix is a copy-pasteable snippet (shell command, Dockerfile line,
  // config patch). fixLang hints the syntax-highlight / label.
  fix?: string;
  fixLang?: string;
  // docsAnchor links to the relevant docs section, when one exists.
  docsAnchor?: string;
}

export interface BuildFailureClass {
  // kind is the machine code for the failure class (e.g.
  // "dockerfile-not-found", "npm-install-failed", "oom").
  kind: string;
  // tab is the UI surface the failure maps to (build / runtime / …).
  tab: string;
  summary: string;
  // lineHint / lineNum point into the build log at the offending line.
  lineHint?: string;
  lineNum?: number;
  remediation?: BuildFailureRemediation;
}

export async function listBuilds(project: string, service: string): Promise<BuildSummary[]> {
  return api(`/api/projects/${encodeURIComponent(project)}/services/${encodeURIComponent(service)}/builds`);
}

// ErrorGroup is one fingerprint-grouped error from /api/projects/.../errors.
// firstSeen / lastSeen / count drive the row layout; sampleLine is the
// raw line shown in the drill-down.
export interface ErrorGroup {
  fingerprint: string;
  message: string;
  count: number;
  firstSeen: string;
  lastSeen: string;
  sampleLine: string;
  sampleEnv?: string;
  samplePod?: string;
  // Set when someone resolved the group and it has recurred since.
  resolvedAt?: string;
}

// listErrors fetches the current error groups for a service. `since`
// accepts Go duration units plus `d`/`w` ("24h", "7d"); the server
// caps it at 30d and 400s on anything it cannot parse. `env` scopes the
// groups to one env group (e.g. "staging").
export async function listErrors(
  project: string,
  service: string,
  since = "24h",
  env?: string,
): Promise<ErrorGroup[]> {
  const envQS = env ? `&env=${encodeURIComponent(env)}` : "";
  return api(
    `/api/projects/${encodeURIComponent(project)}/services/${encodeURIComponent(service)}/errors?since=${encodeURIComponent(since)}${envQS}`,
  );
}

// ProjectErrorSummary is GET /api/projects/{p}/errors/summary: per-service
// error counts keyed by short service name. Services with no errors in
// the window are absent.
export interface ProjectErrorSummary {
  since: string;
  services: Record<string, { occurrences: number; groups: number; lastSeen: string }>;
}

export async function getProjectErrorSummary(project: string, since = "24h"): Promise<ProjectErrorSummary> {
  return api(`/api/projects/${encodeURIComponent(project)}/errors/summary?since=${encodeURIComponent(since)}`);
}

// FleetErrorSummary is GET /api/errors/summary: the summary of every
// project the caller can see. `failed` projects could not be read: they
// are absent from `projects`, and not free of errors.
export interface FleetErrorSummary {
  since: string;
  projects: Record<string, ProjectErrorSummary["services"]>;
  failed: string[];
}

export async function getFleetErrorSummary(since = "24h"): Promise<FleetErrorSummary> {
  return api(`/api/errors/summary?since=${encodeURIComponent(since)}`);
}

// cancelBuild stops an in-flight build. 204 on success; 400 if the
// build is already in a terminal phase (succeeded/failed/cancelled);
// 404 for an unknown build id.
export async function cancelBuild(
  project: string,
  service: string,
  buildId: string,
): Promise<void> {
  await api(
    `/api/projects/${encodeURIComponent(project)}/services/${encodeURIComponent(service)}/builds/${encodeURIComponent(buildId)}/cancel`,
    { method: "POST" },
  );
}

// existing=true: the trigger coalesced into an in-flight build for the
// same service+branch rather than starting a new one.
export type TriggerBuildResult = BuildSummary & { existing?: boolean };

export async function triggerBuild(
  project: string,
  service: string,
  body: { branch?: string; ref?: string } = {}
): Promise<TriggerBuildResult> {
  return api(
    `/api/projects/${encodeURIComponent(project)}/services/${encodeURIComponent(service)}/builds`,
    { method: "POST", body }
  );
}

// wakeService scales a sleeping env up now. `env` (an env-group name or
// the env CR name) picks a non-production env; omitted means production.
export async function wakeService(project: string, service: string, env?: string): Promise<void> {
  const envQS = env ? `?env=${encodeURIComponent(env)}` : "";
  return api(
    `/api/projects/${encodeURIComponent(project)}/services/${encodeURIComponent(service)}/wake${envQS}`,
    { method: "POST" }
  );
}

// stopService is a hard stop: scales the service to 0 replicas with
// wake-on-traffic disabled (visitors get a 503 until start). Sets
// spec.stopped=true server-side. 202 on accept.
export async function stopService(project: string, service: string): Promise<void> {
  return api(
    `/api/projects/${encodeURIComponent(project)}/services/${encodeURIComponent(service)}/stop`,
    { method: "POST" }
  );
}

// startService clears a prior hard stop (spec.stopped=false), letting
// the service scale back up. 202 on accept.
export async function startService(project: string, service: string): Promise<void> {
  return api(
    `/api/projects/${encodeURIComponent(project)}/services/${encodeURIComponent(service)}/start`,
    { method: "POST" }
  );
}

// restartService rolls the env's pods in place (same image, fresh
// pods) so they pick up config that changed without a rollout.
export async function restartService(
  project: string,
  service: string,
  env: string,
): Promise<{ restartedAt: string }> {
  return api(
    `/api/projects/${encodeURIComponent(project)}/services/${encodeURIComponent(service)}/restart`,
    { method: "POST", body: { env } }
  );
}

export interface DeletedService {
  // The recycle-bin entry, or null when deleted for good.
  binned: BinnedItem | null;
  // Who still references the service's address; "" when nobody.
  usedBy: string;
}

// The server answers 409 when environment groups hold copies of the service,
// unless withEnvironments says the user agreed to delete those too.
export async function deleteService(
  project: string,
  service: string,
  { withEnvironments = false }: { withEnvironments?: boolean } = {},
): Promise<DeletedService> {
  const res = await api<unknown>(
    `/api/projects/${encodeURIComponent(project)}/services/${encodeURIComponent(service)}${withEnvironments ? "?withEnvironments=true" : ""}`,
    { method: "DELETE" }
  );
  return { binned: binnedItem(res), usedBy: usedByText(res) };
}

// renameService is clone-then-delete on the server side. The new
// service comes up first, the old comes down second; expect a
// brief 503 window on the live URL during the swap.
export async function renameService(
  project: string,
  service: string,
  newName: string
): Promise<KusoService> {
  return api(
    `/api/projects/${encodeURIComponent(project)}/services/${encodeURIComponent(service)}/rename`,
    { method: "POST", body: { newName } }
  );
}

// An absent field is left unchanged. The clear/reset conventions of each
// block are on the Go types.
export type PatchServiceBody = Narrow<
  gen.PatchServiceRequest,
  {
    // tag defaults to "latest"; pullSecret "" clears, absent keeps. Setting
    // image is also how an image service redeploys.
    image?: Narrow<gen.ServiceImageSpec, { repository: string }>;
    domains?: Narrow<gen.ServiceDomain, { host: string }>[];
    sleep?: Narrow<gen.PatchSleepRequest, { nonProduction?: "on" | "off" }>;
    repo?: PatchRepoBody;
    previews?: Partial<gen.PatchPreviewsRequest>;
  }
>;

export type HealthcheckBody = gen.KusoHealthcheck;

// token is write-only: never returned, so never pre-filled, and an empty one
// keeps the stored token.
export type PatchRepoBody = Narrow<gen.PatchRepoRequest, { url: string; provider?: "github" | "gitlab" }>;

// clear drops the override; an empty object means "schedule anywhere".
export type PlacementPatch = gen.PatchPlacementRequest;

// Without backup the saved setting stays; enabled:false turns it off.
export type VolumePatch = gen.VolumePatch;

export async function patchService(
  project: string,
  service: string,
  body: PatchServiceBody,
  // Deploys an image the registry says it doesn't have.
  opts: { skipImageCheck?: boolean } = {},
): Promise<KusoService> {
  return api(
    `/api/projects/${encodeURIComponent(project)}/services/${encodeURIComponent(service)}${opts.skipImageCheck ? "?skipImageCheck=true" : ""}`,
    { method: "PATCH", body }
  );
}

export async function listAddonSecretKeys(project: string, addon: string): Promise<{ keys: string[] }> {
  return api(`/api/projects/${encodeURIComponent(project)}/addons/${encodeURIComponent(addon)}/secret-keys`);
}

// ---- Crons ----

export interface KusoCron {
  metadata: { name: string; namespace?: string; creationTimestamp?: string };
  spec: gen.KusoCronSpec;
  status?: CronStatus;
}

// CronRun is one Job the cron started (handlers.JobRun).
export interface CronRun {
  name: string;
  trigger?: string; // schedule | manual
  phase: string; // Running | Succeeded | Failed
  startedAt?: string;
  finishedAt?: string;
  message?: string;
  exitCode?: number;
}

export interface CronStatus {
  lastScheduleTime?: string;
  lastSuccessfulTime?: string;
  active?: number;
  lastRun?: CronRun;
}

// cronPath is the API path of a cron: service crons live under their
// service, http and command crons under the project.
export function cronPath(
  project: string,
  cron: { metadata: { name: string }; spec: { kind?: string; service?: string } },
): string {
  const base = `/api/projects/${encodeURIComponent(project)}`;
  const short = (fqn: string) => (fqn.startsWith(`${project}-`) ? fqn.slice(project.length + 1) : fqn);
  if (!cron.spec.service || (cron.spec.kind ?? "service") !== "service") {
    return `${base}/crons/${encodeURIComponent(short(cron.metadata.name))}`;
  }
  const svc = short(cron.spec.service);
  const name = short(cron.metadata.name);
  const tail = name.startsWith(`${svc}-`) ? name.slice(svc.length + 1) : name;
  return `${base}/services/${encodeURIComponent(svc)}/crons/${encodeURIComponent(tail)}`;
}

export async function listCronRuns(path: string): Promise<CronRun[]> {
  return (await api<{ runs: CronRun[] | null }>(`${path}/runs`)).runs ?? [];
}

export async function runCronNow(path: string): Promise<CronRun> {
  return api(`${path}/run`, { method: "POST" });
}

export async function getCronRunLogs(path: string, run: string): Promise<{ run: CronRun; lines: string[] | null }> {
  return api(`${path}/runs/${encodeURIComponent(run)}/logs`);
}

export type CreateCronBody = Narrow<
  gen.CreateCronRequest,
  { command: string[]; concurrencyPolicy?: "Allow" | "Forbid" | "Replace" }
>;

export async function listServiceCrons(project: string, service: string): Promise<KusoCron[]> {
  return api(
    `/api/projects/${encodeURIComponent(project)}/services/${encodeURIComponent(service)}/crons`
  );
}

export async function addCron(project: string, service: string, body: CreateCronBody): Promise<KusoCron> {
  return api(
    `/api/projects/${encodeURIComponent(project)}/services/${encodeURIComponent(service)}/crons`,
    { method: "POST", body }
  );
}

export async function deleteCron(project: string, service: string, name: string): Promise<void> {
  return api(
    `/api/projects/${encodeURIComponent(project)}/services/${encodeURIComponent(service)}/crons/${encodeURIComponent(name)}`,
    { method: "DELETE" }
  );
}

export async function syncCron(project: string, service: string, name: string): Promise<KusoCron> {
  return api(
    `/api/projects/${encodeURIComponent(project)}/services/${encodeURIComponent(service)}/crons/${encodeURIComponent(name)}/sync`,
    { method: "POST" }
  );
}

// CronSource is the repo file a service cron's command runs, read at
// the commit its image was built from.
export interface CronSource {
  available: boolean;
  reason?: string;
  path?: string;
  commit?: string;
  content?: string;
  truncated?: boolean;
  htmlUrl?: string;
}

export async function getCronSource(project: string, service: string, name: string): Promise<CronSource> {
  return api(
    `/api/projects/${encodeURIComponent(project)}/services/${encodeURIComponent(service)}/crons/${encodeURIComponent(name)}/source`
  );
}

export async function rollbackBuild(
  project: string,
  service: string,
  build: string,
  env?: string,
): Promise<unknown> {
  // Scope rollback to the active env. Defaults to production server-
  // side when omitted; the overlay's caller passes the env-switcher
  // value so rolling back a staging deployment doesn't accidentally
  // re-point production at the staging image.
  const qs = env ? `?env=${encodeURIComponent(env)}` : "";
  return api(
    `/api/projects/${encodeURIComponent(project)}/services/${encodeURIComponent(service)}/builds/${encodeURIComponent(build)}/rollback${qs}`,
    { method: "POST" }
  );
}

// ---- Log search ----

export interface LogLine {
  id: number;
  ts: string;
  pod: string;
  project: string;
  service: string;
  env: string;
  line: string;
}

export interface LogSearchResponse {
  project: string;
  service: string;
  q: string;
  lines: LogLine[];
  // Cursor for the next (older) page. Absent once the archive is
  // exhausted, which is how the reader knows to stop paging.
  nextBeforeId?: number;
}

// KusoRun — one-shot task pod bound to a service's most-recent
// succeeded build image. Surfaced in the Runs tab.
//
// The server returns the full KusoRun CR (metadata + spec). We type
// just the fields the UI renders + the run-phase annotation the
// poller stamps; the rest passes through unobserved so a server
// schema bump doesn't break the client.
export interface KusoRun {
  metadata: {
    name: string;
    namespace: string;
    creationTimestamp?: string;
    annotations?: Record<string, string>;
  };
  spec: {
    project: string;
    service: string;          // CR-name shape: <project>-<service>
    command: string[];
    env?: { name: string; value: string }[];
    timeoutSeconds?: number;
    triggeredBy?: string;     // "user" | "api" | "system"
    triggeredByUser?: string;
    done?: boolean;
    image?: { repository: string; tag: string; pullPolicy?: string };
    resources?: { requests?: Record<string, string>; limits?: Record<string, string> };
  };
}

// runPhase plucks the phase annotation, defaulting to "pending" so
// fresh CRs render with the right badge before the poller fires.
export function runPhase(r: KusoRun): string {
  return r.metadata.annotations?.["kuso.sislelabs.com/run-phase"] ?? "pending";
}

// runMessage returns the failure reason the poller stamps on
// terminal failure. Empty otherwise.
export function runMessage(r: KusoRun): string {
  return r.metadata.annotations?.["kuso.sislelabs.com/run-message"] ?? "";
}

// runCompletedAt returns the RFC3339 completion time the poller
// stamps. Empty for in-flight runs.
export function runCompletedAt(r: KusoRun): string {
  return r.metadata.annotations?.["kuso.sislelabs.com/run-completed-at"] ?? "";
}

export interface CreateRunRequest {
  command: string[];
  env?: { name: string; value: string }[];
  timeoutSeconds?: number;
  // k8s ResourceRequirements for the run container; absent = chart default.
  resources?: { requests?: Record<string, string>; limits?: Record<string, string> };
  // Run in an environment that shares an addon with production anyway.
  allowProductionData?: boolean;
}

const runsPath = (project: string, service: string, env: string) =>
  `/api/projects/${encodeURIComponent(project)}/services/${encodeURIComponent(service)}/envs/${encodeURIComponent(env)}/runs`;

export async function listRuns(project: string, service: string, env: string): Promise<KusoRun[]> {
  return api(runsPath(project, service, env));
}

export async function createRun(
  project: string,
  service: string,
  env: string,
  body: CreateRunRequest,
): Promise<KusoRun> {
  return api(runsPath(project, service, env), { method: "POST", body });
}

// cancelRun stamps phase=cancelled and tears down the underlying
// Job. 204 on success; 400 if already terminal; 404 for unknown name.
export async function cancelRun(project: string, run: string): Promise<void> {
  await api(
    `/api/projects/${encodeURIComponent(project)}/runs/${encodeURIComponent(run)}/cancel`,
    { method: "POST" },
  );
}

export async function getRun(project: string, run: string): Promise<KusoRun> {
  return api(`/api/projects/${encodeURIComponent(project)}/runs/${encodeURIComponent(run)}`);
}

// deleteRun removes a finished run (and its Job/logs). The server
// refuses in-flight runs: cancel first.
export async function deleteRun(project: string, run: string): Promise<void> {
  await api(`/api/projects/${encodeURIComponent(project)}/runs/${encodeURIComponent(run)}`, {
    method: "DELETE",
  });
}

// ---- Storage classes (admin-only; raw k8s StorageClass items) ----

export interface StorageClassItem {
  metadata: { name: string; annotations?: Record<string, string> };
  provisioner?: string;
}

export interface StorageClassOption {
  name: string;
  isDefault: boolean;
}

export function storageClassOptions(items: StorageClassItem[] | null | undefined): StorageClassOption[] {
  return (items ?? [])
    .map((sc) => ({
      name: sc.metadata.name,
      isDefault: sc.metadata.annotations?.["storageclass.kubernetes.io/is-default-class"] === "true",
    }))
    .sort((a, b) => Number(b.isDefault) - Number(a.isDefault) || a.name.localeCompare(b.name));
}

export async function listStorageClasses(): Promise<StorageClassOption[]> {
  return storageClassOptions(await api<StorageClassItem[] | null>("/api/kubernetes/storageclasses"));
}

// ---- Per-env domains (single host; wildcard hosts need tlsSecret) ----

function envDomainsPath(project: string, service: string, env: string): string {
  return `/api/projects/${encodeURIComponent(project)}/services/${encodeURIComponent(service)}/envs/${encodeURIComponent(env)}/domains`;
}

// replace: true sets the host's rules to exactly the ones given, clearing
// the rest; without it only given rules change anything.
export type EnvDomainBody = { host: string; tlsSecret?: string; replace?: boolean } & DomainRules;

export async function addEnvDomain(
  project: string,
  service: string,
  env: string,
  body: EnvDomainBody,
): Promise<KusoEnvironment> {
  return api(envDomainsPath(project, service, env), { method: "POST", body });
}

export async function removeEnvDomain(
  project: string,
  service: string,
  env: string,
  host: string,
): Promise<KusoEnvironment> {
  return api(`${envDomainsPath(project, service, env)}/${encodeURIComponent(host)}`, { method: "DELETE" });
}

// ---- Per-env access: ingress password + maintenance mode ----

export interface EnvAccess {
  password: { enabled: boolean; username?: string; source?: "environment" | "project" };
  maintenance: EnvMaintenance;
  // Absent on servers older than the allowlist.
  ipAllowList?: EnvIPAllowList;
}

export interface EnvIPAllowList {
  enabled: boolean;
  ranges?: string[];
  behindProxy?: boolean;
  // The ingress carries the rule.
  applied?: boolean;
  // Why a mode can't be used on this instance; absent when it can.
  directReason?: string;
  proxyReason?: string;
}

export interface EnvMaintenance {
  enabled: boolean;
  message?: string;
  retryAfterSeconds?: number;
}

export interface EnvPasswordResult {
  username: string;
  // Only when the server generated it; never readable again.
  password?: string;
  generated: boolean;
}

function envPath(project: string, service: string, env: string, leaf: string): string {
  return `/api/projects/${encodeURIComponent(project)}/services/${encodeURIComponent(service)}/envs/${encodeURIComponent(env)}/${leaf}`;
}

export async function getEnvAccess(project: string, service: string, env: string): Promise<EnvAccess> {
  return api(envPath(project, service, env, "access"));
}

export async function setEnvPassword(
  project: string,
  service: string,
  env: string,
  body: { username?: string; password?: string },
): Promise<EnvPasswordResult> {
  return api(envPath(project, service, env, "password"), { method: "PUT", body });
}

export async function clearEnvPassword(project: string, service: string, env: string): Promise<void> {
  await api(envPath(project, service, env, "password"), { method: "DELETE" });
}

export async function setEnvIPAllowList(
  project: string,
  service: string,
  env: string,
  body: { ranges: string[]; behindProxy: boolean },
): Promise<EnvIPAllowList> {
  return api(envPath(project, service, env, "ip-allowlist"), { method: "PUT", body });
}

export async function clearEnvIPAllowList(project: string, service: string, env: string): Promise<void> {
  await api(envPath(project, service, env, "ip-allowlist"), { method: "DELETE" });
}

export async function setEnvMaintenance(
  project: string,
  service: string,
  env: string,
  body: EnvMaintenance,
): Promise<EnvMaintenance> {
  return api(envPath(project, service, env, "maintenance"), { method: "PUT", body });
}

// Mirrors projects.DeployImageResult (server-go).
export interface DeployImageResult {
  service: string;
  environment: string;
  image: string;
  digest?: string;
  build?: string;
  // The image waits for the environment's release hook.
  pending?: boolean;
  unchanged?: boolean;
  scanPending?: boolean;
}

export async function deployEnvImage(
  project: string,
  service: string,
  env: string,
  body: { tag: string; repository?: string; skipImageCheck?: boolean },
): Promise<DeployImageResult> {
  return api(envPath(project, service, env, "image"), { method: "PUT", body });
}

export async function promoteImage(project: string, service: string, body: { from: string; to?: string; force?: boolean }): Promise<DeployImageResult> {
  return api(`/api/projects/${encodeURIComponent(project)}/services/${encodeURIComponent(service)}/promote`, { method: "POST", body });
}

// RepoBranches is GET .../branches: the service repo's branches, listed
// with the credentials its builds clone with.
export interface RepoBranches {
  defaultBranch: string;
  branches: string[];
  truncated?: boolean;
}

export async function listServiceBranches(project: string, service: string): Promise<RepoBranches> {
  return api(`/api/projects/${encodeURIComponent(project)}/services/${encodeURIComponent(service)}/branches`);
}
