import type { ProjectsPulse } from "@/features/projects";
import type { ProjectErrorSummary } from "@/features/services/api";
import { plural } from "@/lib/format";
import { SERVICE_STATUS, type StatusTone } from "@/lib/status";
import type { FleetUptimeResponse } from "@/features/uptime/api";
import type { ProjectCardModel } from "./projectCardModel";

export function projectErrorTotal(summary: ProjectErrorSummary | undefined): number | undefined {
  if (!summary) return undefined;
  return Object.values(summary.services).reduce((n, s) => n + s.occurrences, 0);
}

export interface AttentionItem {
  project: string;
  kind: "service" | "addon" | "build";
  name: string;
  label: string;
  tone: StatusTone;
  pulse?: boolean;
  detail?: string;
  href: string;
}

const ATTENTION_RANK: Partial<Record<StatusTone, number>> = { danger: 0, warning: 1, progress: 2 };

// Services and addons that need a human (failing, stuck, degraded, not
// answering), failed builds behind a running service, and services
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
  // Whether "nothing is wrong" can be said: every service was checked and
  // every addon read ("known"), still loading, or something couldn't be read.
  checks: "known" | "pending" | "unknown";
}

// wallTitle is the home page's one-line verdict on the whole fleet:
// problems win, then work in progress, then the all-clear.
export function wallTitle({ attention, running, checks }: WallTitleInput): string {
  const broken = attention.filter((a) => a.kind !== "build" && (a.tone === "danger" || a.tone === "warning"));
  if (broken.length > 0) {
    const services = broken.filter((a) => a.kind === "service").length;
    const addons = broken.length - services;
    const what = [services > 0 && plural(services, "service"), addons > 0 && plural(addons, "addon")].filter(Boolean).join(" and ");
    return `${what} ${broken.length === 1 ? "isn't" : "aren't"} healthy`;
  }
  if (checks === "pending") return "Projects";
  const moving = attention.filter((a) => a.tone === "progress").length;
  if (running === 0) return "Nothing is running";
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

// fleetChecks says how much an empty attention list proves.
export function fleetChecks(uptime: UptimeRead, addonsUnknown: boolean): WallTitleInput["checks"] {
  if (uptime.isError || addonsUnknown) return "unknown";
  if (!uptime.data) return "pending";
  if (!uptime.data.enabled) return "unknown";
  return Object.values(uptime.data.projects).some((checks) => checks.some((c) => c.stale)) ? "unknown" : "known";
}

// unreadNote names what the title couldn't take into account.
export function unreadNote(uptime: Pick<UptimeRead, "isError">, addonsUnknown: boolean): string | null {
  const missing = [uptime.isError && "uptime checks", addonsUnknown && "addon status"].filter(Boolean).join(" and ");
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
