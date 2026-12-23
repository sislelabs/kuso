import { stripRepoCredentials } from "@/lib/format";
import { isProductionGroup, isProductionResource } from "@/lib/env-group";
import { projectLastDeployedAt, noURLNote,
  projectPrimaryDomain, type ProjectDomain } from "@/features/projects/facts";
import type { KusoEnvironmentSummary, KusoProject, KusoServiceSummary } from "@/types/projects";
import type { ProjectSummaryItem, ProjectSummaryMetrics } from "@/features/projects";
import { SERVICE_STATUS, type ServiceStatus, type StatusTone } from "@/lib/status";
import { deriveAddonStatus, deriveServiceStatus, failedBuildNote, type NodeStatus } from "@/features/services/nodeStatus";
import { customDomainProblem, domainUnproven, type ProjectDomains } from "@/features/projects/liveDomain";
import { uptimeCheckOf, type ProjectUptime } from "@/features/uptime/api";
import { isProblemStatus, nodeServiceStatus, nodeStatusMeta } from "@/components/service/workspace/statusMeta";

// One health answer per project card. "pending" = services exist but none
// has ever produced a running image; "empty" = no services yet.
export type ProjectStatus =
  | "live"
  | "failing"
  | "building"
  | "sleeping"
  | "maintenance"
  | "stopped"
  | "pending"
  | "empty";

export type ServiceHealth = Exclude<ProjectStatus, "empty">;

const SERVICE_LABEL = "kuso.sislelabs.com/service";

export interface ServiceTile {
  name: string;
  status: ServiceStatus;
  // stateDetail while it isn't simply live, for the tile's tooltip.
  detail?: string;
  // Its newest build failed while an older version runs.
  failedBuild?: { text: string; buildId: string };
}

// An addon that needs attention; healthy ones aren't on the card.
export interface AddonTile {
  // CR name, what ?addon= takes.
  id: string;
  name: string;
  label: string;
  tone: StatusTone;
  detail?: string;
}

// A custom domain that can't answer: DNS elsewhere, no valid certificate.
export interface DomainTile {
  host: string;
  service: string;
  text: string;
  tone: StatusTone;
}

export interface ProjectCardModel {
  name: string;
  description?: string;
  createdAt?: string;
  status: ProjectStatus;
  // Production services (env-group clones excluded) and how many are
  // serving / intentionally stopped. readyOf counts the non-stopped ones.
  serviceCount: number;
  liveCount: number;
  stoppedCount: number;
  readyOf: number;
  failingCount: number;
  // Per-service status in the shared vocabulary (lib/status), so the card
  // names a service exactly what the canvas node calls it.
  counts: Partial<Record<ServiceStatus, number>>;
  // Worst tone across the services, addons and custom domains: the card's dot and rail colour.
  tone: StatusTone;
  // Production addons that are failing, stuck or degraded.
  badAddons: AddonTile[];
  // True when the addons couldn't be read, so an empty badAddons means nothing.
  addonsUnknown: boolean;
  badDomains: DomainTile[];
  // Custom domains nothing is known about: unchecked, or a check left open.
  unknownDomains: string[];
  // True when it has custom domains and their status hasn't been read.
  domainsUnread: boolean;
  // A staging or preview environment is running, whatever production does.
  runsOutsideProduction: boolean;
  // stateDetail of the first failing/building service, for the tooltip.
  detail?: string;
  // Latest promotion (build → live) across production envs. Undefined
  // when nothing has deployed yet.
  lastDeployAt?: string;
  domain?: string;
  domainHref?: string;
  // The full pick, so the card can swap in the auto host while a custom
  // domain isn't serving (useLiveProjectDomain).
  primaryDomain?: ProjectDomain;
  // Shown in place of a domain.
  noURLNote: string;
  repo?: string;
  repoHref?: string;
  publicURL?: string;
  serviceNames: string[];
  services: ServiceTile[];
  metrics?: ProjectSummaryMetrics;
  // Every service incl. env-group clones — project stop/start acts on all.
  allServiceCount: number;
  // False until the batched summary has loaded (or when it failed); the
  // card then shows no health rather than a guessed one.
  hasSummary: boolean;
}

