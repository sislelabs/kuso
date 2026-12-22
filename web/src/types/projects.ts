// Project / service / env / addon wire shapes. Each one mirrors the
// kube.KusoX struct from server-go/internal/kube/types.go.

export interface KusoMeta {
  name: string;
  namespace?: string;
  uid?: string;
  creationTimestamp?: string;
  // Set while a deleted object's resources are being torn down.
  deletionTimestamp?: string;
  labels?: Record<string, string>;
  annotations?: Record<string, string>;
}

export interface KusoRepoRef {
  url?: string;
  defaultBranch?: string;
  path?: string;
}

export interface KusoProjectSpec {
  description?: string;
  baseDomain?: string;
  namespace?: string;
  defaultRepo?: KusoRepoRef;
  github?: { installationId?: number };
  // previews.baseDomain: host suffix for preview envs (<svc>-pr-N.<domain>).
  previews?: {
    enabled?: boolean;
    ttlDays?: number;
    baseDomain?: string;
    // PR target branch → the env a preview copies (never production).
    triggers?: { branch: string; baseEnv: string }[];
    skipDrafts?: boolean;
    requireLabel?: string;
    // A push to a branch matching pattern gets its own preview env.
    branchEnvs?: { pattern: string; ttl?: string; max?: number };
    // Days without a push before a preview is removed; absent = 7, 0 = never.
    reclaimAfterDays?: number;
  };
  // alwaysOn=true overrides every per-service sleep config so all
  // services in this project run with scale-to-zero disabled.
  alwaysOn?: boolean;
  // incidentMonitoring=true opts the project into the incident-response
  // agent (it only investigates opted-in projects).
  incidentMonitoring?: boolean;
  // uptime.disabled=true opts the whole project out of the once-a-minute
  // uptime checks. Absent = checked (the default).
  uptime?: { disabled?: boolean };
  // Project default for its services' ingress limits (per ingress
  // replica). -1 = no limit; absent = platform default.
  requestLimits?: { maxConcurrent?: number; ratePerSecond?: number; burst?: number };
}

export interface KusoProject {
  metadata: KusoMeta;
  spec: KusoProjectSpec;
  status?: Record<string, unknown>;
}

