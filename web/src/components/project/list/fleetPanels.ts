"use client";

import { useCallback, useEffect, useMemo, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { api } from "@/lib/api-client";
import { getFleetVulns, vulnKeys, type VulnImageReport, type VulnMode } from "@/features/vulns";
import { summarizeUptime, uptimeProblem, type FleetUptimeResponse } from "@/features/uptime";
import type { ProjectSummaryItem } from "@/features/projects";
import { backupVerdict, type AddonBackupCoverage, type BackupHealthLike, type BackupVerdict } from "@/components/health/backupCoverage";

export type PanelKey = "running" | "requests" | "errors" | "capacity" | "deploys" | "cves" | "uptime" | "backups" | "insights";

export interface PanelDef {
  key: PanelKey;
  label: string;
  hint: string;
  adminOnly?: boolean;
}

export const PANELS: readonly PanelDef[] = [
  { key: "running", label: "Projects", hint: "Live, sleeping and stopped projects" },
  { key: "requests", label: "Requests", hint: "Requests in the last 24h" },
  { key: "errors", label: "Errors", hint: "Errors in the last 24h" },
  { key: "capacity", label: "Memory & CPU", hint: "What the servers are using" },
  { key: "deploys", label: "Deploys", hint: "Deploys in the last 24h" },
  { key: "cves", label: "CVEs", hint: "Critical and high CVEs in running images" },
  { key: "uptime", label: "Uptime", hint: "Uptime checks that are passing" },
  { key: "backups", label: "Backups", hint: "Addons with a working scheduled backup", adminOnly: true },
  { key: "insights", label: "Insights link", hint: "Open the cluster overview" },
];

export const DEFAULT_PANELS: readonly PanelKey[] = ["running", "requests", "errors", "capacity", "deploys", "cves", "insights"];

const KEY = "kuso.home.panels";

function parse(raw: string | null): PanelKey[] {
  if (!raw) return [...DEFAULT_PANELS];
  try {
    const v: unknown = JSON.parse(raw);
    if (!Array.isArray(v)) return [...DEFAULT_PANELS];
    return PANELS.map((p) => p.key).filter((k) => v.includes(k));
  } catch {
    return [...DEFAULT_PANELS];
  }
}

// Per-browser panel choice. Read after mount so the static-export
// prerender and the first client render agree.
export function usePanelPrefs(): [PanelKey[], (next: PanelKey[]) => void] {
  const [panels, setPanels] = useState<PanelKey[]>([...DEFAULT_PANELS]);
  useEffect(() => {
    try {
      setPanels(parse(window.localStorage.getItem(KEY)));
    } catch {
      // Storage blocked: defaults are fine.
    }
  }, []);
  const update = useCallback((next: PanelKey[]) => {
    const ordered = PANELS.map((p) => p.key).filter((k) => next.includes(k));
    setPanels(ordered);
    try {
      window.localStorage.setItem(KEY, JSON.stringify(ordered));
    } catch {
      // Not persisted; still applied for this visit.
    }
  }, []);
  return [panels, update];
}

export interface FleetVulns {
  /** Images running in a production env (a digest shared with staging counts here). */
  production: ProdVulns;
  /** Staging and preview images plus addons. */
  other: { critical: number; high: number };
  /** The production image with the most critical, then high, CVEs. */
  worst?: { label: string; href: string; critical: number; high: number };
  /** Per-project split, for the Insights security table. */
  byProject: Map<string, ProjectVulns>;
  /** Images whose latest scan failed: their CVEs are unknown. */
  failedScans: { project: string; name: string; href?: string; error?: string }[];
  /** Instance scan mode; "off" explains why nothing is scanned. */
  mode?: VulnMode;
}

export interface ProdVulns {
  critical: number;
  high: number;
  /** Scanned production images. */
  images: number;
  /** Production images with no finished scan (none yet, running, failed, or scanning off). */
  unscanned: number;
}

export type ProdVerdict = "findings" | "clean" | "partial" | "unscanned";

// Only a scan can make production clean: no scanned image means unknown,
// not zero.
export function prodVerdict(p: Pick<ProdVulns, "critical" | "high" | "images" | "unscanned">): ProdVerdict {
  if (p.critical + p.high > 0) return "findings";
  if (p.images === 0) return "unscanned";
  return p.unscanned > 0 ? "partial" : "clean";
}

export interface ProjectVulns {
  critical: number;
  high: number;
  fixable: number;
  otherCritical: number;
  otherHigh: number;
  images: number;
  unscanned: number;
  /** Oldest production scan, ISO: how stale the picture is. */
  oldestScan?: string;
  worst?: { label: string; href: string; critical: number };
}

function imageHref(im: VulnImageReport): string | undefined {
  if (!im.project) return undefined;
  const p = encodeURIComponent(im.project);
  if (im.ownerKind === "service" && im.service) return `/projects/${p}?service=${encodeURIComponent(im.service)}&tab=vulnerabilities`;
  if (im.ownerKind === "addon" && im.addon) return `/projects/${p}?addon=${encodeURIComponent(im.addon)}&tab=vulnerabilities`;
  return `/projects/${p}`;
}

function isProduction(im: VulnImageReport): boolean {
  return im.ownerKind === "service" && im.env === "production";
}

// summarizeVulns counts each image digest once: one image running in
// several envs is one set of CVEs to fix, not several.
export function summarizeVulns(images: readonly VulnImageReport[]): FleetVulns {
  const out: FleetVulns = { production: { critical: 0, high: 0, images: 0, unscanned: 0 }, other: { critical: 0, high: 0 }, byProject: new Map(), failedScans: [] };
  const newProject = (): ProjectVulns => ({ critical: 0, high: 0, fixable: 0, otherCritical: 0, otherHigh: 0, images: 0, unscanned: 0 });
  for (const im of images) {
    if (im.scan?.status === "failed" && im.project) {
      out.failedScans.push({ project: im.project, name: im.service ?? im.addon ?? im.workload ?? im.imageRef, href: imageHref(im), error: im.scan.error });
    }
  }
  const scanned = images.filter((im) => im.scan?.status === "succeeded");
  const prodDigests = new Set(scanned.filter(isProduction).map((im) => im.digest));
  const unscannedSeen = new Set<string>();
  for (const im of images) {
    if (!isProduction(im) || prodDigests.has(im.digest)) continue;
    if (!unscannedSeen.has(im.digest)) {
      unscannedSeen.add(im.digest);
      out.production.unscanned++;
    }
    if (im.project && !unscannedSeen.has(`${im.project}|${im.digest}`)) {
      unscannedSeen.add(`${im.project}|${im.digest}`);
      let pv = out.byProject.get(im.project);
      if (!pv) {
        pv = newProject();
        out.byProject.set(im.project, pv);
      }
      pv.unscanned++;
    }
  }
  const seen = new Set<string>();
  let worstScore = 0;
  for (const im of scanned) {
    const c = im.scan!.counts;
    const prod = prodDigests.has(im.digest);
    if (prod && isProduction(im)) {
      const score = c.critical * 1000 + c.high;
      const href = imageHref(im);
      if (score > worstScore && href) {
        worstScore = score;
        const name = im.service ?? "";
        out.worst = { label: name && name !== im.project ? `${im.project} / ${name}` : (im.project ?? ""), href, critical: c.critical, high: c.high };
      }
    }
    // Per project: one row per digest within the project, so a digest
    // shared by two projects shows on both.
    if (im.project) {
      const pkey = `${im.project}|${im.digest}`;
      if (!seen.has(pkey)) {
        seen.add(pkey);
        let pv = out.byProject.get(im.project);
        if (!pv) {
          pv = newProject();
          out.byProject.set(im.project, pv);
        }
        if (prod) {
          pv.critical += c.critical;
          pv.high += c.high;
          pv.fixable += c.fixableCritical + c.fixableHigh;
          pv.images++;
          const at = im.scan!.finishedAt;
          if (at && (!pv.oldestScan || at < pv.oldestScan)) pv.oldestScan = at;
          const href = imageHref(im);
          if (href && c.critical > (pv.worst?.critical ?? 0)) pv.worst = { label: im.service ?? im.project, href, critical: c.critical };
        } else {
          pv.otherCritical += c.critical;
          pv.otherHigh += c.high;
        }
      }
    }
    if (seen.has(im.digest)) continue;
    seen.add(im.digest);
    const bucket = prod ? out.production : out.other;
    bucket.critical += c.critical;
    bucket.high += c.high;
    if (prod) out.production.images++;
  }
  return out;
}

// A fleet read. `failed`: the last request failed, so `data` is missing or
// from before it.
export interface FleetRead<T> {
  data: T | undefined;
  failed: boolean;
}

export function useFleetVulns(enabled: boolean): FleetRead<FleetVulns> {
  const q = useQuery({
    queryKey: vulnKeys.fleet,
    queryFn: getFleetVulns,
    enabled,
    refetchInterval: 5 * 60_000,
    staleTime: 60_000,
    retry: false,
  });
  const data = useMemo(() => (enabled && q.data ? { ...summarizeVulns(q.data.images), mode: q.data.mode } : undefined), [enabled, q.data]);
  return { data, failed: enabled && q.isError };
}

export interface FleetUptime {
  /** false when the checker is off instance-wide */
  enabled: boolean;
  up: number;
  checked: number;
  /** checks that are down or failing */
  bad: { project: string; service: string }[];
}

export function summarizeFleetUptime(
  r: FleetUptimeResponse,
  summary: readonly Pick<ProjectSummaryItem, "project" | "environments">[] | undefined,
): FleetUptime {
  const rolledOut = new Map(
    (summary ?? []).flatMap((p) => p.environments.map((e) => [e.metadata.name, e.status?.rolloutCompletedAt] as const)),
  );
  const all = Object.entries(r.projects).flatMap(([project, services]) => services.map((s) => ({ ...s, project })));
  const bad = all.filter((s) => {
    const problem = uptimeProblem(s, rolledOut.get(s.env));
    return problem !== undefined && problem.kind !== "unknown";
  });
  const { up } = summarizeUptime(all.filter((s) => !s.stale));
  return { enabled: r.enabled, up, checked: up + bad.length, bad: bad.map((s) => ({ project: s.project, service: s.service })) };
}

interface BackupHealthResp extends BackupHealthLike {
  // Absent on servers that don't report it.
  checkedAt?: string;
}

export interface FleetBackups extends AddonBackupCoverage {
  controlPlaneHealthy: boolean;
  volumesFailing: number;
  keys: BackupVerdict["keys"];
  // Some addons could not be read, so the counts are a lower bound.
  partial: boolean;
  checkedAt?: string;
}

// Shares SettingsOverview's query key, so the two make one request.
export function useFleetBackups(enabled: boolean): FleetRead<FleetBackups> {
  const q = useQuery({
    queryKey: ["admin", "backup-health"],
    queryFn: () => api<BackupHealthResp>("/api/admin/backup-health"),
    staleTime: 60_000,
    enabled,
  });
  const data = useMemo(() => {
    if (!enabled || !q.data) return undefined;
    const v = backupVerdict(q.data);
    return {
      ...v.coverage,
      controlPlaneHealthy: v.controlPlaneHealthy,
      volumesFailing: v.volumesFailing,
      keys: v.keys,
      partial: !v.complete,
      checkedAt: q.data.checkedAt,
    };
  }, [enabled, q.data]);
  return { data, failed: enabled && q.isError };
}
