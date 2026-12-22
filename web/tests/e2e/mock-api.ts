import type { Page } from "@playwright/test";

// A read-only instance for specs that need every page populated: two
// projects, healthy and failing services, addons, long names and reasons.
// Writes answer 204 unless a spec routes them itself.

const now = Date.now();
const ago = (minutes: number) => new Date(now - minutes * 60_000).toISOString();
const series = (n: number, step: number, f: (i: number) => number): [number, number][] =>
  Array.from({ length: n }, (_, i) => [Math.floor(now / 1000) - (n - i) * step, f(i)]);

const GiB = 1024 ** 3;

const label = (project: string, extra: Record<string, string>) => ({
  "kuso.sislelabs.com/project": project,
  ...Object.fromEntries(Object.entries(extra).map(([k, v]) => [`kuso.sislelabs.com/${k}`, v])),
});

function service(project: string, name: string, spec: Record<string, unknown> = {}) {
  return {
    metadata: { name: `${project}-${name}`, uid: `${project}-${name}`, labels: label(project, { service: name }), creationTimestamp: ago(60 * 24 * 20) },
    spec: {
      project,
      runtime: "dockerfile",
      port: 8080,
      repo: { url: `https://github.com/acme/${project}`, defaultBranch: "main" },
      scale: { min: 1, max: 3, targetCPU: 70 },
      envVars: [{ name: "LOG_LEVEL", value: "info" }],
      ...spec,
    },
  };
}

function environment(project: string, name: string, status: Record<string, unknown> = {}, spec: Record<string, unknown> = {}) {
  return {
    metadata: { name: `${project}-${name}-production`, labels: label(project, { service: name, env: "production" }) },
    spec: {
      project,
      service: `${project}-${name}`,
      kind: "production",
      branch: "main",
      host: `${name}.${project}.example.com`,
      tlsEnabled: true,
      image: { repository: `registry/${project}/${name}`, tag: "a1b2c3d4e5f6" },
      envFromSecrets: [`${project}-db-conn`],
      ...spec,
    },
    status: {
      ready: true,
      state: "running",
      phase: "Running",
      replicas: { ready: 1, desired: 1, max: 3 },
      imageTag: "a1b2c3d4e5f6",
      url: `https://${name}.${project}.example.com`,
      lastDeployedAt: ago(140),
      rolloutCompletedAt: ago(138),
      ...status,
    },
  };
}

function addon(project: string, name: string, kind: string, spec: Record<string, unknown> = {}) {
  return {
    metadata: { name: `${project}-${name}`, labels: label(project, { addon: name, "addon-kind": kind }), creationTimestamp: ago(60 * 24 * 20) },
    spec: { project, kind, version: kind === "postgres" ? "16" : "7", size: "small", storageSize: "10Gi", ...spec },
    status: { ready: true, phase: "Running", state: "live", pods: { ready: 1, total: 1 }, connectionSecret: `${project}-${name}-conn`, endpoint: `${project}-${name}.kuso.svc` },
  };
}

const LONG_REASON =
  "Crash loop: container exited 1 after 4s, last line: Error: connect ECONNREFUSED 10.43.18.201:5432 while running migrations for customer-notifications-dispatcher";

const projects = {
  shop: {
    services: [
      service("shop", "api"),
      service("shop", "web", { runtime: "nixpacks" }),
      service("shop", "worker", { runtime: "worker", fromService: "api", repo: undefined, port: undefined, command: ["node", "worker.js"] }),
      service("shop", "site", { runtime: "image", repo: undefined, image: { repository: "nginx", tag: "1.27" } }),
    ],
    environments: [
      environment("shop", "api"),
      environment("shop", "web"),
      environment("shop", "worker", {}, { host: undefined, tlsEnabled: false }),
      environment("shop", "site"),
    ],
    addons: [
      addon("shop", "db", "postgres", { backup: { schedule: "0 3 * * *", retentionDays: 14 } }),
      addon("shop", "cache", "redis"),
    ],
  },
  "internal-tools": {
    services: [
      service("internal-tools", "reports"),
      service("internal-tools", "customer-notifications-dispatcher"),
    ],
    environments: [
      environment("internal-tools", "reports", { ready: false, state: "build_failed", stateDetail: "fatal: Remote branch release/2026-q4 not found in upstream origin", phase: "Failed", imageTag: undefined, lastDeployedAt: undefined, rolloutCompletedAt: undefined, replicas: undefined }, { image: undefined }),
      environment("internal-tools", "customer-notifications-dispatcher", { ready: false, state: "crashlooping", stateDetail: LONG_REASON, phase: "Failed" }),
    ],
    addons: [addon("internal-tools", "db", "postgres")],
  },
};