export interface KusoServiceSpec {
  project: string;
  // Free-form display label shown in the canvas + overlay header.
  // Empty string falls back to the URL slug (the short name). Edit
  // via PATCH /api/projects/.../services/.../{displayName}; renaming
  // the slug is a separate destructive flow.
  displayName?: string;
  repo?: KusoRepoRef;
  // Mirrors the server's supported runtimes (services_ops.go
  // validateRuntime): the four build strategies plus "worker" (no
  // HTTP surface, reuses a sibling's image via fromService) and
  // "image" (pre-built OCI image, bypasses the build pipeline).
  runtime?: "dockerfile" | "nixpacks" | "buildpacks" | "static" | "worker" | "image";
  // dockerfile overrides the Dockerfile filename for runtime=dockerfile
  // (relative to repo.path). Empty = "Dockerfile".
  dockerfile?: string;
  // watchPaths: repo-root globs gating push-triggered builds. Empty =
  // server default: every push builds the service.
  watchPaths?: string[];
  // image is the registry pointer for runtime=image services. The env
  // chart pulls it directly — no build. Editing tag+saving is how an
  // image service redeploys (there is no build endpoint for these).
  image?: { repository?: string; tag?: string; pullSecret?: string };
  // fromService names the sibling service (short name, e.g. "web")
  // whose built image a runtime=worker service reuses. Required by
  // the server for runtime=worker, rejected for every other runtime.
  fromService?: string;
  // command overrides the container argv (workers run the sibling's
  // image with this command instead of its default ENTRYPOINT).
  command?: string[];
  port?: number;
  domains?: ({ host?: string; tls?: boolean; tlsSecret?: string } & DomainRules)[];
  envVars?: KusoEnvVar[];
  scale?: {
    min?: number;
    max?: number;
    targetCPU?: number;
    // HPA speed overrides; absent = chart defaults (120s / +1 pod / 300s).
    scaleUpStabilizationSeconds?: number;
    scaleUpPods?: number;
    scaleUpPercent?: number;
    scaleDownStabilizationSeconds?: number;
  };
  // Pod CPU/memory requests+limits (k8s ResourceRequirements shape).
  resources?: {
    requests?: { cpu?: string; memory?: string };
    limits?: { cpu?: string; memory?: string };
  };
  // enabled governs the production env; nonProduction ("on" default |
  // "off") governs every other env, which sleeps by default.
  sleep?: {
    enabled?: boolean;
    afterMinutes?: number;
    nonProduction?: "on" | "off";
    serveStale?: boolean;
    wakeOn?: { excludePaths?: string[] };
  };
  // stopped=true is a hard stop: the service is scaled to 0 replicas
  // with wake-on-traffic disabled (distinct from sleep, which wakes
  // on the next request). Visitors get a 503 until it's started again.
  // Toggled via POST .../stop and .../start.
  stopped?: boolean;
  static?: {
    builderImage?: string;
    runtimeImage?: string;
    buildCmd?: string;
    outputDir?: string;
  };
  buildpacks?: { builderImage?: string; lifecycleImage?: string };
  volumes?: KusoVolume[];
  placement?: { labels?: Record<string, string>; nodes?: string[] };
  // SecurityContext is the opt-in escape hatch for images that self-drop
  // root at runtime (setpriv/gosu/su-exec). Undefined = kuso's default
  // hardened context (drop ALL capabilities, allowPrivilegeEscalation
  // false). Mirrors kube.KusoSecurityContext.
  securityContext?: {
    capabilities?: { add?: string[] };
    allowPrivilegeEscalation?: boolean;
    // false = pods run in a Kubernetes user namespace; unset = none.
    hostUsers?: boolean;
  };
  // release is a pre-deploy hook: a one-off Job that runs the given
  // command (with the new image + service env) BEFORE a rollout is
  // promoted. Non-zero exit fails the deploy and keeps the old
  // version serving. Undefined/absent = no hook.
  // rehearse: production deploys wait for a passing run of the hook on a
  // throwaway copy of the database.
  release?: { command?: string[]; timeoutSeconds?: number; rehearse?: boolean };
  // waitForCI holds push/PR builds until the commit's GitHub checks pass.
  waitForCI?: boolean;
  // autoDeployPaused stops GitHub pushes from building this service.
  autoDeployPaused?: boolean;
  // uptime: per-service opt-out and request path for the uptime check.
  // No path = the health check path, or "/".
  uptime?: { disabled?: boolean; path?: string };
  // verify: the deploy check. window is how long a new version is watched
  // ("2m" when unset); guard goes back on a regression; checks are GETs
  // the new version must answer as expected.
  verify?: { window?: string; guard?: boolean; checks?: VerifyCheck[] };
  // Ingress limits for this service; unset fields use the project's.
  requestLimits?: { maxConcurrent?: number; ratePerSecond?: number; burst?: number };
  // Remaining kube.KusoServiceSpec fields, so callers stop casting.
  internal?: boolean;
  privateEgress?: boolean;
  platformApiEgress?: boolean;
  // No omitempty server-side: [] (opt into nothing) differs from absent.
  sharedEnvKeys?: string[] | null;
  subscribedAddons?: string[] | null;
  healthcheck?: {
    path?: string;
    port?: number;
    initialDelaySeconds?: number;
    periodSeconds?: number;
    timeoutSeconds?: number;
    failureThreshold?: number;
  };
  buildArgs?: Record<string, string>;
  publicEnv?: string[];
  github?: { installationId?: number };
  previews?: {
    disabled?: boolean;
    reviewUrl?: boolean;
    seed?: string;
    previewEnvVars?: KusoEnvVar[];
  };
  snapshotBeforeDeploy?: boolean;
}

export interface KusoVolume {
  name: string;
  mountPath: string;
  sizeGi?: number;
  storageClass?: string;
  accessMode?: string;
  backup?: KusoVolumeBackup;
}

export interface KusoVolumeBackup {
  enabled: boolean;
  schedule?: string;
  // 0 keeps backups forever; unset is 14.
  retentionDays?: number;
  stopDuring?: boolean;
}

export interface KusoEnvVar {
  name?: string;
  value?: string;
  valueFrom?: Record<string, unknown>;
  // source is a read-only, server-set hint. "managed-secret" tags a key
  // that lives in the kuso-managed <service>-secrets envFrom mount but has
  // no matching spec.envVars entry — surfaced so the editor can render it
  // as an editable secret value (written back via secretValue, never as a
  // literal). Empty/absent for ordinary literal + secretKeyRef entries.
  source?: string;
  // addon names the addon supplying this key when source="addon-secret".
  // The value lives in that addon's helm-owned <addon>-conn Secret, which
  // the operator reconciles — so an edit is written as a NORMAL service var
  // of the same name instead. Kubernetes gives inline env precedence over
  // envFrom, so the override wins at runtime and the addon Secret is left
  // alone; deleting the override falls back to the addon's value.
  addon?: string;
  // Set when the list is read as one environment. envValue: its copy of a
  // plain value when it differs from the shared `value`. envRef: the addon
  // key it reads, "<addon>.<KEY>". envOnly: it has its own value for this
  // name; `value` (the shared one) is blank outside production.
  envValue?: string;
  envRef?: string;
  envOnly?: boolean;
  // noServiceValue: only the environment sets this name, so it renders as
  // that environment's own row, never as a service row.
  noServiceValue?: boolean;
  // plain: on a managed-secret row the server has a record of, true when
  // it was set as a plain value and false for a secret. Absent for keys
  // set before the server kept that record.
  plain?: boolean;
}