// envServiceStatus is the canvas node's status (deriveServiceStatus, the
// one selector), bucketed into the shared vocabulary for counting.
export function envServiceStatus(svc: KusoServiceSummary, env: KusoEnvironmentSummary | undefined): ServiceStatus {
  return nodeServiceStatus(envNodeStatus(svc, env));
}

function envNodeStatus(svc: KusoServiceSummary, env: KusoEnvironmentSummary | undefined, uptime?: ProjectUptime | null): NodeStatus {
  return deriveServiceStatus({ stopped: svc.spec.stopped === true, env, uptime: uptimeCheckOf(uptime, serviceShortName(svc), env) });
}

// Failing, stuck and degraded all need attention, so they land in "failing".
const STATUS_HEALTH: Record<ServiceStatus, ServiceHealth> = {
  live: "live",
  deploying: "building",
  building: "building",
  degraded: "failing",
  failing: "failing",
  not_responding: "failing",
  stuck: "failing",
  rollout_failing: "failing",
  sleeping: "sleeping",
  maintenance: "maintenance",
  stopped: "stopped",
  deleting: "building",
  not_deployed: "pending",
  unknown: "pending",
};

export function serviceHealth(svc: KusoServiceSummary, env: KusoEnvironmentSummary | undefined): ServiceHealth {
  return STATUS_HEALTH[envServiceStatus(svc, env)] ?? "pending";
}

const TONE_RANK: Record<StatusTone, number> = { danger: 5, warning: 4, progress: 3, success: 2, info: 1, neutral: 0 };

function worstTone(tones: ReadonlyArray<StatusTone>): StatusTone {
  let best: StatusTone = "neutral";
  for (const t of tones) {
    if (TONE_RANK[t] > TONE_RANK[best]) best = t;
  }
  return best;
}

// Order the non-live parts are listed in, most urgent first.
const SUMMARY_ORDER: ReadonlyArray<ServiceStatus> = [
  "failing",
  "not_responding",
  "stuck",
  "rollout_failing",
  "degraded",
  "deploying",
  "building",
  "sleeping",
  "maintenance",
  "stopped",
  "deleting",
  "not_deployed",
  "unknown",
];

export interface StatusPart {
  text: string;
  // The status this part counts; undefined for the "x of n live" lead.
  status?: ServiceStatus;
}

// projectStatusParts is the card's one status line, e.g.
// "1 of 3 live · 1 failing · 1 stopped". Counts are of production services.
export function projectStatusParts(counts: Partial<Record<ServiceStatus, number>>, total: number): StatusPart[] {
  if (total === 0) return [{ text: "No services" }];
  const live = counts.live ?? 0;
  if (live === total) return [{ text: total === 1 ? "Live" : `All ${total} live`, status: "live" }];
  const others = (Object.keys(counts) as ServiceStatus[]).filter((k) => k !== "live" && (counts[k] ?? 0) > 0);
  // A project where every service shares one non-live state reads as that state.
  if (live === 0 && others.length === 1) {
    const label = SERVICE_STATUS[others[0]]?.label ?? others[0];
    return total === 1
      ? [{ text: label, status: others[0] }]
      : [{ text: label, status: others[0] }, { text: `${total} services` }];
  }
  const ordered = [
    ...SUMMARY_ORDER.filter((s) => others.includes(s)),
    ...others.filter((s) => !SUMMARY_ORDER.includes(s)),
  ];
  return [
    { text: `${live} of ${total} live` },
    ...ordered.map((s) => ({ text: `${counts[s]} ${(SERVICE_STATUS[s]?.label ?? s).toLowerCase()}`, status: s })),
  ];
}

export function projectStatusSummary(counts: Partial<Record<ServiceStatus, number>>, total: number): string {
  return projectStatusParts(counts, total)
    .map((p) => p.text)
    .join(" · ");
}

export function rollupStatus(health: ReadonlyArray<ServiceHealth>): ProjectStatus {
  if (health.length === 0) return "empty";
  const has = (h: ServiceHealth) => health.includes(h);
  if (has("failing")) return "failing";
  if (has("building")) return "building";
  if (has("live")) return "live";
  if (has("maintenance")) return "maintenance";
  if (has("sleeping")) return "sleeping";
  if (health.every((h) => h === "stopped")) return "stopped";
  return "pending";
}

