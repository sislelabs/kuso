"use client";

import { useArrowGrid, useArrowGridShortcuts } from "@/lib/use-arrow-grid";
import { useCallback, useEffect, useMemo, useState } from "react";
import { useRouter } from "next/navigation";
import { ArrowUpRight, Box, ChevronDown, ExternalLink, Folder, Pause, Power, SearchX, Settings, Star } from "lucide-react";
import { useNodes } from "@/features/cluster";
import {
  useProjectsPulse,
  useProjectsSummary,
  useStartProject,
  useStopProject,
  type ProjectSummaryItem,
} from "@/features/projects";
import { useCan, Perms } from "@/features/auth";
import { ERRORS_UNAVAILABLE, useFleetErrorSummaries } from "@/features/errors";
import { projectUptimeOf, useFleetUptimeChecks } from "@/features/uptime";
import { projectDomainsOf, useFleetDomains } from "@/features/projects/liveDomain";
import { useMediaQuery } from "@/components/project/useMediaQuery";
import { Callout } from "@/components/ui/callout";
import { useProjectPrefs, useSetProjectPref } from "@/features/userprefs";
import { ConfirmDialog } from "@/components/shared/ConfirmDialog";
import { CanvasContextMenu, type ContextMenuEntry } from "@/components/canvas/CanvasContextMenu";
import { cn } from "@/lib/utils";
import type { KusoProject } from "@/types/projects";
import { attentionItems, domainsRead, fleetChecks, hasRunning, lastDeployedProject, projectErrorTotal, unprovenHealth, unreadNote, wallTitle } from "./fleetModel";
import { ProjectTile } from "./ProjectTile";
import { FleetStrip, ProblemList, type FleetStripCapacity } from "./WallSummary";
import { summarizeFleetUptime, useFleetBackups, useFleetVulns, usePanelPrefs } from "./fleetPanels";
import type { ProjectCardActions } from "./ProjectCardMenu";
import { ProjectsToolbar } from "./ProjectsToolbar";
import { useFleetCost } from "@/features/needs";
import {
  buildCardModel,
  collapsedSummary,
  matchesQuery,
  matchesStatus,
  type ProjectCardModel,
  type StatusFilter,
} from "./projectCardModel";
import { useListPrefs } from "./useListPrefs";

interface Entry {
  model: ProjectCardModel;
  starred: boolean;
  folder: string;
}

const COLLAPSED_KEY = "kuso.projects.collapsed";

// Folded groups survive a reload (per browser). Read after mount so the
// static prerender and first client render agree.
function useCollapsedSections(): [ReadonlySet<string>, (key: string) => void] {
  const [collapsed, setCollapsed] = useState<ReadonlySet<string>>(new Set());
  useEffect(() => {
    try {
      const v: unknown = JSON.parse(window.localStorage.getItem(COLLAPSED_KEY) ?? "[]");
      if (Array.isArray(v)) setCollapsed(new Set(v.filter((x): x is string => typeof x === "string")));
    } catch {
      // Storage blocked or malformed: everything open.
    }
  }, []);
  const toggle = useCallback((key: string) => {
    setCollapsed((prev) => {
      const next = new Set(prev);
      if (!next.delete(key)) next.add(key);
      try {
        window.localStorage.setItem(COLLAPSED_KEY, JSON.stringify([...next]));
      } catch {
        // Not persisted; still toggles for this visit.
      }
      return next;
    });
  }, []);
  return [collapsed, toggle];
}

const EMPTY_COUNTS: Record<StatusFilter, number> = { all: 0, live: 0, failing: 0, building: 0, maintenance: 0, sleeping: 0, stopped: 0 };

