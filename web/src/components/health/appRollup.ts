// Pure model behind the Health page's app-level rollup: "is everything I
// run OK?" folded from the batched projects summary plus three cheap
// per-project probes (addons, uptime, errors summary).

import type { ProjectSummaryItem } from "@/features/projects";
import { uptimeCheckOf, uptimeProblem, type ProjectUptime } from "@/features/uptime/api";
import type { ProjectErrorSummary } from "@/features/services/api";
import { serviceShortName } from "@/components/project/list/projectCardModel";
import { envGroupName } from "@/lib/env-group";
import {
  ADDON_STATUS,
  addonStatusFromServer,
  serverStateCause,
  tallyServices,
  type StatusMeta,
} from "@/lib/status";
import type { KusoAddonSummary, KusoEnvironmentSummary } from "@/types/projects";
import { deriveServiceStatus, NODE_TONE_TO_STATUS, serviceBucketOf } from "@/features/services/nodeStatus";

// One project's probe results. null = that probe failed; "unsupported" =
// the server predates the endpoint (404).
export interface ProjectProbe {
  project: string;
  addons: KusoAddonSummary[] | null;
  uptime: ProjectUptime | null;
  errors: ProjectErrorSummary | "unsupported" | null;
}

export type OverlayTab = "logs" | "deployments" | "errors";

export interface ServiceProblem {
  project: string;
  service: string;
  // Env group ("production", "staging", …).
  group: string;
  status: StatusMeta;
  cause?: string;
  detail?: string;
  href: string;
}

export interface UptimeProblem {
  project: string;
  service: string;
  status: StatusMeta;
  detail?: string;
  since?: string;
  stale: boolean;
  href: string;
}

export interface ErrorHotspot {
  project: string;
  service: string;
  occurrences: number;
  groups: number;
  lastSeen?: string;
  // undefined when the service no longer exists (errors outlive it).
  href?: string;
}

export interface AddonProblem {
  project: string;
  addon: string;
  status: StatusMeta;
  detail?: string;
  href: string;
}

export interface AppRollup {
  services: {
    // Counts: each production service's production env, the scope the
    // project cards sum over (tallyServices), so the two always agree.
    total: number;
    running: number;
    sleeping: number;
    maintenance: number;
    stopped: number;
    inFlight: number;
    notDeployed: number;
    // Not known: its last uptime check failed and nothing has asked since.
    unknown: number;
    // Production services failing, stuck or degraded.
    attention: number;
    // Every non-preview env needing attention (production first); the
    // non-production ones carry their group.
    problems: ServiceProblem[];
  };
  uptime: {
    // false when the checker is off instance-wide; null = no project answered.
    enabled: boolean | null;
    checks: number;
    up: number;
    // Paused = the service is stopped; pending = not checked yet.
    paused: number;
    pending: number;
    // Passing when last asked, but that was a while ago.
    stale: number;
    problems: UptimeProblem[];
    unavailable: string[];
  };
  errors: {
    // False when every project's server 404'd the summary endpoint.
    supported: boolean;
    occurrences: number;
    groups: number;
    hotspots: ErrorHotspot[];
    unavailable: string[];
  };
  addons: {
    total: number;
    live: number;
    external: number;
    problems: AddonProblem[];
    unavailable: string[];
  };
}

export function projectHref(
  project: string,
  params: Record<string, string | undefined>,
): string {
  const sp = new URLSearchParams();
  for (const [k, v] of Object.entries(params)) if (v) sp.set(k, v);
  const qs = sp.toString();
  return `/projects/${encodeURIComponent(project)}${qs ? `?${qs}` : ""}`;
}

// Failed or broken deploys are fixed from the deployment history; a
// crashloop or degraded runtime is read in the logs.
function tabForState(state: string | undefined): OverlayTab {
  return state === "build_failed" || state === "release_failed" || state === "rollout_failing" ? "deployments" : "logs";
}

function stripPrefix(name: string, project: string): string {
  return name.startsWith(project + "-") ? name.slice(project.length + 1) : name;
}

function isPreviewGroup(group: string): boolean {
  return group.startsWith("preview");
}