type ProjectName = keyof typeof projects;
const projectCR = (name: string) => ({
  metadata: { name, creationTimestamp: ago(60 * 24 * 40) },
  spec: { baseDomain: `${name}.example.com`, defaultRepo: { url: `https://github.com/acme/${name}`, defaultBranch: "main" }, previews: { enabled: true, ttlDays: 7 } },
});
const summary = Object.entries(projects).map(([name, p]) => ({
  project: projectCR(name),
  ...p,
  metrics: { project: name, cpuMillicores: 240, memBytes: 1.4 * GiB, pods: 4, envs: 4 },
}));

const session = {
  isAuthenticated: true,
  userId: "u1",
  username: "admin",
  role: "admin",
  permissions: ["settings:admin", "settings:read", "audit:read", "user:write", "project:write", "project:read", "services:write", "services:read", "secrets:write", "secrets:read", "sql:read", "shell:exec", "addons:write", "addons:read", "system:update", "projects:create"],
  userGroups: ["kuso-admins"],
  adminDisabled: false,
  consoleEnabled: true,
};
const profile = {
  id: "u1",
  username: "admin",
  email: "admin@example.com",
  firstName: "Ada",
  lastName: "Admin",
  role: "admin",
  instanceRole: "admin",
  adminAll: true,
  permissions: session.permissions,
  userGroups: session.userGroups,
};

const nodes = ["control-1", "worker-1", "worker-2"].map((name, i) => ({
  name,
  ready: true,
  roles: i === 0 ? ["control-plane"] : [],
  region: "fsn1",
  kusoLabels: { region: "fsn1", tier: i === 0 ? "control" : "general" },
  schedulable: true,
  createdAt: ago(60 * 24 * 90),
  cpuCapacityMilli: 8000,
  cpuUsageMilli: 1800 + i * 900,
  memCapacityBytes: 16 * GiB,
  memUsageBytes: (6 + i) * GiB,
  diskCapacityBytes: 160 * GiB,
  diskAvailableBytes: (90 - i * 20) * GiB,
  pods: 30 + i,
  podsCapacity: 110,
  conditions: [],
}));

const counts = { critical: 0, high: 2, medium: 6, low: 14, unknown: 0, fixableCritical: 0, fixableHigh: 1 };
const scan = { id: 1, digest: "sha256:aa", imageRef: "registry/shop/api:a1b2c3d", status: "succeeded", reason: "nightly", createdAt: ago(400), finishedAt: ago(398), dbUpdatedAt: ago(900), counts, ignoredCount: 0 };
const findings = Array.from({ length: 12 }, (_, i) => ({
  vulnId: `CVE-2026-10${i}`,
  pkgName: ["openssl", "libxml2", "zlib", "curl"][i % 4],
  pkgType: "debian",
  installedVersion: "3.0.11-1",
  fixedVersion: i % 2 ? "3.0.13-1" : undefined,
  severity: ["HIGH", "MEDIUM", "LOW"][i % 3],
  title: "Out-of-bounds read when parsing a crafted certificate chain",
  ignored: false,
}));
const image = (extra: Record<string, unknown>) => ({ ownerKind: "service", imageRef: scan.imageRef, digest: scan.digest, scan, ...extra });

const builds = Array.from({ length: 8 }, (_, i) => ({
  id: `shop-api-${i}`,
  serviceName: "shop-api",
  branch: "main",
  commitSha: `a1b2c3d4e5f6${i}`,
  ref: `a1b2c3d4e5f6${i}`,
  commitMessage: ["Cache the product list", "Fix the checkout total", "Bump node to 24"][i % 3],
  imageTag: `a1b2c3d4e5f6${i}`,
  status: i === 2 ? "failed" : "succeeded",
  liveEnvs: i === 0 ? ["production"] : [],
  startedAt: ago(140 + i * 300),
  finishedAt: ago(138 + i * 300),
  triggeredBy: "push",
  errorMessage: i === 2 ? "npm ERR! missing script: build" : undefined,
}));

const failedBuild = {
  ...builds[2],
  id: "internal-tools-reports-1",
  serviceName: "internal-tools-reports",
  errorMessage: "fatal: Remote branch release/2026-q4 not found in upstream origin",
};

const eventTypes = [
  ["build.failed", "Build failed", "build"],
  ["deploy.rolled_back", "Deploy rolled back", "build"],
  ["pod.crashed", "Pod crashed", "runtime"],
  ["uptime.down", "Service down", "runtime"],
  ["uptime.recovered", "Service recovered", "runtime"],
  ["cron.failed", "Cron failed", "jobs"],
  ["node.unreachable", "Node unreachable", "nodes"],
  ["node.recovered", "Node recovered", "nodes"],
  ["backup.failed", "Backup failed", "backups"],
  ["cert.expiring", "Certificate expiring", "other"],
].map(([type, text, group]) => ({ type, label: text, group, defaultMention: "" }));

