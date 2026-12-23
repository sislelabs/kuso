import type { ProjectsPulse } from "@/features/projects";
import type { ProjectErrorSummary } from "@/features/services/api";
import { plural } from "@/lib/format";
import { SERVICE_STATUS, type ServiceStatus, type StatusTone } from "@/lib/status";
import type { FleetUptimeResponse } from "@/features/uptime/api";
import { servicePageHref } from "@/components/service/workspace/hrefs";
import type { ProjectCardModel } from "./projectCardModel";

export function projectErrorTotal(summary: ProjectErrorSummary | undefined): number | undefined {
  if (!summary) return undefined;
  return Object.values(summary.services).reduce((n, s) => n + s.occurrences, 0);
}

export interface AttentionItem {
  project: string;
  kind: "service" | "addon" | "build" | "domain";
  name: string;
  label: string;
  tone: StatusTone;
  pulse?: boolean;
  detail?: string;
  href: string;
}

const ATTENTION_RANK: Partial<Record<StatusTone, number>> = { danger: 0, warning: 1, progress: 2 };

// Services, addons and custom domains that need a human (failing, stuck,
// degraded, not answering), failed builds behind a running service, and services
// mid-deploy, worst first. Settled states (live,
// sleeping, stopped) never appear.
export function attentionItems(models: ReadonlyArray<ProjectCardModel>): AttentionItem[] {
  const items: AttentionItem[] = [];
  for (const m of models) {
    const page = `/projects/${encodeURIComponent(m.name)}`;
    for (const s of m.services) {
      if (s.failedBuild) {
        const href = `${page}?service=${encodeURIComponent(s.name)}&tab=deployments&build=${encodeURIComponent(s.failedBuild.buildId)}`;
        items.push({ project: m.name, kind: "build", name: s.name, label: "Build failed", tone: "warning", detail: s.failedBuild.text, href });
      }
      const meta = SERVICE_STATUS[s.status];
      if (ATTENTION_RANK[meta.tone] === undefined) continue;
      items.push({ project: m.name, kind: "service", name: s.name, ...meta, detail: s.detail, href: `${page}?service=${encodeURIComponent(s.name)}` });
    }
    for (const a of m.badAddons) {
      items.push({ project: m.name, kind: "addon", name: a.name, label: a.label, tone: a.tone, detail: a.detail, href: `${page}?addon=${encodeURIComponent(a.id)}&tab=overview` });
    }
    for (const d of m.badDomains) {
      items.push({ project: m.name, kind: "domain", name: d.host, label: d.text, tone: d.tone, href: `${servicePageHref(m.name, d.service, { tab: "settings" })}#domains` });
    }
  }
  return items.sort(
    (a, b) =>
      (ATTENTION_RANK[a.tone] ?? 9) - (ATTENTION_RANK[b.tone] ?? 9) ||
      a.project.localeCompare(b.project) ||
      a.name.localeCompare(b.name),
  );
}

export interface WallTitleInput {
  attention: ReadonlyArray<AttentionItem>;
  running: number;
  // Something runs in staging or a preview, which this page doesn't judge.
  elsewhere: boolean;
  // Whether "nothing is wrong" can be said: every service was checked and
  // every addon and custom domain read ("known"), still loading, or something couldn't be read.
  checks: "known" | "pending" | "unknown";
}

// wallTitle is the home page's one-line verdict on the whole fleet:
// problems win, then work in progress, then the all-clear.
export function wallTitle({ attention, running, elsewhere, checks }: WallTitleInput): string {
  const broken = attention.filter((a) => a.kind !== "build" && (a.tone === "danger" || a.tone === "warning"));
  if (broken.length > 0) {
    const services = broken.filter((a) => a.kind === "service").length;
    const addons = broken.filter((a) => a.kind === "addon").length;
    const domains = broken.length - services - addons;
    const parts = [services > 0 && plural(services, "service"), addons > 0 && plural(addons, "addon"), domains > 0 && plural(domains, "custom domain")].filter(Boolean);
    const what = parts.length > 2 ? `${parts.slice(0, -1).join(", ")} and ${parts[parts.length - 1]}` : parts.join(" and ");
    return `${what} ${broken.length === 1 ? "isn't" : "aren't"} ${domains === broken.length ? "working" : "healthy"}`;
  }
  if (checks === "pending") return "Projects";
  const moving = attention.filter((a) => a.tone === "progress").length;
  if (running === 0 && checks === "known") return elsewhere ? "Nothing runs in production" : "Nothing is running";
  const clear = checks === "known" ? "Everything is up" : "No problems found";
  const failedBuilds = attention.filter((a) => a.kind === "build").length;
  return [
    (checks === "known" || failedBuilds === 0) && clear,
    failedBuilds > 0 && `${plural(failedBuilds, "build")} failed`,
    moving > 0 && `${moving} ${moving === 1 ? "deploy" : "deploys"} in progress`,
  ]
    .filter(Boolean)
    .join(", ");
}

interface UptimeRead {
  data: FleetUptimeResponse | undefined;
  isError: boolean;
}