function rollupServices(items: ProjectSummaryItem[], uptimeOf: ReadonlyMap<string, ProjectUptime | null>): AppRollup["services"] {
  const out: AppRollup["services"] = {
    total: 0,
    running: 0,
    sleeping: 0,
    maintenance: 0,
    stopped: 0,
    inFlight: 0,
    notDeployed: 0,
    unknown: 0,
    attention: 0,
    problems: [],
  };
  for (const item of items) {
    const project = item.project.metadata.name;
    const uptime = uptimeOf.get(project);
    const t = tallyServices(item.services, item.environments ?? [], uptime);
    out.total += t.total;
    out.running += t.running;
    out.sleeping += t.sleeping;
    out.maintenance += t.maintenance;
    out.stopped += t.stopped;
    out.inFlight += t.in_flight;
    out.notDeployed += t.not_deployed;
    out.unknown += t.unknown;
    out.attention += t.attention;

    const byName = new Map(item.services.map((s) => [s.metadata.name, s]));
    for (const env of item.environments ?? []) {
      const group = envGroupName(env);
      if (isPreviewGroup(group)) continue;
      const svc = byName.get(env.spec.service);
      if (svc?.spec.stopped === true) continue;
      const service = svc ? serviceShortName(svc) : stripPrefix(env.spec.service, project);
      const state = stateOf(env);
      // Same derivation as the canvas card, header pill and project cards.
      const derived = deriveServiceStatus({ stopped: svc?.spec.stopped, env, uptime: uptimeCheckOf(uptime, service, env) });
      if (serviceBucketOf(derived) !== "attention") continue;
      const silent = derived.kind === "not_responding";
      const detail = silent || state === "running" ? derived.detail : env.status?.stateDetail;
      out.problems.push({
        project,
        service,
        group,
        status: { label: derived.label, tone: NODE_TONE_TO_STATUS[derived.tone] },
        cause: silent ? undefined : serverStateCause(state) ?? (derived.kind === "degraded" && state === "degraded" ? "Not all replicas ready" : undefined),
        detail: typeof detail === "string" && detail ? detail : undefined,
        href: projectHref(project, {
          env: group === "production" ? undefined : group,
          service,
          tab: silent ? "logs" : tabForState(state),
        }),
      });
    }
  }
  // Production first, hard failures next, then by name so the list
  // doesn't reshuffle on poll.
  out.problems.sort(
    (a, b) =>
      Number(a.group !== "production") - Number(b.group !== "production") ||
      rank(a.status) - rank(b.status) ||
      a.project.localeCompare(b.project) ||
      a.service.localeCompare(b.service) ||
      a.group.localeCompare(b.group),
  );
  return out;
}

function stateOf(env: KusoEnvironmentSummary): string | undefined {
  const s = env.status?.state;
  return typeof s === "string" ? s : undefined;
}

function rank(s: StatusMeta): number {
  return s.tone === "danger" ? 0 : s.tone === "warning" ? 1 : 2;
}

const UPTIME_DOWN: StatusMeta = { label: "Down", tone: "danger" };
const UPTIME_FAILING: StatusMeta = { label: "Failing", tone: "warning" };
const UPTIME_UNKNOWN: StatusMeta = { label: "Unknown", tone: "neutral" };

function rollupUptime(probes: ProjectProbe[], items: ProjectSummaryItem[]): AppRollup["uptime"] {
  const rolledOut = new Map(items.flatMap((i) => (i.environments ?? []).map((e) => [e.metadata.name, e.status?.rolloutCompletedAt] as const)));
  const out: AppRollup["uptime"] = {
    enabled: null,
    checks: 0,
    up: 0,
    paused: 0,
    pending: 0,
    stale: 0,
    problems: [],
    unavailable: [],
  };
  for (const p of probes) {
    if (!p.uptime) {
      out.unavailable.push(p.project);
      continue;
    }
    if (!p.uptime.enabled) {
      out.enabled = out.enabled ?? false;
      continue;
    }
    out.enabled = true;
    for (const s of p.uptime.services ?? []) {
      out.checks++;
      if (s.state === "up") {
        out.up++;
        if (s.stale) out.stale++;
      }
      else if (s.state === "paused" || s.state === "disabled") out.paused++;
      else if (s.state === "pending") out.pending++;
      const problem = uptimeProblem(s, rolledOut.get(s.env));
      if (!problem) continue;
      out.problems.push({
        project: p.project,
        service: s.service,
        status: problem.kind === "unknown" ? UPTIME_UNKNOWN : s.state === "down" ? UPTIME_DOWN : UPTIME_FAILING,
        detail: problem.detail,
        since: s.since,
        stale: s.stale === true,
        href: projectHref(p.project, { service: s.service, tab: "logs" }),
      });
    }
  }
  out.problems.sort((a, b) => rank(a.status) - rank(b.status) || a.project.localeCompare(b.project));
  return out;
}

function rollupErrors(probes: ProjectProbe[], items: ProjectSummaryItem[]): AppRollup["errors"] {
  const known = new Map(items.map((i) => [i.project.metadata.name, new Set(i.services.map(serviceShortName))]));
  const out: AppRollup["errors"] = { supported: false, occurrences: 0, groups: 0, hotspots: [], unavailable: [] };
  for (const p of probes) {
    if (p.errors === "unsupported") continue;
    if (!p.errors) {
      out.unavailable.push(p.project);
      continue;
    }
    out.supported = true;
    for (const [service, s] of Object.entries(p.errors.services ?? {})) {
      if (!s || s.occurrences <= 0) continue;
      out.occurrences += s.occurrences;
      out.groups += s.groups;
      out.hotspots.push({
        project: p.project,
        service,
        occurrences: s.occurrences,
        groups: s.groups,
        lastSeen: s.lastSeen || undefined,
        href:
          known.get(p.project)?.has(service) === false
            ? undefined
            : projectHref(p.project, { service, tab: "errors" }),
      });
    }
  }
  out.hotspots.sort((a, b) => b.occurrences - a.occurrences || a.project.localeCompare(b.project));
  return out;
}