const addonBackups = [
  { addon: "internal-tools-db", covered: false, healthy: true, unprotected: true, kind: "postgres" },
  { addon: "shop-cache", covered: false, healthy: true, kind: "redis" },
  ...Array.from({ length: 9 }, (_, i) => ({ addon: i === 0 ? "shop-db" : `project-${i}-db`, covered: true, healthy: i !== 4, schedule: "0 3 * * *", lastSuccessAt: ago(300 + i * 10), kind: "postgres" })),
].map((r) => ({ namespace: "kuso", project: r.addon.split("-")[0], ...r }));

const insightServices = Object.entries(projects).flatMap(([project, p]) =>
  p.services.map((s, n) => ({
    project,
    service: s.metadata.labels["kuso.sislelabs.com/service"],
    env: "production",
    requests: series(48, 1800, (i) => (n === 0 ? 40 + 20 * Math.sin(i / 5) : 0.1)),
    cpu: series(48, 1800, (i) => 30 + n * 20 + 10 * Math.cos(i / 4)),
    memory: series(48, 1800, () => (200 + n * 90) * 1024 * 1024),
    p95: series(48, 1800, (i) => 60 + 25 * Math.sin(i / 3)),
    errorRate: series(48, 1800, (i) => (i === 30 ? 4 : 0.2)),
    pods: 1,
    resources: { cpuRequestMilli: 100, cpuLimitMilli: 1000, memRequestBytes: 256 * 1024 * 1024, memLimitBytes: GiB },
  })),
);

const incidentConfig = { enabled: true, triggerPod: true, triggerAlert: true, triggerNode: false, maxConcurrent: 2, cooldownHours: 6 };

// The same error text for every failure: what a page should put on screen.
export const MOCK_ERROR = "kube api unreachable";

const uptimeRow = (service: string, state: string, extra: Record<string, unknown> = {}) => ({ service, env: "production", state, since: ago(90), lastCheckedAt: ago(1), latencyMs: 42, statusCode: 200, url: `https://${service}.example.com`, ...extra });

