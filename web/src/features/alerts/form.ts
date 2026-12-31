import type { AlertKind, AlertRule, AlertTestResult, CreateAlertBody } from "./api";

// What the settings form shows for each kind. `threshold` stores into
// thresholdFloat (percent / ms) or thresholdInt (matches / days) —
// the server's per-kind contract, see server-go normalizeAlertBody.
interface KindMeta {
  label: string;
  group: "Service" | "Edge" | "Logs" | "Nodes";
  threshold?: { label: string; field: "thresholdFloat" | "thresholdInt"; placeholder: string };
  minRequests: boolean;
  window: boolean;
  scope: "none" | "project" | "env";
  help: string;
}

export const ALERT_KINDS: Record<AlertKind, KindMeta> = {
  http_5xx_rate: {
    label: "HTTP 5xx rate",
    group: "Service",
    threshold: { label: "Threshold (% 5xx)", field: "thresholdFloat", placeholder: "5" },
    minRequests: true,
    window: true,
    scope: "env",
    help: "Share of requests answered with a 5xx, per env, from traefik metrics.",
  },
  http_p95_latency: {
    label: "HTTP p95 latency",
    group: "Service",
    threshold: { label: "Threshold (ms)", field: "thresholdFloat", placeholder: "1000" },
    minRequests: true,
    window: true,
    scope: "env",
    help: "95th-percentile response time per env, from traefik metrics.",
  },
  cert_expiry: {
    label: "TLS certificate",
    group: "Edge",
    threshold: { label: "Days before expiry", field: "thresholdInt", placeholder: "14" },
    minRequests: false,
    window: false,
    scope: "env",
    help: "Fires when a cert expires within N days or its cert-manager Certificate isn't Ready.",
  },
  crashloop: {
    label: "Crash loop",
    group: "Service",
    threshold: { label: "Restarts", field: "thresholdInt", placeholder: "3" },
    minRequests: false,
    window: true,
    scope: "env",
    help: "Fires when a container is in CrashLoopBackOff, or has restarted at least N times with its last restart inside the window.",
  },
  deploy_failed: {
    label: "Deploy failed",
    group: "Service",
    minRequests: false,
    window: true,
    scope: "env",
    help: "Fires when a service's newest build fails or its release hook (migrations) fails. Only failures inside the window open an alert; it resolves when a later build succeeds.",
  },
  rollout_failing: {
    label: "Rollout failing",
    group: "Service",
    minRequests: false,
    window: false,
    scope: "env",
    help: "Fires when a new version can't become ready (failing health check, crash, image pull) while the previous version keeps serving. Resolves when the rollout completes or is reverted.",
  },
  healthcheck_failing: {
    label: "Uptime check failing",
    group: "Service",
    threshold: { label: "Failing for (minutes)", field: "thresholdInt", placeholder: "5" },
    minRequests: false,
    window: false,
    scope: "env",
    help: "Fires when the uptime ping has been failing for N minutes. Sleeping, stopped and deploying environments are skipped.",
  },
  dns_mismatch: {
    label: "DNS mismatch",
    group: "Edge",
    minRequests: false,
    window: false,
    scope: "env",
    help: "Fires when an env hostname doesn't resolve to the cluster's ingress IPs. Cloudflare-proxied hosts are skipped.",
  },
  log_match: {
    label: "Log match",
    group: "Logs",
    threshold: { label: "Threshold (matches)", field: "thresholdInt", placeholder: "1" },
    minRequests: false,
    window: true,
    scope: "env",
    help: "Counts log lines containing the query. Without an environment it counts production's lines only.",
  },
  node_cpu: {
    label: "Node CPU",
    group: "Nodes",
    threshold: { label: "Threshold (%)", field: "thresholdFloat", placeholder: "80" },
    minRequests: false,
    window: true,
    scope: "none",
    help: "Any node's CPU above the threshold.",
  },
  node_mem: {
    label: "Node memory",
    group: "Nodes",
    threshold: { label: "Threshold (%)", field: "thresholdFloat", placeholder: "80" },
    minRequests: false,
    window: true,
    scope: "none",
    help: "Any node's memory above the threshold.",
  },
  node_disk: {
    label: "Node disk",
    group: "Nodes",
    threshold: { label: "Threshold (%)", field: "thresholdFloat", placeholder: "90" },
    minRequests: false,
    window: true,
    scope: "none",
    help: "Any node's disk usage above the threshold. kuso cleans up unused images from 85% and already alerts when that isn't enough.",
  },
};