// ProjectsList renders the toolbar + grouped grid. Every card's health
// comes from ONE batched /api/projects/summary poll (not a per-card
// fan-out).
export function ProjectsList({
  projects,
  header,
  intro,
}: {
  projects: ReadonlyArray<KusoProject>;
  // The page header: the fleet's verdict as the title, the summary under it.
  header: (title: React.ReactNode, description: React.ReactNode) => React.ReactNode;
  // Shown under the header, after the problems on a phone.
  intro?: React.ReactNode;
}) {
  const router = useRouter();
  // Only instance admins manage settings. services:write is project-scoped
  // and never in the session perm set useCan checks, so settings:admin is
  // the honest instance-level gate for stop/start too; the server still
  // enforces the project role.
  const canManage = useCan(Perms.SettingsAdmin);
  const stopProject = useStopProject();
  const startProject = useStartProject();
  const [confirmStop, setConfirmStop] = useState<{ name: string; count: number } | null>(null);
  const [cardMenu, setCardMenu] = useState<{ x: number; y: number; items: ContextMenuEntry[] } | null>(null);
  const [query, setQuery] = useState("");
  const [prefs, setPrefs] = useListPrefs();
  const [collapsed, toggleSection] = useCollapsedSections();
  useArrowGridShortcuts();

  const { byProject } = useProjectPrefs();
  const setPref = useSetProjectPref();
  const summaryQuery = useProjectsSummary();
  const fleetCost = useFleetCost();
  const costByProject = useMemo(() => {
    const m = new Map<string, string>();
    if (fleetCost.data?.priced) for (const c of fleetCost.data.projects) m.set(c.project, c.text);
    return m;
  }, [fleetCost.data]);
  const summaryByName = useMemo(() => {
    const m = new Map<string, ProjectSummaryItem>();
    for (const item of summaryQuery.data ?? []) m.set(item.project.metadata.name, item);
    return m;
  }, [summaryQuery.data]);

  const knownFolders = useMemo(
    () =>
      Array.from(new Set(Array.from(byProject.values()).map((p) => p.folder).filter((f): f is string => !!f))).sort(
        (a, b) => a.localeCompare(b),
      ),
    [byProject],
  );

  const uptimeQuery = useFleetUptimeChecks();
  const domainsQuery = useFleetDomains();
  const phone = useMediaQuery("(max-width: 639px)");

  // Models rebuild only when the summary data / prefs actually change
  // (structural sharing keeps refs stable across identical polls).
  const entries = useMemo<Entry[]>(
    () =>
      projects.map((p) => {
        const pref = byProject.get(p.metadata.name);
        return {
          model: buildCardModel(p, summaryByName.get(p.metadata.name), projectUptimeOf(uptimeQuery.data, p.metadata.name), projectDomainsOf(domainsQuery.data, p.metadata.name)),
          starred: pref?.starred ?? false,
          folder: pref?.folder ?? "",
        };
      }),
    [projects, byProject, summaryByName, uptimeQuery.data, domainsQuery.data],
  );

  const fleetErrors = useFleetErrorSummaries();
  const errorsUnavailable = fleetErrors.unavailable;

  const fleet = useMemo(() => {
    const models = entries.map((e) => e.model);
    let errors: number | undefined;
    let top: { name: string; count: number } | undefined;
    for (const m of models) {
      const n = projectErrorTotal(fleetErrors.byProject.get(m.name));
      if (n === undefined) continue;
      errors = (errors ?? 0) + n;
      if (n > 0 && (!top || n > top.count)) top = { name: m.name, count: n };
    }
    const attention = attentionItems(models);
    return {
      attention,
      errors,
      top,
      live: models.filter((m) => m.status === "live").length,
      rest: collapsedSummary(models.filter((m) => m.status !== "live")),
      running: models.filter(hasRunning).length,
      elsewhere: models.some((m) => m.runsOutsideProduction),
      addonsUnknown: models.some((m) => m.addonsUnknown),
      domains: domainsRead(models, domainsQuery.isError),
      memBytes: models.reduce((n, m) => n + (m.metrics?.memBytes ?? 0), 0),
      cpuMillicores: models.reduce((n, m) => n + (m.metrics?.cpuMillicores ?? 0), 0),
      lastDeploy: lastDeployedProject(models),
    };
  }, [entries, fleetErrors.byProject, domainsQuery.isError]);

  const [panels, setPanels] = usePanelPrefs();
  const vulns = useFleetVulns(panels.includes("cves"));
  const uptime = useMemo(
    () => ({ data: uptimeQuery.data ? summarizeFleetUptime(uptimeQuery.data, summaryQuery.data) : undefined, failed: uptimeQuery.isError }),
    [uptimeQuery.data, uptimeQuery.isError, summaryQuery.data],
  );
  const unproven = useMemo(() => unprovenHealth(entries.map((e) => e.model), uptimeQuery.data), [entries, uptimeQuery.data]);
  const checks = fleetChecks(uptimeQuery, fleet.addonsUnknown, unproven, fleet.domains);
  const backups = useFleetBackups(canManage && panels.includes("backups")).data;
  const pulse = useProjectsPulse();
  // Node usage is admin-only; it shares ServersPopover's query so the
  // top bar and the strip make one request between them.
  const nodes = useNodes({ poll: true });
  const capacity = useMemo((): FleetStripCapacity | undefined => {
    const list = nodes.data;
    if (list && list.some((n) => (n.memUsageBytes ?? 0) > 0)) {
      return {
        label: list.length === 1 ? "1 server" : `${list.length} servers`,
        memUsed: list.reduce((s, n) => s + (n.memUsageBytes ?? 0), 0),
        memTotal: list.reduce((s, n) => s + (n.memCapacityBytes ?? 0), 0),
        cpuUsedMilli: list.reduce((s, n) => s + (n.cpuUsageMilli ?? 0), 0),
        cpuTotalMilli: list.reduce((s, n) => s + (n.cpuCapacityMilli ?? 0), 0),
      };
    }
    if (fleet.memBytes <= 0) return undefined;
    return { label: "used by apps", memUsed: fleet.memBytes, cpuUsedMilli: fleet.cpuMillicores };
  }, [nodes.data, fleet.memBytes, fleet.cpuMillicores]);

  const counts = useMemo(() => {
    if (!summaryQuery.data) return null;
    const c = { ...EMPTY_COUNTS, all: entries.length };
    for (const e of entries) {
      const s = e.model.status;
      if (s in c) c[s as Exclude<StatusFilter, "all">]++;
    }
    return c;
  }, [entries, summaryQuery.data]);

  const visible = useMemo(() => {
    const filtered = entries.filter((e) => matchesQuery(e.model, query) && matchesStatus(e.model, prefs.status));
    const byName = (a: Entry, b: Entry) => a.model.name.localeCompare(b.model.name);
    if (prefs.sort === "name") return filtered.sort(byName);
    const ts = (e: Entry) => (e.model.lastDeployAt ? Date.parse(e.model.lastDeployAt) : 0);
    return filtered.sort((a, b) => ts(b) - ts(a) || byName(a, b));
  }, [entries, query, prefs.status, prefs.sort]);

  const filtersActive = query.trim() !== "" || prefs.status !== "all";
  const clearFilters = () => {
    setQuery("");
    setPrefs({ status: "all" });
  };

  const actionsFor = (e: Entry): ProjectCardActions => ({
    canManage,
    canStop: canManage,
    powerPending: stopProject.isPending || startProject.isPending,
    knownFolders,
    folder: e.folder,
    onMoveToFolder: (folder) => setPref.mutate({ project: e.model.name, starred: e.starred, folder }),
    onStart: () => startProject.mutate(e.model.name),
    onRequestStop: () => setConfirmStop({ name: e.model.name, count: e.model.allServiceCount }),
  });

  const contextItems = (e: Entry): ContextMenuEntry[] => {
    const m = e.model;
    const items: ContextMenuEntry[] = [
      {
        id: "header",
        kind: "header",
        label: m.name,
        subtitle: `${m.serviceCount} service${m.serviceCount === 1 ? "" : "s"}`,
        icon: Box,
      },
      { id: "open", label: "Open project", icon: ArrowUpRight, onSelect: () => router.push(`/projects/${m.name}`) },
    ];
    if (m.publicURL) {
      const url = m.publicURL;
      items.push({ id: "open-url", label: "Visit site", icon: ExternalLink, onSelect: () => window.open(url, "_blank", "noopener") });
    }
    items.push({ id: "sep1", kind: "separator" });
    items.push({
      id: "star",
      label: e.starred ? "Unstar" : "Star",
      icon: Star,
      onSelect: () => setPref.mutate({ project: m.name, starred: !e.starred, folder: e.folder }),
    });
    if (canManage && m.allServiceCount > 0) {
      items.push(
        m.status === "stopped"
          ? { id: "start", label: "Start project", icon: Power, onSelect: () => startProject.mutate(m.name) }
          : {
              id: "stop",
              label: "Stop project…",
              icon: Pause,
              destructive: true,
              onSelect: () => setConfirmStop({ name: m.name, count: m.allServiceCount }),
            },
      );
    }
    if (canManage) {
      items.push({ id: "sep2", kind: "separator" });
      items.push({ id: "settings", label: "Project settings", icon: Settings, onSelect: () => router.push(`/projects/${m.name}/settings`) });
    }
    return items;
  };

  const renderGrid = (items: ReadonlyArray<Entry>) => (
    <CardGrid>
      {items.map((e) => (
        <ProjectTile
          key={e.model.name}
          heading={hasSections ? "h3" : "h2"}
          model={e.model}
          errors={fleetErrors.byProject.get(e.model.name)}
          cost={costByProject.get(e.model.name)}
          starred={e.starred}
          onToggleStar={() => setPref.mutate({ project: e.model.name, starred: !e.starred, folder: e.folder })}
          actions={actionsFor(e)}
          onContextMenu={(ev) => {
            ev.preventDefault();
            setCardMenu({ x: ev.clientX, y: ev.clientY, items: contextItems(e) });
          }}
        />
      ))}
    </CardGrid>
  );

  // Starred pins to the top (only there, not also in its folder), then
  // folders alphabetically, then everything unfiled.
  const starred = visible.filter((e) => e.starred);
  const rest = visible.filter((e) => !e.starred);
  const folderNames = Array.from(new Set(rest.map((e) => e.folder).filter((f) => f !== ""))).sort((a, b) =>
    a.localeCompare(b),
  );
  const unfiled = rest.filter((e) => e.folder === "");
  const hasSections = starred.length > 0 || folderNames.length > 0;

  const problems = summaryQuery.data && <ProblemList items={fleet.attention} />;

  return (
    <>
      {header(
        <span className="block pb-1 font-display text-[28px] font-semibold leading-[1.1] tracking-[-0.01em] [font-stretch:108%] sm:text-[34px]">
          {summaryQuery.data
            ? wallTitle({
                attention: fleet.attention,
                running: fleet.running,
                elsewhere: fleet.elsewhere,
                checks,
              })
            : "Projects"}
        </span>,
        summaryQuery.data ? [unreadNote(uptimeQuery, fleet.addonsUnknown, fleet.domains), ...unproven].filter(Boolean).join(" ") || null : null,
      )}
      {phone && problems}
      {intro}
      {summaryQuery.data && (
        <FleetStrip
          panels={panels}
          onPanels={setPanels}
          isAdmin={canManage}
          vulns={vulns}
          uptime={uptime}
          backups={backups}
          live={fleet.live}
          rest={fleet.rest}
          errors={fleet.errors}
          errorsFailed={fleetErrors.failed}
          errorsStale={fleetErrors.stale}
          topErrorProject={fleet.top}
          pulse={pulse.data}
          loading={pulse.isPending || (nodes.canRead && nodes.isPending)}
          capacity={capacity}
          fallbackLastDeploy={fleet.lastDeploy}
        />
      )}
      {!phone && problems}
      <ProjectsToolbar
        query={query}
        onQuery={setQuery}
        status={prefs.status}
        onStatus={(status) => setPrefs({ status })}
        counts={counts}
        sort={prefs.sort}
        onSort={(sort) => setPrefs({ sort })}
      />

      {errorsUnavailable && (
        <Callout tone="neutral" className="mb-5 py-2 text-[13px] text-[var(--text-secondary)]">
          {ERRORS_UNAVAILABLE}, so cards show no error counts. That doesn&apos;t mean no errors; upgrade kuso to count them.
        </Callout>
      )}

      {visible.length === 0 ? (
        <div className="flex flex-col items-center rounded-xl border border-dashed border-[var(--border-default)] bg-[var(--bg-secondary)]/60 px-6 py-14 text-center">
          <SearchX className="h-6 w-6 text-[var(--text-tertiary)]" aria-hidden />
          <p className="mt-3 text-sm font-medium text-[var(--text-primary)]">No projects match</p>
          <p className="mt-1 max-w-sm text-[13px] text-[var(--text-secondary)]">
            {query.trim() ? (
              <>
                Nothing matches <span className="font-mono">{query.trim()}</span>
                {prefs.status !== "all" ? " with this status filter" : ""}.
              </>
            ) : (
              "No project is in this state right now."
            )}
          </p>
          {filtersActive && (
            <button
              type="button"
              onClick={clearFilters}
              className="mt-4 inline-flex h-8 items-center rounded-md border border-[var(--border-subtle)] px-3 text-xs font-medium text-[var(--text-primary)] outline-none hover:bg-[var(--bg-tertiary)] focus-visible:ring-2 focus-visible:ring-[var(--ring)]"
            >
              Clear filters
            </button>
          )}
        </div>
      ) : !hasSections ? (
        renderGrid(visible)
      ) : (
        <div className="space-y-9">
          {starred.length > 0 && (
            <Section
              icon={<Star className="h-3.5 w-3.5 fill-current text-[var(--warning)]" />}
              label="Starred"
              items={starred}
              open={!collapsed.has("starred")}
              onToggle={() => toggleSection("starred")}
            >
              {renderGrid(starred)}
            </Section>
          )}
          {folderNames.map((f) => {
            const items = rest.filter((e) => e.folder === f);
            return (
              <Section
                key={f}
                icon={<Folder className="h-3.5 w-3.5" />}
                label={f}
                items={items}
                open={!collapsed.has(`folder:${f}`)}
                onToggle={() => toggleSection(`folder:${f}`)}
              >
                {renderGrid(items)}
              </Section>
            );
          })}
          {unfiled.length > 0 && (
            <Section
              label="Other projects"
              items={unfiled}
              muted
              open={!collapsed.has("unfiled")}
              onToggle={() => toggleSection("unfiled")}
            >
              {renderGrid(unfiled)}
            </Section>
          )}
        </div>
      )}

      <ConfirmDialog
        open={confirmStop !== null}
        title="Stop project"
        destructive
        confirmLabel="Stop project"
        typeToConfirm={confirmStop?.name}
        pending={stopProject.isPending}
        body={
          confirmStop ? (
            <p>
              This stops all {confirmStop.count} service{confirmStop.count === 1 ? "" : "s"} in{" "}
              <span className="font-mono text-[var(--text-primary)]">{confirmStop.name}</span>. Public services return a 503 and workers stop
              processing until you start it again.
            </p>
          ) : null
        }
        onConfirm={() => {
          if (confirmStop) stopProject.mutate(confirmStop.name);
          setConfirmStop(null);
        }}
        onCancel={() => setConfirmStop(null)}
      />
      <CanvasContextMenu
        open={cardMenu !== null}
        x={cardMenu?.x ?? 0}
        y={cardMenu?.y ?? 0}
        items={cardMenu?.items ?? []}
        onClose={() => setCardMenu(null)}
      />
    </>
  );
}