const fixed: Record<string, unknown> = {
  "/api/auth/session": session,
  "/api/auth/methods": { local: true, github: true, oauth2: false },
  "/api/users/profile": profile,
  "/api/users/profile/totp": { enabled: false, recoveryCodes: 0, hasPassword: true },
  "/api/me/project-prefs": { prefs: [{ project: "shop", starred: true, folder: "" }] },
  "/api/projects": Object.keys(projects).map(projectCR),
  "/api/projects/summary": summary,
  "/api/projects/pulse": { since: ago(24 * 60), stepSeconds: 1800, requests: series(48, 1800, (i) => 50 + 30 * Math.sin(i / 6)), requestsAvailable: true, deploys: [{ project: "shop", service: "api", at: ago(140) }] },
  "/api/errors/summary": { since: "24h", projects: { shop: { api: { occurrences: 17, groups: 3, lastSeen: ago(12) } } }, failed: [] },
  "/api/vulns": { mode: "report", images: [image({ project: "shop", service: "api", env: "production" })] },
  "/api/uptime": { enabled: true, projects: { shop: [uptimeRow("api", "up"), uptimeRow("web", "up")], "internal-tools": [uptimeRow("reports", "paused", { reason: "no-image" }), uptimeRow("customer-notifications-dispatcher", "down", { error: "dial tcp: connection refused" })] } },
  "/api/domains/status": { checkedAt: ago(1), expectedIPs: ["203.0.113.10"], projects: {} },
  "/api/insights": { range: "24h", stepSeconds: 1800, since: ago(24 * 60), until: ago(0), requestsAvailable: true, usageAvailable: true, services: insightServices, deploys: [{ project: "shop", service: "api", at: ago(140), commitSha: "a1b2c3d4", commitMessage: "Cache the product list" }], failedBuilds: [{ project: "internal-tools", service: "reports", at: ago(60), status: "failed", commitMessage: "Switch the release branch", error: "fatal: Remote branch release/2026-q4 not found" }], certProblems: [{ project: "shop", host: "www.shop.example.com", problem: "DNS points elsewhere" }] },
  "/api/marketplace": { apps: Array.from({ length: 24 }, (_, i) => ({ name: `app-${i}`, title: ["Umami", "Plausible", "Ghost", "n8n"][i % 4], description: "Self-hosted web analytics that keeps visitor data on your own server.", category: ["Analytics", "CMS", "Automation"][i % 3], prompts: [] })) },
  "/api/github/repos": [{ fullName: "acme/shop", defaultBranch: "main", installationId: 1 }],
  "/api/github/installations": [{ id: 1, accountLogin: "acme", accountType: "Organization", accountId: 9, repositories: [{ id: 1, name: "shop", fullName: "acme/shop", defaultBranch: "main", private: true, pushedAt: ago(200) }] }],
  "/api/github/install-url": { configured: true, url: "https://github.com/apps/kuso-acme/installations/new" },
  "/api/github/setup-status": { configured: true, appId: "12345", appSlug: "kuso-acme" },
  "/api/kubernetes/nodes": nodes,
  "/api/kubernetes/nodes/updates": nodes.map((n) => ({ node: n.name, count: 12, rebootRequired: n.name === "worker-2", pkgMgr: "apt", sample: ["openssl", "linux-image-generic"], checkedAt: ago(300), present: true, apply: { phase: "", at: "", log: "" } })),
  "/api/kubernetes/nodes/bootstrap-tokens": [],
  "/api/kubernetes/events": Array.from({ length: 10 }, (_, i) => ({ metadata: { name: `e${i}`, namespace: "kuso", uid: `e${i}` }, involvedObject: { kind: "Pod", name: `internal-tools-customer-notifications-dispatcher-${i}`, namespace: "kuso" }, reason: "BackOff", message: "Back-off restarting failed container app in pod", type: "Warning", count: 12, lastTimestamp: ago(i * 7) })),
  "/api/kubernetes/storageclasses": [{ metadata: { name: "local-path" }, provisioner: "rancher.io/local-path" }],
  "/api/kubernetes/domains": [],
  "/api/system/version": { current: "v0.53.1", latest: "v0.54.0", needsUpdate: true, canAutoUpgrade: true, lastChecked: ago(90), manifest: { version: "v0.54.0", publishedAt: ago(900), notes: "## Changes\n\n- Faster builds\n- Fewer restarts" } },
  "/api/system/update/status": { phase: "idle" },
  "/api/config": { settings: { banner: {}, buildpacks: [], "kuso.defaultDomain": "example.com" }, secrets: {} },
  "/api/config/banner": { show: false, text: "", bgcolor: "", fontcolor: "" },
  "/api/config/registry": { enabled: true, host: "registry.example.com" },
  "/api/config/clusterissuer": { clusterissuer: "letsencrypt-prod" },
  "/api/config/templates": { catalogs: [] },
  "/api/config/domain": { domain: "example.com" },
  "/api/config/ingress": { ips: ["203.0.113.10"], hostnames: [], source: "nodes" },
  "/api/config/default-podsize": { name: "small" },
  "/api/config/podsizes": ["small", "medium", "large"].map((n, i) => ({ ID: n, Name: n, CPURequest: `${(i + 1) * 100}m`, CPULimit: `${i + 1}`, MemoryRequest: `${(i + 1) * 256}Mi`, MemoryLimit: `${i + 1}Gi`, Description: { String: "", Valid: false } })),
  "/api/config/runpacks": [],
  "/api/drains": [{ id: "d1", name: "Loki", type: "loki", url: "https://loki.example.com", enabled: true, createdAt: ago(9000), updatedAt: ago(9000) }],
  "/api/instance-pg": { mode: "managed", phase: "ready", host: "kuso-postgres", port: "5432", user: "kuso", version: "16", size: "small", ha: false, storageSize: "20Gi", projectsUsing: 2 },
  "/api/instance-addons": { addons: [{ name: "pg", host: "kuso-postgres", port: "5432", user: "kuso", kind: "postgres" }, { name: "analytics", host: "analytics.example.com", kind: "postgres" }] },
  "/api/instance-secrets": { keys: ["SENTRY_DSN", "SMTP_PASSWORD"] },
  "/api/admin/backup-health": {
    backup: { healthy: true, schedule: "0 2 * * *", lastSuccessAt: ago(400), detail: "Last run uploaded 4.1 MiB." },
    registryGC: { healthy: true, schedule: "0 4 * * *", lastSuccessAt: ago(300), detail: "Freed 2.2 GiB." },
    addonBackups,
    addonBackupsComplete: true,
    serviceVolumes: [{ service: "shop-site", project: "shop", volumes: ["uploads"], items: [{ volume: "uploads", scheduled: true, healthy: true, unprotected: false, lastSuccessAt: ago(200) }] }],
    serviceVolumesComplete: true,
    backupKeys: { healthy: false, overdue: ["shop-db", "control-plane"], controlPlaneOverdue: true, detail: "" },
    bucket: { bucket: "acme-backups", insecureEndpoint: false, versioning: "off", objectLock: "off", scopedProjects: [], warnings: ["Versioning is off: an overwritten or deleted backup can't be recovered.", "Object lock is off."] },
  },
  "/api/admin/backup-settings": { bucket: "acme-backups", endpoint: "https://s3.example.com", region: "auto", accessKeyId: "AK123", hasSecret: true },
  "/api/admin/orphans": [],
  "/api/admin/settings/auth": { localLoginDisabled: false, canDisable: true },
  "/api/admin/settings/session": { ttlSeconds: 30 * 86400, neverExpire: false },
  "/api/admin/settings/build": { settings: { maxConcurrent: 2, memoryLimit: "4Gi", cpuLimit: "2", memoryRequest: "1Gi", cpuRequest: "500m" }, effective: {}, defaults: {}, maxConcurrent: 2, memoryLimit: "4Gi", cpuLimit: "2" },
  "/api/admin/settings/vulnscan": { mode: "report", scanAddons: true, scanPlatform: true, nightlyHourUTC: 3, notifyMinSeverity: "critical", autoUpdateAddons: true },
  "/api/admin/settings/incident-agent": { config: incidentConfig, status: { ccConfigured: true, discordConfigured: true, channelId: "1", botDeployed: true, botReady: true, openIncidents: 0 } },
  "/api/admin/vulns/platform": { images: ["kuso-server", "kuso-operator", "traefik", "cert-manager"].map((w) => image({ ownerKind: "platform", workload: w, namespace: "kuso", imageRef: `ghcr.io/kuso/${w}:v0.53.1`, digest: `sha256:${w}` })) },
  "/api/alerts": Array.from({ length: 4 }, (_, i) => ({ id: `a${i}`, name: ["API 5xx rate", "Node disk above 85%", "Checkout latency", "Worker crash loop"][i], enabled: i !== 3, kind: ["http_5xx_rate", "node_disk", "http_p95_latency", "crashloop"][i], project: i === 1 ? undefined : "shop", service: i === 1 ? undefined : "api", thresholdFloat: 5, windowSeconds: 300, severity: "error", throttleSeconds: 900, createdAt: ago(9000), updatedAt: ago(9000) })),
  "/api/notifications": ["Discord", "On-call"].map((name, i) => ({ id: `n${i}`, name, type: i ? "webhook" : "discord", enabled: true, pipelines: [], events: ["build.failed", "pod.crashed"], config: { url: "https://example.com/hook" }, createdAt: ago(9000), updatedAt: ago(9000) })),
  "/api/notifications/event-types": eventTypes,
  "/api/notifications/deliveries/latest": [{ eventType: "build.failed", channel: "n0", channelName: "Discord", channelType: "discord", status: "delivered", at: ago(60) }],
  "/api/notifications/feed": [{ id: 1, type: "build.failed", title: "Build failed: internal-tools/reports", project: "internal-tools", service: "reports", severity: "error", createdAt: ago(60) }],
  "/api/notifications/my-feed": [],
  "/api/notifications/muted-projects": [],
  "/api/notifications/outbox-stats": { pending: 0, dead: 0 },
  "/api/audit": { audit: Array.from({ length: 20 }, (_, i) => ({ id: String(i), timestamp: ago(i * 40), user: "admin", action: "update", pipelineName: "shop", appName: "api", message: ["changed variables on api", "deployed api", "created addon db (postgres)"][i % 3], severity: "normal" })), count: 20, limit: 100 },
  "/api/users": { data: ["admin", "dana", "lee"].map((username, i) => ({ id: `u${i + 1}`, username, email: `${username}@example.com`, isActive: true, provider: "local", role: i ? "editor" : "admin", instanceRole: i ? "" : "admin", createdAt: ago(90000), lastLogin: ago(60), groups: i ? ["engineering"] : ["kuso-admins"], projects: ["shop"] })) },
  "/api/invites": [],
  "/api/groups": [{ id: "g1", name: "kuso-admins", description: "" }, { id: "g2", name: "engineering", description: "" }],
  "/api/roles": [],
  "/api/tokens": [{ id: "t2", name: "ci", createdAt: ago(9000), expiresAt: ago(-90000), isActive: true, access: "deploy", projects: ["shop"], user: { id: "u2", username: "dana", email: "dana@example.com" } }],
  "/api/tokens/my": [{ id: "t1", name: "laptop", createdAt: ago(9000), expiresAt: ago(-90000), isActive: true, access: "full" }],
  "/api/usage/projects": { days: 30, daily: Array.from({ length: 30 }, (_, i) => ({ project: "shop", day: ago(i * 1440).slice(0, 10), cpuMilliHours: 9000, memGBHours: 40, sampleCount: 288 })), projects: [{ project: "shop", cpuMilliHours: 270000, memGBHours: 1200, cost: 14.2, sharePct: 78 }, { project: "internal-tools", cpuMilliHours: 60000, memGBHours: 300, cost: 4.1, sharePct: 22 }], clusterTotal: { cpuMilliHours: 330000, memGBHours: 1500, costTotal: 18.3 }, rates: { cpuPerHour: 0.01, memGBPerHour: 0.003, currency: "EUR" } },
  "/api/usage": { days: 30, totals: nodes.map((n) => ({ node: n.name, cpuMilliHours: 120000, memGBHours: 600, days: 30 })), rates: { cpuPerHour: 0.01, memGBPerHour: 0.003, currency: "EUR" }, projected: { cpuMilliHours: 330000, memGBHours: 1500, costTotal: 18.3 } },
  "/api/health/reconcile": { issues: [{ resource: "shop-cache", namespace: "kuso", project: "shop", type: "addon", severity: "warning", summary: "Addon restarted 6 times in the last hour", detail: "Exit code 137", action: "", safe: false }], healthy: 41, scanned: 42, critical: 0, warning: 1, info: 0 },
  "/api/incidents": [],
};