export interface KusoService {
  metadata: KusoMeta;
  spec: KusoServiceSpec;
  status?: Record<string, unknown>;
}

export interface KusoEnvironmentSpec {
  project: string;
  service: string;
  // production: the always-on env auto-created with each KusoService
  // preview:    PR-driven ephemeral (managed by kuso-server's GH
  //             dispatcher)
  // custom:     user-created long-lived (staging, qa, demo). Added in
  //             v0.16.4 so the env-switcher could distinguish these
  //             from production in the UI without breaking helm chart
  //             value defaults.
  kind: "production" | "preview" | "custom";
  image?: { repository?: string; tag?: string };
  volumes?: KusoVolume[];
  branch?: string;
  pullRequest?: { number?: number; headRef?: string };
  ttl?: { expiresAt?: string };
  // host/tlsEnabled drive the public URL — the canvas reads them to
  // detect ${{ svc.PUBLIC_URL }} edges where the resolved value
  // contains the env's host. Optional because preview envs may lack
  // an ingress.
  host?: string;
  // additionalHosts: per-env custom domains. v0.16.19+ this is the
  // sole source of truth for non-primary hostnames; service-level
  // spec.domains no longer propagates here. The chart renders one
  // Ingress rule per (host, ...additionalHosts).
  additionalHosts?: string[];
  // domainRoutes: the routing rules of the hosts above that have any.
  domainRoutes?: ({ host: string } & DomainRules)[];
  // wildcardDomains: per-env wildcard hosts served with a pre-provisioned
  // TLS secret (Let's Encrypt can't HTTP-01 a wildcard).
  wildcardDomains?: { host: string; tlsSecret?: string }[];
  tlsEnabled?: boolean;
  // Set while the env sits behind a password: its own, or the project's
  // preview Secret.
  basicAuthSecret?: string;
  // Only these client addresses reach the env's hosts.
  ipAllowList?: { ranges?: string[]; behindProxy?: boolean };
  // Visitors get a 503 page while enabled; pods keep running.
  maintenance?: { enabled?: boolean; message?: string; retryAfterSeconds?: number };
  // envFromSecrets is the list of Kubernetes Secret names that get
  // envFrom-mounted into every pod for this env. The server stamps
  // every project addon's "<addon>-conn" secret into here at create
  // time, so the canvas can detect "service has access to addon X"
  // even when the user never wrote an explicit ${{ x.URL }} ref.
  envFromSecrets?: string[];
  // envVars: the propagated env-var list (svc.spec.envVars merged
  // with subscribed shared-secret valueFrom entries + per-env
  // overrides). The canvas reads this to detect service-to-service
  // edges that come from URL-shaped key names mounted via
  // valueFrom.secretKeyRef (no literal value visible client-side).
  envVars?: KusoEnvVar[];
}

export interface KusoEnvironment {
  metadata: KusoMeta;
  spec: KusoEnvironmentSpec;
  status?: {
    commit?: string;
    imageTag?: string;
    ready?: boolean;
    url?: string;
    lastDeployedAt?: string;
    phase?: string;
    // Unified per-env service-state rollup, server-derived on the
    // describe path (server-go/internal/projects/state.go). One
    // answer to "is my app up?" — build + deployment + pod health
    // folded into a single value. stateDetail is the short human
    // reason ("release hook failed; last green build still serving").
    state?:
      | "running"
      | "degraded"
      | "crashlooping"
      | "deploying"
      | "building"
      | "build_failed"
      | "release_failed"
      | "sleeping"
      | "stopped"
      | "no_image"
      | "unknown"
      | (string & {});
    stateDetail?: string;
    // Why the env's last change isn't live: the operator couldn't apply
    // it, or the release hook of a deployed image failed (no build row
    // says so for an image deploy).
    applyError?: string;
    // When the Deployment's current ReplicaSet finished rolling out
    // (any rollout: build, config, image, rollback). Absent mid-rollout.
    rolloutCompletedAt?: string;
    [k: string]: unknown;
  };
}

// Slim shapes GET /api/projects/summary returns (summaryService /
// summaryEnvironment in server-go handlers/projects.go): only what the
// dashboard cards, health rollup, palette and top bar read. The full CRs
// are on the describe endpoint. Helpers that serve both take these, so a
// full CR fits too. annotations carries only promoted-at on envs.
type SummaryMeta = KusoMeta;