function Section({
  icon,
  label,
  items,
  muted,
  open,
  onToggle,
  children,
}: {
  icon?: React.ReactNode;
  label: string;
  items: ReadonlyArray<Entry>;
  muted?: boolean;
  open: boolean;
  onToggle: () => void;
  children: React.ReactNode;
}) {
  const names = items.map((e) => e.model.name);
  const shown = names.slice(0, 4).join(", ");
  const summary = collapsedSummary(items.map((e) => e.model));
  return (
    <section>
      <button
        type="button"
        onClick={onToggle}
        aria-expanded={open}
        className={cn(
          "group/sec mb-3 flex w-full items-center gap-2 rounded-sm text-[13px] font-medium outline-none focus-visible:ring-2 focus-visible:ring-[var(--ring)]",
          muted ? "text-[var(--text-secondary)]" : "text-[var(--text-primary)]",
        )}
      >
        {icon}
        <span>{label}</span>
        <span className="tabular-nums text-[var(--text-tertiary)]">{items.length}</span>
        <span aria-hidden className="h-px flex-1 bg-[var(--border-subtle)] group-hover/sec:bg-[var(--border-default)]" />
        <ChevronDown
          aria-hidden
          className={cn("h-3.5 w-3.5 text-[var(--text-tertiary)] motion-safe:transition-transform", !open && "rotate-90")}
        />
      </button>
      {open ? (
        children
      ) : (
        // Folded: still say what's inside, and the row itself unfolds it.
        <button
          type="button"
          onClick={onToggle}
          aria-label={`Show ${items.length} project${items.length === 1 ? "" : "s"} in ${label}: ${summary}`}
          className="flex w-full min-w-0 items-center gap-3 rounded-lg border border-dashed border-[var(--border-default)] px-4 py-2.5 text-left text-xs outline-none hover:border-[var(--border-strong)] hover:bg-[var(--bg-secondary)] focus-visible:ring-2 focus-visible:ring-[var(--ring)]"
        >
          <span className="min-w-0 flex-1 truncate text-[var(--text-secondary)]">
            {shown}
            {names.length > 4 && <span className="text-[var(--text-tertiary)]"> +{names.length - 4} more</span>}
          </span>
          {summary && <span className="shrink-0 tabular-nums text-[var(--text-tertiary)]">{summary}</span>}
        </button>
      )}
    </section>
  );
}

// Every tile is the same size, so columns come from the width alone.
function CardGrid({ children }: { children: React.ReactNode }) {
  const ref = useArrowGrid<HTMLUListElement>();
  return (
    <ul ref={ref} className="grid grid-cols-[repeat(auto-fill,minmax(17.5rem,1fr))] gap-4">
      {children}
    </ul>
  );
}