function forProject(project: ProjectName, rest: string): unknown {
  const p = projects[project];
  switch (rest) {
    case "":
      return { project: projectCR(project), ...p };
    case "/services":
      return p.services;
    case "/envs":
      return p.environments;
    case "/addons":
      return p.addons;
    case "/builds/latest":
      return project === "shop" ? { api: builds[0] } : { reports: failedBuild };
    case "/crons":
      return crons;
    case "/env-groups":
      return [{ name: "production", project, kind: "production", services: p.services.map((s) => s.metadata.labels["kuso.sislelabs.com/service"]), addons: ["db"] }];
    case "/errors/summary":
      return { since: "24h", services: { api: { occurrences: 17, groups: 3, lastSeen: ago(12) } } };
    case "/grants":
      return { grants: [], data: [] };
    case "/metrics":
      return { project, cpuMillicores: 240, memBytes: 1.4 * GiB, pods: 4, envs: 4 };
    case "/notifications/mute":
      return { muted: false };
    case "/registry-credentials":
      return { credentials: [] };
    case "/spec":
      return "project: shop\nservices: []\n";
    case "/retained-addons":
      return [];
    case "/previews/password":
      return { enabled: false, previews: 0, total: 0 };
    case "/shared-secrets":
      return { keys: ["STRIPE_KEY"] };
    case "/uptime":
      return { enabled: true, services: [uptimeRow("api", "up"), uptimeRow("web", "up")] };
    case "/vulns":
      return { mode: "report", images: [image({ project, service: "api", env: "production" })] };
  }
  const svc = /^\/services\/([^/]+)(.*)$/.exec(rest);
  if (svc) return forService(project, svc[1], svc[2]);
  const add = /^\/addons\/([^/]+)(.*)$/.exec(rest);
  if (add) return forAddon(project, add[1].replace(`${project}-`, ""), add[2]);
  if (rest.startsWith("/revisions/")) return [];
  return undefined;
}