export interface KusoServiceSummary {
  metadata: SummaryMeta;
  spec: Pick<KusoServiceSpec, "project" | "displayName" | "repo" | "runtime" | "port" | "domains" | "stopped" | "internal"> & {
    // Names only: values never leave the describe endpoint.
    envVars?: { name?: string }[];
  };
  // The newest build of production's branch, when it failed. Only the
  // projects summary sends it.
  failedBuild?: { id: string; branch?: string; status: string };
}

// How an exact host is routed. See KusoDomainRules on the server.
export interface DomainRules {
  path?: string;
  stripPath?: boolean;
  redirectTo?: string;
  headers?: Record<string, string>;
}

export interface KusoEnvironmentSummary {
  metadata: SummaryMeta;
  spec: Pick<
    KusoEnvironmentSpec,
    "project" | "service" | "kind" | "branch" | "host" | "additionalHosts" | "domainRoutes" | "tlsEnabled" | "envFromSecrets" | "maintenance"
  > & { image?: { tag?: string } };
  status?: KusoEnvironment["status"];
}

export type AddonSize = "tiny" | "small" | "medium" | "large";

export interface KusoAddonSpec {
  project: string;
  kind: string;
  version?: string;
  size?: AddonSize;
  ha?: boolean;
  storageSize?: string;
  database?: string;
  // variant: postgres image with an extension preinstalled; create-time only.
  variant?: "pgvector" | "postgis";
  backup?: {
    // 5-field cron expression (e.g. "0 3 * * *"). Empty string =
    // backups disabled (chart drops the CronJob entirely).
    schedule?: string;
    // 0 = keep forever; >0 = prune objects older than N days each
    // backup run.
    retentionDays?: number;
    pitr?: { enabled: boolean };
  };
  // tls: in-cluster wire TLS on a kind=postgres addon. "require"
  // serves TLS via a self-signed cert and the conn secret advertises
  // sslmode=require; omitted / "disable" = plaintext (sslmode=disable).
  tls?: "disable" | "require";
  // external: the addon points at a database kuso does not provision. No
  // StatefulSet is rendered; kuso mirrors secretName into <name>-conn so
  // services envFrom: it exactly like a native addon.
  external?: {
    secretName?: string;
    secretKeys?: string[];
  };
  // useInstanceAddon names the instance-shared postgres this addon's
  // per-project database lives on (kuso provisions the DB + role there).
  useInstanceAddon?: string;
  // pooler: opt-in PgBouncer in front of a kind=postgres addon.
  // When enabled the addon's <name>-conn Secret gains
  // POOLER_HOST/POOLER_PORT/POOLER_URL keys; DATABASE_URL stays
  // direct. Ignored for non-postgres kinds.
  pooler?: {
    enabled?: boolean;
    // externalBackend pools an external managed database rather than an
    // in-cluster pod; host/port are that provider's endpoint.
    externalBackend?: boolean;
    host?: string;
    port?: number;
    // poolSize: PgBouncer default_pool_size; 0 = chart default (25).
    poolSize?: number;
  };
  // publicTCP: opt-in public TCP endpoint for the addon. enabled is
  // the user toggle; port is server-allocated from the cluster's
  // configured pool (KUSO_TCP_PROXY_PORTS) and stamped here once the
  // POST /public-tcp endpoint runs. Admin-only.
  publicTCP?: {
    enabled?: boolean;
    port?: number;
    // sourceRanges: client CIDRs allowed in; empty = any source.
    sourceRanges?: string[];
    // maxConnections: concurrent connections per client IP; 0 = no cap.
    maxConnections?: number;
  };
  // webUI: opt-in reverse-proxy access to the addon's built-in web
  // console (mailpit's mail viewer, NATS monitor, ...). When enabled
  // the kuso server proxies the addon's HTTP UI at
  // /api/projects/<p>/addons/<a>/webui/ — no new ingress, no
  // per-UI password (session-gated). Kinds without a known UI port
  // silently no-op.
  webUI?: {
    enabled?: boolean;
  };
}

export interface KusoAddon {
  metadata: KusoMeta;
  spec: KusoAddonSpec;
  status?: {
    ready?: boolean;
    connectionSecret?: string;
    endpoint?: string;
    [k: string]: unknown;
  };
}

// What an addon's status is read from; the summary sends no more.
export type KusoAddonSummary = Pick<KusoAddon, "metadata" | "status"> & {
  spec: Pick<KusoAddonSpec, "project" | "kind" | "external" | "pooler">;
};

// Health rollup computed client-side from a project's services + envs.
export type ProjectHealth = "healthy" | "building" | "failed" | "sleeping" | "empty";

export interface VerifyCheck {
  path: string;
  // Expected status; 200 when unset.
  status?: number;
  // Text the first 64 KiB of the body must contain.
  contains?: string;
  timeoutSeconds?: number;
}