// Same reading as the canvas addon node (addonStatusFromServer): the
// server's state with pod readiness folded in, helm conditions on older
// servers.
function rollupAddons(probes: ProjectProbe[], items: ProjectSummaryItem[]): AppRollup["addons"] {
  const summary = new Map(items.map((i) => [i.project.metadata.name, i.addons]));
  const out: AppRollup["addons"] = { total: 0, live: 0, external: 0, problems: [], unavailable: [] };
  for (const p of probes) {
    // The summary carries them; servers that don't send them are probed.
    const fromSummary = summary.get(p.project);
    const addons = fromSummary === undefined ? p.addons : fromSummary;
    if (!addons) {
      out.unavailable.push(p.project);
      continue;
    }
    for (const a of addons) {
      out.total++;
      const { status, detail } = addonStatusFromServer(a);
      if (status === "external") {
        out.external++;
        continue;
      }
      if (status === "live") {
        out.live++;
        continue;
      }
      out.problems.push({
        project: p.project,
        addon: stripPrefix(a.metadata.name, p.project),
        status: ADDON_STATUS[status],
        detail,
        href: projectHref(p.project, { addon: a.metadata.name, tab: "overview" }),
      });
    }
  }
  out.problems.sort((a, b) => rank(a.status) - rank(b.status) || a.project.localeCompare(b.project));
  return out;
}

export function buildAppRollup(items: ProjectSummaryItem[], probes: ProjectProbe[]): AppRollup {
  return {
    services: rollupServices(items, new Map(probes.map((p) => [p.project, p.uptime]))),
    uptime: rollupUptime(probes, items),
    errors: rollupErrors(probes, items),
    addons: rollupAddons(probes, items),
  };
}

export interface Verdict {
  tone: "success" | "warning" | "danger";
  headline: string;
}

function plural(n: number, one: string, many = `${one}s`): string {
  return `${n} ${n === 1 ? one : many}`;
}

// verdict is the page's single answer. Errors are reported in their row,
// not here: a healthy service can still log errors.
export interface ReconcileCounts {
  issues: number;
  critical: number;
}

export function verdict(r: AppRollup, reconcile: ReconcileCounts = { issues: 0, critical: 0 }): Verdict {
  const reconcileIssues = reconcile.issues;
  const parts: string[] = [];
  const svc = r.services.attention;
  if (svc > 0) parts.push(`${plural(svc, "service")} ${svc === 1 ? "needs" : "need"} attention`);
  const elsewhere = r.services.problems.filter((p) => p.group !== "production").length;
  if (elsewhere > 0) parts.push(`${elsewhere} in other environments`);
  // A service that is down is already counted above.
  const named = new Set(r.services.problems.filter((p) => p.group === "production").map((p) => `${p.project}/${p.service}`));
  const uptimeOnly = r.uptime.problems.filter((p) => p.status.tone !== "neutral" && !named.has(`${p.project}/${p.service}`));
  const up = uptimeOnly.length;
  if (up > 0) parts.push(`${plural(up, "uptime check")} failing`);
  const addonsFailing = r.addons.problems.filter((a) => a.status.tone === "danger").length;
  if (addonsFailing > 0) parts.push(`${plural(addonsFailing, "addon")} failing`);
  const addonsDegraded = r.addons.problems.filter((a) => a.status.tone === "warning").length;
  if (addonsDegraded > 0) parts.push(`${plural(addonsDegraded, "addon")} degraded`);
  if (reconcileIssues > 0) parts.push(plural(reconcileIssues, "reconcile issue"));

  if (parts.length === 0) {
    if (r.services.unknown > 0 || r.uptime.stale > 0 || r.uptime.unavailable.length > 0 || r.addons.unavailable.length > 0) {
      return { tone: "warning", headline: "No problems found, but not everything could be checked" };
    }
    const n = r.services.running;
    // Pods that run say nothing about whether the app answers.
    if (n > 0 && r.uptime.enabled === false) {
      return { tone: "success", headline: `No problems found in ${plural(n, "running service")}, but uptime checks are off` };
    }
    return {
      tone: "success",
      headline: n > 0 ? `All ${plural(n, "running service")} healthy` : "Nothing is failing",
    };
  }
  const danger =
    r.services.problems.some((p) => p.status.tone === "danger") ||
    uptimeOnly.some((p) => p.status.tone === "danger") ||
    addonsFailing > 0 ||
    reconcile.critical > 0;
  return { tone: danger ? "danger" : "warning", headline: parts.join(" · ") };
}