const crons = [
  {
    metadata: { name: "shop-api-nightly", creationTimestamp: ago(90000) },
    spec: { project: "shop", service: "shop-api", schedule: "0 3 * * *", command: ["node", "jobs/nightly.js"], displayName: "nightly", image: { repository: "registry/shop/api", tag: "a1b2c3d" } },
    status: { lastScheduleTime: ago(600), lastSuccessfulTime: ago(599), active: 0, lastRun: { name: "r1", phase: "Succeeded", startedAt: ago(600), finishedAt: ago(599) } },
  },
];

function forService(project: ProjectName, name: string, rest: string): unknown {
  const cr = projects[project].services.find((s) => s.metadata.labels["kuso.sislelabs.com/service"] === name);
  if (!cr) return undefined;
  const failed = name === "reports";
  switch (rest) {
    case "":
      return cr;
    case "/envs":
      return projects[project].environments.filter((e) => e.spec.service === cr.metadata.name);
    case "/builds":
      return cr.spec.runtime === "worker" || cr.spec.runtime === "image"
        ? []
        : failed
          ? [failedBuild]
          : builds;
    case "/crons":
      return crons;
    case "/deploy-hook":
      return { enabled: false };
    case "/drift":
      return { specPending: [], rolloutPending: false, podsStale: [], lastRolloutAt: ago(138) };
    case "/env":
      return { envVars: [{ name: "LOG_LEVEL", value: "info" }, { name: "DATABASE_URL", valueFrom: { secretKeyRef: { name: `${project}-db-conn`, key: "DATABASE_URL" } } }, ...Array.from({ length: 8 }, (_, i) => ({ name: `FEATURE_${i}`, value: "on" }))] };
    case "/env/detected":
      return { names: ["SENTRY_DSN"], detectedAt: ago(90) };
    case "/envs/production/access":
      return { password: { enabled: false }, maintenance: { enabled: false } };
    case "/envs/production/domains/status":
      return { domains: [], hosts: [] };
    case "/envs/production/runs":
      return [];
    case "/errors":
      return Array.from({ length: 3 }, (_, i) => ({ fingerprint: `f${i}`, message: "TypeError: cannot read properties of undefined (reading 'price')", count: 9 - i, firstSeen: ago(900), lastSeen: ago(12 + i), sampleLine: "at total (cart.js:40)" }));
    case "/events":
      return [];
    case "/files":
      return { files: [] };
    case "/pods":
      return { namespace: "kuso", pods: [{ name: `${cr.metadata.name}-6c9f-abcde`, ready: !failed, phase: "Running", containers: ["app"], restarts: 0, current: true, createdAt: ago(138) }] };
    case "/requests":
      return { requests: Array.from({ length: 20 }, (_, i) => ({ id: i, ts: ago(i), service: name, env: "production", host: `${name}.example.com`, method: "GET", path: `/products/${i}`, status: i === 4 ? 500 : 200, durationMs: 40 + i, bytes: 900 })), collection: { enabled: true, slowMs: 500, sampleEvery: 1, maxPerMin: 600 } };
    case "/secrets":
      return { keys: [] };
    case "/shared-env-keys":
      return { subscribed: [], available: ["STRIPE_KEY"] };
    case "/subscribed-addons":
      return { subscribed: ["db"], available: ["db", "cache"] };
    case "/usage/history":
      return { stepSeconds: 300, samples: Array.from({ length: 12 }, (_, i) => ({ t: now - (12 - i) * 300_000, ts: now - (12 - i) * 300_000, cpuMillicores: 40 + i, memBytes: 0.3 * GiB, cpu: 40 + i, mem: 0.3 * GiB })), since: now - 24 * 3600_000 };
    case "/vulns":
      return { policy: "inherit", effectiveMode: "report", image: image({ project, service: name, env: "production" }), findings };
    case "/branches":
      return { defaultBranch: "main", branches: ["main", "next"] };
    case "/logs/search":
      return { lines: [], project, service: name, q: "" };
    case "/logs":
      return { lines: [] };
    case "/vulns/ignores":
      return [];
    case "/image-check":
      return { ok: true };
  }
  return undefined;
}