export interface RuleFormState {
  kind: AlertKind;
  name: string;
  project: string;
  service: string;
  env: string;
  query: string;
  threshold: string;
  minRequests: string;
  window: string;
  throttle: string;
  severity: AlertRule["severity"];
}

// autoRuleName is the name a new rule gets until the user types one:
// "web Crash loop", "shop HTTP 5xx rate", "Node CPU".
export function autoRuleName(s: Pick<RuleFormState, "kind" | "project" | "service">): string {
  const target = s.service || s.project;
  const label = ALERT_KINDS[s.kind].label;
  return target ? `${target} ${label}` : label;
}

export function emptyRuleForm(kind: AlertKind): RuleFormState {
  return {
    kind,
    name: ALERT_KINDS[kind].label,
    project: "",
    service: "",
    env: "",
    query: "",
    threshold: ALERT_KINDS[kind].threshold?.placeholder ?? "",
    minRequests: ALERT_KINDS[kind].minRequests ? "20" : "",
    window: "5m",
    throttle: "10m",
    severity: "warn",
  };
}

export type BuildResult = { ok: true; body: CreateAlertBody } | { ok: false; error: string };

// projectRequired: non-admin callers may only add rules scoped to a
// project they edit (server-go alerts.go), so an unscoped rule is
// invalid for them rather than a 403 after submit.
export function buildCreateBody(s: RuleFormState, opts: { projectRequired?: boolean } = {}): BuildResult {
  const meta = ALERT_KINDS[s.kind];
  if (opts.projectRequired && meta.scope === "none") {
    return { ok: false, error: "Node rules need an instance admin" };
  }
  const name = s.name.trim();
  if (!name) return { ok: false, error: "Name is required" };
  const body: CreateAlertBody = {
    name,
    kind: s.kind,
    severity: s.severity,
    windowSeconds: meta.window ? parseDur(s.window) : undefined,
    throttleSeconds: parseDur(s.throttle),
  };
  if (meta.scope !== "none") {
    const project = s.project.trim();
    const service = s.service.trim();
    const env = meta.scope === "env" ? s.env.trim() : "";
    if (opts.projectRequired && !project) {
      return { ok: false, error: "Pick a project" };
    }
    if (s.kind === "healthcheck_failing" && env && env !== "production") {
      return { ok: false, error: "Uptime checks only watch production. Clear the environment." };
    }
    if ((service || env) && !project && meta.scope === "env") {
      return { ok: false, error: "Service and env scoping need a project" };
    }
    body.project = project || undefined;
    body.service = service || undefined;
    body.env = env || undefined;
  }
  if (s.kind === "log_match") {
    const query = s.query.trim();
    if (!query) return { ok: false, error: "Query is required" };
    body.query = query;
  }
  if (meta.threshold && s.threshold.trim() !== "") {
    const n = Number(s.threshold);
    if (!Number.isFinite(n)) return { ok: false, error: `${meta.threshold.label} must be a number` };
    if (meta.threshold.field === "thresholdInt") {
      if (!Number.isInteger(n)) return { ok: false, error: `${meta.threshold.label} must be a whole number` };
      body.thresholdInt = n;
    } else {
      body.thresholdFloat = n;
    }
  }
  if (meta.minRequests && s.minRequests.trim() !== "") {
    const n = Number(s.minRequests);
    if (!Number.isInteger(n) || n < 0) return { ok: false, error: "Min requests must be a whole number" };
    body.thresholdInt = n;
  }
  return { ok: true, body };
}

// alertKindLabel names a rule kind for people; kinds this UI doesn't
// know yet read as words instead of an identifier.
export function alertKindLabel(kind: string): string {
  const meta = (ALERT_KINDS as Record<string, KindMeta | undefined>)[kind];
  if (meta) return meta.label;
  const words = kind.replace(/[._-]+/g, " ").trim();
  return words.charAt(0).toUpperCase() + words.slice(1);
}