export type DomainsRead = WallTitleInput["checks"];

// domainsRead: a fleet without custom domains needs no answer.
export function domainsRead(models: ReadonlyArray<Pick<ProjectCardModel, "domainsUnread">>, isError: boolean): DomainsRead {
  if (!models.some((m) => m.domainsUnread)) return "known";
  return isError ? "unknown" : "pending";
}

// fleetChecks says how much an empty attention list proves.
export function fleetChecks(uptime: UptimeRead, addonsUnknown: boolean, unproven: readonly string[], domains: DomainsRead = "known"): WallTitleInput["checks"] {
  if (uptime.isError || addonsUnknown || domains === "unknown") return "unknown";
  if (!uptime.data || domains === "pending") return "pending";
  return unproven.length > 0 ? "unknown" : "known";
}

const NOT_UP: ReadonlySet<ServiceStatus> = new Set(["stopped", "not_deployed", "unknown"]);

export function hasRunning(m: Pick<ProjectCardModel, "services">): boolean {
  return m.services.some((s) => !NOT_UP.has(s.status));
}

const serviceName = (project: string, service: string) => (project === service ? project : `${project} / ${service}`);

function nameSome(names: readonly string[]): string {
  const shown = names.slice(0, 3).join(", ");
  return names.length > 3 ? `${shown} and ${names.length - 3} more` : shown;
}

// unprovenHealth lists what was read and still doesn't tell whether
// everything is up, one sentence each.
export function unprovenHealth(models: ReadonlyArray<ProjectCardModel>, uptime: FleetUptimeResponse | undefined): string[] {
  const out: string[] = [];
  const unknown = models.flatMap((m) => m.services.filter((s) => s.status === "unknown").map((s) => ({ name: serviceName(m.name, s.name), detail: s.detail })));
  if (unknown.length === 1 && unknown[0].detail) out.push(`The state of ${unknown[0].name} isn't known: ${unknown[0].detail.charAt(0).toLowerCase()}${unknown[0].detail.slice(1)}.`);
  else if (unknown.length > 0) out.push(`The state of ${nameSome(unknown.map((u) => u.name))} isn't known.`);
  if (uptime && !uptime.enabled) {
    if (models.some(hasRunning)) out.push("Uptime checks are off, so an app that runs but doesn't answer wouldn't show here.");
  } else if (uptime) {
    const named = new Set(unknown.map((u) => u.name));
    const old = Object.entries(uptime.projects)
      .flatMap(([project, checks]) => checks.filter((c) => c.stale && c.state === "up").map((c) => serviceName(project, c.service)))
      .filter((n) => !named.has(n));
    if (old.length > 0) out.push(`The uptime check of ${nameSome(old)} hasn't run lately, so it may no longer answer.`);
  }
  const domains = models.flatMap((m) => m.unknownDomains);
  if (domains.length > 0) out.push(`It isn't known whether ${nameSome(domains)} ${domains.length === 1 ? "answers" : "answer"}: the DNS or certificate check has no result yet.`);
  const outside = models.filter((m) => m.runsOutsideProduction && !hasRunning(m)).map((m) => m.name);
  if (outside.length > 0) out.push(`${nameSome(outside)} ${outside.length === 1 ? "runs" : "run"} only in staging or previews, which aren't checked here.`);
  return out;
}

// unreadNote names what the title couldn't take into account.
export function unreadNote(uptime: Pick<UptimeRead, "isError">, addonsUnknown: boolean, domains: DomainsRead = "known"): string | null {
  const parts = [uptime.isError && "uptime checks", addonsUnknown && "addon status", domains === "unknown" && "custom domain status"].filter(Boolean);
  const missing = parts.length > 2 ? `${parts.slice(0, -1).join(", ")} and ${parts[parts.length - 1]}` : parts.join(" and ");
  return missing ? `Couldn't read ${missing}, so a problem there wouldn't show here.` : null;
}

// lastDeployedProject is the production deploy the wall mentions: one
// project, not a feed of every env that rolled with it.
export function lastDeployedProject(
  models: ReadonlyArray<Pick<ProjectCardModel, "name" | "lastDeployAt">>,
): { name: string; at: string } | undefined {
  let best: { name: string; at: string } | undefined;
  for (const m of models) {
    if (!m.lastDeployAt) continue;
    if (!best || Date.parse(m.lastDeployAt) > Date.parse(best.at)) best = { name: m.name, at: m.lastDeployAt };
  }
  return best;
}

// latestFleetDeploy is the "latest" the deploys tile names. Once the pulse
// has loaded it must come from the same deploys the tile counts: the
// rollout fallback also moves on restarts and config changes.
export function latestFleetDeploy(
  pulse: Pick<ProjectsPulse, "deploys"> | undefined,
  fallback: { name: string; at: string } | undefined,
): { name: string; at: string } | undefined {
  if (!pulse) return fallback;
  const d = pulse.deploys[0];
  return d ? { name: d.project, at: d.at } : undefined;
}