function forAddon(project: ProjectName, name: string, rest: string): unknown {
  const cr = projects[project].addons.find((a) => a.metadata.labels["kuso.sislelabs.com/addon"] === name);
  if (!cr) return undefined;
  switch (rest) {
    case "/pods":
      return { namespace: "kuso", pods: [{ name: `${cr.metadata.name}-0`, ready: true, phase: "Running", restarts: 0, containers: ["postgres"] }] };
    case "/backups":
      return Array.from({ length: 6 }, (_, i) => ({ key: `${cr.metadata.name}/${i}.sql.gz`, size: 4_200_000, when: ago(300 + i * 1440) }));
    case "/backups/jobs":
      return [];
    case "/pitr":
      return { enabled: false, supported: true, state: "off", windows: [] };
    case "/secret":
      return { values: { DATABASE_URL: "postgres://shop:secret@shop-db:5432/shop", POSTGRES_USER: "shop", POSTGRES_PASSWORD: "secret" }, keys: ["DATABASE_URL", "POSTGRES_USER", "POSTGRES_PASSWORD"] };
    case "/secret-keys":
      return { keys: ["DATABASE_URL", "POSTGRES_USER", "POSTGRES_PASSWORD"] };
    case "/sql/databases":
      return { databases: ["shop"] };
    case "/sql/tables":
      return ["orders", "products", "users"].map((t) => ({ schema: "public", name: t }));
    case "/sql/columns":
      return { columns: [{ name: "id", dataType: "integer", udtName: "int4", nullable: false, ordinal: 1, isEnum: false }, { name: "email", dataType: "text", udtName: "text", nullable: true, ordinal: 2, isEnum: false }], primaryKey: ["id"], editable: true };
    case "/sql/rows":
      return { columns: ["id", "email"], rows: Array.from({ length: 20 }, (_, i) => [String(i), `user${i}@example.com`]), nulls: Array.from({ length: 20 }, () => [false, false]), total: 20, truncated: false, elapsed: "3ms" };
    case "/upgrade":
      return { phase: "rolled-back", sourceAddon: "", targetAddon: "", sourceVersion: "16", targetVersion: "17", busy: false, blockers: [] };
    case "/vulns":
      return { image: image({ ownerKind: "addon", addon: name }), findings };
    case "/vulns/ignores":
      return [];
    case "/events":
      return [];
    case "/logs":
      return { lines: ["LOG:  database system is ready to accept connections"] };
  }
  return undefined;
}

export function mockReply(pathname: string): unknown {
  if (pathname in fixed) return fixed[pathname];
  const proj = /^\/api\/projects\/([^/]+)(.*)$/.exec(pathname);
  if (proj && proj[1] in projects) return forProject(proj[1] as ProjectName, proj[2]);
  if (pathname.startsWith("/api/audit/app/")) return { audit: [], count: 0, limit: 50 };
  if (/^\/api\/instance-addons\/[^/]+\/overview$/.test(pathname)) {
    return { name: pathname.split("/")[3], version: "16.4", startedAt: ago(9000), sizeBytes: 4 * GiB, maxConnections: 100, connections: 14, databases: ["shop_db", "internal_tools_db"].map((n) => ({ name: n, sizeBytes: GiB, connections: 4, kind: "addon", project: "shop", addon: "db", services: ["api"] })), missing: [] };
  }
  if (/^\/api\/groups\/[^/]+\/tenancy$/.test(pathname)) return { instanceRole: "editor", projectMemberships: [] };
  if (/^\/api\/groups\/[^/]+\/members$/.test(pathname)) return { data: [] };
  const env = /^\/api\/kubernetes\/envs\/([^/]+)\/(metrics|timeseries)$/.exec(pathname);
  if (env?.[2] === "metrics") return { env: env[1], pods: [{ pod: `${env[1]}-abcde`, cpuMillicores: 42, memBytes: 0.3 * GiB }] };
  if (env) return { env: env[1], range: "1h", step: "60s", series: { requests: series(60, 60, (i) => 5 + (i % 7)), errors: series(60, 60, () => 0), p95ms: series(60, 60, (i) => 60 + (i % 9)) }, traffic: "ok" };
  return undefined;
}