export function describeRule(rule: AlertRule): string {
  const win = formatSec(rule.windowSeconds);
  switch (rule.kind) {
    case "log_match":
      return `"${rule.query ?? ""}" in the logs ≥ ${rule.thresholdInt ?? 1} times in ${win}`;
    case "http_5xx_rate":
      return `5xx ≥ ${rule.thresholdFloat ?? 5}% over ${win} (min ${rule.thresholdInt ?? 20} req)`;
    case "http_p95_latency":
      return `p95 ≥ ${rule.thresholdFloat ?? 1000} ms over ${win} (min ${rule.thresholdInt ?? 20} req)`;
    case "cert_expiry":
      return `expires within ${rule.thresholdInt ?? 14}d or not Ready`;
    case "dns_mismatch":
      return "host doesn't resolve to the cluster";
    case "crashloop":
      return `≥ ${rule.thresholdInt ?? 3} restarts within ${win}, or backing off`;
    case "deploy_failed":
      return `build or release fails (new failures within ${win})`;
    case "healthcheck_failing":
      return `uptime check failing for ≥ ${rule.thresholdInt ?? 5} min`;
    case "rollout_failing":
      return "a new version can't become ready while the old one serves";
    default:
      return `≥ ${rule.thresholdFloat ?? 80}% (window ${win})`;
  }
}

// Kinds that notify once when the condition starts and once when it
// clears (server db.IsEpisodicAlertKind); the rest re-notify while it holds.
const EPISODIC_KINDS = new Set([
  "http_5xx_rate",
  "http_p95_latency",
  "cert_expiry",
  "dns_mismatch",
  "crashloop",
  "deploy_failed",
  "healthcheck_failing",
  "rollout_failing",
]);

// notifyCadence says how often a rule notifies, next to describeRule's
// "fires when": the throttle is a different number from the window, and
// reading "≥1 in 5m" next to a notice every 15 min looked like a bug.
export function notifyCadence(rule: Pick<AlertRule, "kind" | "throttleSeconds">): string {
  const every = rule.throttleSeconds > 0 ? formatSec(rule.throttleSeconds) : "";
  if (EPISODIC_KINDS.has(rule.kind)) {
    return every
      ? `notifies when it starts and when it clears, at most once per ${every}`
      : "notifies when it starts and when it clears";
  }
  return every ? `re-notifies at most every ${every} while it holds` : "notifies each time it matches";
}

// parseDur: "5m" / "30s" / "300" → seconds. Invalid → 0 (server applies default).
export function parseDur(s: string): number {
  const m = s.trim().match(/^(\d+)\s*([smhd]?)$/);
  if (!m) return 0;
  const n = parseInt(m[1], 10);
  switch (m[2]) {
    case "":
    case "s":
      return n;
    case "m":
      return n * 60;
    case "h":
      return n * 3600;
    case "d":
      return n * 86_400;
  }
  return 0;
}

export type DurUnit = "s" | "m" | "h" | "d";
export const DUR_UNITS: { value: DurUnit; label: string }[] = [
  { value: "s", label: "seconds" },
  { value: "m", label: "minutes" },
  { value: "h", label: "hours" },
  { value: "d", label: "days" },
];

// splitDur turns "5m" into its number and unit for the number + unit
// inputs; a bare number is seconds.
export function splitDur(s: string): { n: string; unit: DurUnit } {
  const m = s.trim().match(/^(\d*)\s*([smhd]?)$/);
  if (!m) return { n: "", unit: "m" };
  return { n: m[1], unit: (m[2] || "s") as DurUnit };
}

export function joinDur(n: string, unit: DurUnit): string {
  return `${n.trim()}${unit}`;
}

// RuleStatus is what a rule row's dot says: firing now, has fired and is
// quiet, never fired, or switched off.
export type RuleStatus = "firing" | "ok" | "never" | "disabled";

export function ruleStatus(rule: AlertRule, now = Date.now()): RuleStatus {
  if (!rule.enabled) return "disabled";
  if (rule.firingSince) return "firing";
  const last = rule.lastFiredAt ? Date.parse(rule.lastFiredAt) : NaN;
  if (!Number.isFinite(last)) return "never";
  // Log and node rules have no open/resolved state: they re-fire once per
  // throttle window while the condition holds, so a fire within the last
  // window (plus a tick of slack) counts as still firing.
  const throttled = rule.kind === "log_match" || rule.kind.startsWith("node_");
  if (throttled && now - last < (Math.max(rule.throttleSeconds, 60) + 120) * 1000) return "firing";
  return "ok";
}

export function formatSec(n: number): string {
  if (n >= 86_400) return `${Math.round(n / 86_400)}d`;
  if (n >= 3600) return `${Math.round(n / 3600)}h`;
  if (n >= 60) return `${Math.round(n / 60)}m`;
  return `${n}s`;
}