function prodEnvFor(svc: KusoServiceSummary, envs: ReadonlyArray<KusoEnvironmentSummary>): KusoEnvironmentSummary | undefined {
  return envs.find((e) => e.spec.service === svc.metadata.name && isProductionGroup(e));
}

export function serviceShortName(s: KusoServiceSummary): string {
  return s.metadata.labels?.[SERVICE_LABEL] ?? s.metadata.name;
}

// The single repo URL shared by all services that declare one; undefined
// for multi-repo projects (the card shows none rather than guessing).
export function distinctServiceRepo(services: ReadonlyArray<KusoServiceSummary>): string | undefined {
  const urls = new Set<string>();
  for (const s of services) {
    const u = s.spec.repo?.url;
    if (u) urls.add(u);
  }
  return urls.size === 1 ? [...urls][0] : undefined;
}

// repoWebURL turns a stored clone URL (https, scp-style ssh, or bare
// host/path, with or without .git) into a browser link, or null when it
// can't form a confident one.
export function repoWebURL(raw?: string): string | null {
  if (!raw) return null;
  let s = raw.trim();
  if (!s) return null;
  const scp = s.match(/^[\w.-]+@([\w.-]+):(.+)$/);
  if (scp) {
    s = `${scp[1]}/${scp[2]}`;
  } else {
    s = s.replace(/^[a-z]+:\/\//i, "");
  }
  s = s.replace(/^[^/@]+@/, "");
  s = s.replace(/\.git$/, "").replace(/\/+$/, "");
  if (!/^[\w.-]+\.[\w.-]+\/.+/.test(s)) return null;
  return `https://${s}`;
}

export function buildCardModel(
  project: KusoProject,
  summary: (Omit<ProjectSummaryItem, "metrics"> & Partial<ProjectSummaryItem>) | undefined,
  uptime?: ProjectUptime | null,
  domains?: ProjectDomains,
): ProjectCardModel {
  const name = project.metadata.name;
  const allServices = summary?.services ?? [];
  // Env-group clones (staging etc.) are separate KusoService CRs; the
  // card is a production rollup.
  const services = allServices.filter((s) => isProductionResource(s.metadata.labels));
  const envs = summary?.environments ?? [];

  const perService = services.map((s) => {
    const env = prodEnvFor(s, envs);
    const node = envNodeStatus(s, env, uptime);
    const st = nodeServiceStatus(node);
    return { svc: s, env, node, st, health: STATUS_HEALTH[st] ?? "pending" };
  });
  const health = perService.map((p) => p.health);
  const counts: Partial<Record<ServiceStatus, number>> = {};
  for (const p of perService) counts[p.st] = (counts[p.st] ?? 0) + 1;
  const badAddons = (summary?.addons ?? []).filter((a) => isProductionResource(a.metadata.labels)).flatMap((a): AddonTile[] => {
    const s = deriveAddonStatus(a);
    if (!isProblemStatus(s)) return [];
    const id = a.metadata.name;
    return [{ id, name: id.startsWith(`${name}-`) ? id.slice(name.length + 1) : id, ...nodeStatusMeta(s), detail: s.detail }];
  });
  const badDomains = (domains ?? []).flatMap((s) =>
    s.domains.flatMap((d): DomainTile[] => {
      const problem = customDomainProblem(d);
      return problem?.tone === "warning" ? [{ host: d.host, service: s.service, text: problem.text, tone: problem.tone }] : [];
    }),
  );
  const checkedHosts = new Map((domains ?? []).flatMap((s) => s.domains).map((d) => [d.host.toLowerCase(), d]));
  const customHosts = [...new Set(perService.flatMap((p) => p.env?.spec.additionalHosts ?? []).filter(Boolean))];
  const rolled = summary ? rollupStatus(health) : "pending";
  // A project someone stopped stays "stopped" (it can still be started); its
  // bad addon or domain shows in the tone and the attention list.
  const status = badAddons.length + badDomains.length > 0 && rolled !== "stopped" ? "failing" : rolled;
  const countOf = (h: ServiceHealth) => health.filter((x) => x === h).length;
  const stoppedCount = countOf("stopped");
  const attention = perService.find((p) => p.health === "failing") ?? perService.find((p) => p.health === "building");

  // Same definitions as the canvas and the service overlay (facts.ts).
  const lastDeployAt = projectLastDeployedAt(envs);
  const primary = projectPrimaryDomain(project, services, envs);

  const domain = primary?.host;
  const domainHref = primary?.href;
  const publicURL = primary?.href;

  const repoRaw = project.spec.defaultRepo?.url ?? distinctServiceRepo(services);
  // Strip userinfo BEFORE display: deploy-token clone URLs carry a
  // working credential.
  const repo = stripRepoCredentials(repoRaw)?.replace(/^https?:\/\/(www\.)?/, "") || undefined;

  return {
    name,
    description: project.spec.description || undefined,
    createdAt: project.metadata.creationTimestamp,
    status,
    serviceCount: services.length,
    liveCount: countOf("live"),
    stoppedCount,
    readyOf: services.length - stoppedCount,
    failingCount: countOf("failing"),
    counts,
    tone: summary ? worstTone([...perService.map((p) => SERVICE_STATUS[p.st]?.tone ?? "neutral"), ...badAddons.map((a) => a.tone), ...badDomains.map((d) => d.tone)]) : "neutral",
    badAddons,
    badDomains,
    unknownDomains: domains ? customHosts.filter((h) => domainUnproven(checkedHosts.get(h.toLowerCase()))) : [],
    domainsUnread: !domains && customHosts.length > 0,
    addonsUnknown: summary !== undefined && !summary.addons,
    runsOutsideProduction: envs.some((e) => !isProductionGroup(e) && !!e.status?.ready),
    detail: attention?.node.detail,
    lastDeployAt,
    domain,
    domainHref,
    primaryDomain: primary,
    noURLNote: noURLNote(services),
    repo,
    repoHref: repoWebURL(repoRaw) ?? undefined,
    publicURL,
    serviceNames: services.map(serviceShortName),
    // Name order: the summary's order shifts between polls.
    services: [...perService].sort((a, b) => serviceShortName(a.svc).localeCompare(serviceShortName(b.svc))).map((p) => {
      return { name: serviceShortName(p.svc), status: p.st, detail: p.st === "live" ? undefined : p.node.detail, failedBuild: failedBuildNote(p.node, p.env, p.svc.failedBuild) };
    }),
    metrics: summary?.metrics,
    allServiceCount: allServices.length,
    hasSummary: summary !== undefined,
  };
}

// Search haystack: name, description, repo, domain and service names.
export function matchesQuery(m: ProjectCardModel, q: string): boolean {
  const needle = q.trim().toLowerCase();
  if (!needle) return true;
  const hay = [m.name, m.description, m.repo, m.domain, ...m.serviceNames]
    .filter((x): x is string => !!x)
    .join("\n")
    .toLowerCase();
  return needle.split(/\s+/).every((t) => hay.includes(t));
}

export type StatusFilter = "all" | "live" | "failing" | "building" | "maintenance" | "sleeping" | "stopped";

export function matchesStatus(m: ProjectCardModel, f: StatusFilter): boolean {
  return f === "all" || m.status === f;
}

// MiB / GiB to match metrics-server's binary units.
export function formatBytes(b: number): string {
  if (b <= 0) return "0 MiB";
  const MiB = 1024 * 1024;
  const GiB = 1024 * MiB;
  if (b >= GiB) {
    const v = b / GiB;
    return `${v >= 10 ? v.toFixed(0) : v.toFixed(1)} GiB`;
  }
  return `${Math.round(b / MiB)} MiB`;
}

const FOLDED_ORDER: ReadonlyArray<ProjectStatus> = ["failing", "building", "live", "maintenance", "sleeping", "stopped", "pending", "empty"];
const FOLDED_WORD: Partial<Record<ProjectStatus, string>> = { empty: "empty", maintenance: "in maintenance", pending: "not live" };

// collapsedSummary is what a folded group still tells you: how many of
// each state it hides, problems first ("1 failing · 4 live").
export function collapsedSummary(models: ReadonlyArray<Pick<ProjectCardModel, "status">>): string {
  const counts = new Map<ProjectStatus, number>();
  for (const m of models) counts.set(m.status, (counts.get(m.status) ?? 0) + 1);
  return FOLDED_ORDER.filter((s) => counts.get(s))
    .map((s) => `${counts.get(s)} ${FOLDED_WORD[s] ?? s}`)
    .join(" · ");
}