// Settle order is what moves a page: each path gets its own stable delay so
// sections resolve neither together nor top-down.
function delayFor(pathname: string, maxMs: number): number {
  let h = 7;
  for (const c of pathname) h = (h * 31 + c.charCodeAt(0)) % 9973;
  return h % maxMs;
}

// POSTs that only look something up, which pages send on their own.
const READING_POSTS: Record<string, unknown> = {
  "/api/github/scan-addons": { suggestions: [] },
  "/api/github/detect-runtime": { runtime: "dockerfile", port: 8080, reason: "found a Dockerfile" },
  "/api/github/check-repo": { ok: true, installationId: 1 },
  "/api/repos/inspect": { defaultBranch: "main", branches: ["main"], runtime: null },
  "/api/ws/ticket": { ticket: "t" },
};

export interface MockOptions {
  // Spreads replies over up to this many ms. 0 answers at once.
  maxDelayMs?: number;
  // Every data request fails with a 500; sign-in still works.
  failData?: boolean;
  // Project routes keep answering so a page inside one can render.
  keep?: (pathname: string) => boolean;
  onUnmocked?: (pathname: string) => void;
  // Signs in as someone who may only look.
  viewer?: boolean;
}

const viewer: Record<string, unknown> = {
  "/api/auth/session": { ...session, username: "val", role: "viewer", permissions: [], userGroups: [] },
  "/api/users/profile": { ...profile, username: "val", role: "viewer", instanceRole: "viewer", adminAll: false, permissions: [], userGroups: [], projectRoles: { shop: "viewer", "internal-tools": "viewer" } },
};
const ADMIN_ONLY = /^\/api\/(admin|kubernetes|drains|invites|groups|users$|instance-|usage|audit|health|system|incidents|notifications(?!\/my-feed))/;

export async function mockApi(page: Page, o: MockOptions = {}): Promise<void> {
  await page.route(
    (u) => u.pathname.startsWith("/api/") || u.pathname.startsWith("/ws/"),
    async (route) => {
      const { pathname } = new URL(route.request().url());
      if (route.request().method() !== "GET") {
        const reply = READING_POSTS[pathname];
        return reply ? route.fulfill({ json: reply }) : route.fulfill({ status: 204, body: "" });
      }
      const identity = pathname === "/api/auth/session" || pathname === "/api/users/profile" || pathname === "/api/auth/methods";
      if (o.maxDelayMs && !identity) await new Promise((r) => setTimeout(r, delayFor(pathname, o.maxDelayMs ?? 0)));
      if (o.failData && !identity && !o.keep?.(pathname)) {
        return route.fulfill({ status: 500, json: { error: MOCK_ERROR } });
      }
      if (o.viewer && ADMIN_ONLY.test(pathname)) return route.fulfill({ status: 403, json: { error: "forbidden" } });
      const body = (o.viewer ? viewer[pathname] : undefined) ?? mockReply(pathname);
      if (body === undefined) {
        o.onUnmocked?.(pathname);
        return route.fulfill({ status: 404, json: { error: "not mocked" } });
      }
      return route.fulfill({ json: body });
    },
  );
}

export const ROUTES: readonly string[] = [
  "/projects",
  "/projects/new",
  "/marketplace",
  "/insights",
  "/insights?v=compare&m=requests",
  "/projects/shop",
  "/projects/shop?view=list",
  "/projects/shop?service=api",
  "/projects/shop?addon=db",
  "/projects/shop/settings",
  "/projects/shop/services/new",
  "/projects/internal-tools/services/reports",
  ...["deployments", "variables", "logs", "metrics", "errors", "requests", "shell", "runs", "crons", "vulnerabilities", "settings"].map(
    (t) => `/projects/shop/services/api?tab=${t}`,
  ),
  "/projects/shop/services/worker",
  ...["overview", "logs", "backups", "sql", "vulnerabilities", "settings"].map((t) => `/projects/shop/addons/db?tab=${t}`),
  "/settings",
  ...[
    "config", "nodes", "database", "instance-secrets", "builds", "sessions", "backups", "updates", "usage", "health", "vulnerabilities",
    "users", "groups", "activity", "github", "notifications", "alerts", "drains", "incident-agent", "import", "import-compose", "profile", "tokens",
  ].map((s) => `/settings/${s}`),
];