// Aliases callers may reasonably use in a prefill link; mapped onto the
// real kinds so "Alert me when errors spike" links don't silently fall
// back to the default.
const KIND_ALIASES: Record<string, AlertKind> = {
  error_rate: "http_5xx_rate",
  errors: "http_5xx_rate",
  "5xx": "http_5xx_rate",
  latency: "http_p95_latency",
  p95: "http_p95_latency",
};

export function parseAlertKind(raw: string | null): AlertKind | null {
  if (!raw) return null;
  const k = raw.trim().toLowerCase();
  if (k in ALERT_KINDS) return k as AlertKind;
  return KIND_ALIASES[k] ?? null;
}

// prefillRuleForm reads the /settings/alerts?new=1 deep-link contract:
// new=1 opens the create form; kind, project, service, env prefill it.
// Unknown kinds fall back to http_5xx_rate; scope fields the kind
// doesn't use are dropped. Returns null when new isn't set.
export function prefillRuleForm(params: URLSearchParams): RuleFormState | null {
  if (params.get("new") !== "1") return null;
  const kind = parseAlertKind(params.get("kind")) ?? "http_5xx_rate";
  const meta = ALERT_KINDS[kind];
  const f = emptyRuleForm(kind);
  if (meta.scope !== "none") {
    f.project = params.get("project")?.trim() ?? "";
    f.service = f.project ? (params.get("service")?.trim() ?? "") : "";
    if (meta.scope === "env" && f.project) f.env = params.get("env")?.trim() ?? "";
  }
  // log_match: the text to look for, e.g. from an error group.
  if (kind === "log_match") f.query = params.get("query")?.trim() ?? "";
  f.name = autoRuleName(f);
  return f;
}

// defaultAlertKindFor picks the kind a service's "New alert" starts on:
// a service with public HTTP traffic watches its 5xx rate; one without
// (worker, internal-only) has no traffic to measure, so it watches for a
// crash loop.
export function defaultAlertKindFor(svc: { runtime?: string; internal?: boolean } | undefined): AlertKind {
  if (!svc || svc.runtime === "worker" || svc.internal) return "crashloop";
  return "http_5xx_rate";
}

// serviceRuleForm is the starting form for a rule scoped to one service.
export function serviceRuleForm(kind: AlertKind, project: string, service: string, env: string): RuleFormState {
  const f = emptyRuleForm(kind);
  f.project = project;
  f.service = service;
  if (ALERT_KINDS[kind].scope === "env") f.env = env;
  f.name = autoRuleName(f);
  return f;
}

// secToDur writes seconds in the largest whole unit ("300" → "5m"), so an
// edited rule shows the window it was saved with.
export function secToDur(n: number): string {
  if (!Number.isFinite(n) || n <= 0) return "";
  if (n % 86_400 === 0) return `${n / 86_400}d`;
  if (n % 3600 === 0) return `${n / 3600}h`;
  if (n % 60 === 0) return `${n / 60}m`;
  return `${n}s`;
}

// ruleToForm is the edit form for a saved rule; buildCreateBody(ruleToForm(r))
// round-trips the rule.
export function ruleToForm(rule: AlertRule): RuleFormState {
  const meta = ALERT_KINDS[rule.kind] as KindMeta | undefined;
  const base = emptyRuleForm(meta ? rule.kind : "log_match");
  const threshold = meta?.threshold
    ? rule[meta.threshold.field]
    : undefined;
  return {
    ...base,
    kind: rule.kind,
    name: rule.name,
    project: rule.project ?? "",
    service: rule.service ?? "",
    env: rule.env ?? "",
    query: rule.query ?? "",
    threshold: threshold !== undefined && threshold !== null ? String(threshold) : "",
    minRequests: meta?.minRequests && rule.thresholdInt !== undefined && rule.thresholdInt !== null ? String(rule.thresholdInt) : base.minRequests,
    window: secToDur(rule.windowSeconds) || base.window,
    throttle: secToDur(rule.throttleSeconds) || base.throttle,
    severity: rule.severity,
  };
}

// testSummary words a test send's outcome for a toast or status line.
export function testSummary(r: AlertTestResult): { ok: boolean; text: string } {
  if (r.results.length === 0) {
    return { ok: false, text: "No notification channel receives this rule's alerts. Check the channels' events and project filters." };
  }
  const failed = r.results.filter((d) => !d.ok);
  const parts = r.results.map((d) => (d.ok ? `${d.name}: delivered` : `${d.name}: ${d.error ?? "failed"}`));
  const muted = r.muted ? " The project is muted, so real warning and info alerts are held back." : "";
  return { ok: failed.length === 0, text: parts.join(" · ") + "." + muted };
}
