"use client";

import { useAnnounceChange } from "@/components/shared/LiveAnnouncer";
import { smoothScroll } from "@/lib/reduced-motion";
import { ReasonTooltip } from "@/components/ui/tooltip";
import { useCallback, useEffect, useId, useMemo, useRef, useState } from "react";
import { motion, AnimatePresence } from "motion/react";
import {
  useService,
  useDrift,
  useBuilds,
  rollbackBuild,
  useServiceCrons,
  useRuns,
  usePatchService,
  useRestartService,
  useWakeService,
  pickRollbackTarget,
  healthProblem,
  needsRestart,
  deriveServiceStatus,
  failedBuildNote,
  useLatestBuilds,
  type HealthProblem,
} from "@/features/services";
import { errorsEnvScope, useServiceErrorCount } from "@/features/errors";
import { schemeFor, useLiveServiceUrl, useNoCertIssuer, type DomainWarning as DomainWarningInfo } from "@/features/projects/liveDomain";
import { DomainWarning } from "@/components/shared/DomainWarning";
import { uptimeCheckOf, useProjectUptime } from "@/features/uptime";
import { useEnvironments, useProject } from "@/features/projects";
import { buildRefLabel } from "@/features/builds";
import { envGroupName, wakeEnvParam } from "@/lib/env-group";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { Undo2, RotateCw, Sun, AlertTriangle, ScrollText, Rocket, Construction } from "lucide-react";
import type { KusoEnvironment } from "@/types/projects";
import { useCanOnProject, Perms } from "@/features/auth";
import { ConfirmDialog } from "@/components/shared/ConfirmDialog";
import { QueryErrorState } from "@/components/shared/QueryErrorState";
import { Skeleton } from "@/components/ui/skeleton";
import { RuntimeIcon } from "@/components/service/RuntimeIcon";

import { FailureBanner } from "../overlay/FailureBanner";
import { FirstLiveHostContext } from "../overlay/FirstDeployProgress";
import { FirstLiveNotice } from "./FirstLiveNotice";
import { fixFirstAction } from "./fixFirst";
import { snapshotRollout, trackRollout } from "@/features/projects/rolloutToast";
import { OverlayTabs, type OverlayTabItem } from "../overlay/OverlayTabs";
import { handOffFocusToPage, useOverlayKeyboard } from "../overlay/useOverlayKeyboard";
import { ServiceHeaderActions } from "../overlay/ServiceHeaderActions";
import { ServiceHealthStrip } from "../overlay/ServiceHealthStrip";
import { trimRepeatedCause } from "../overlay/statusCopy";
import { ExternalLink, X, Pencil, Maximize2 } from "lucide-react";
import { CopyButton } from "@/components/ui/copy-button";
import { StatusChip } from "@/components/ui/status-chip";
import { StatusPill as SharedStatusPill } from "@/components/ui/status-pill";
import { stuckFacts } from "@/lib/status";
import { isProblemStatus, nodeServiceStatus, nodeStatusMeta } from "./statusMeta";
import { toast } from "sonner";
import { describeError, toastError } from "@/lib/errors";
import { cn } from "@/lib/utils";
import { escapeHandledAbove } from "@/lib/escape-layer";
import { useUnsavedGuard } from "@/lib/unsaved-guard";
import { firstRunState } from "../overlay/firstRun";
import { FirstRunProvider } from "../overlay/firstRunContext";
import { useLeaveGuard, dirtyPanelKeys, dirtyPanelLabels, type DirtyPanel } from "../overlay/leaveGuard";
import { invalidateProjectDescribe } from "@/features/projects/hooks";
import { customPublicHost } from "@/features/services/domainRules";
import { hostScheme } from "@/lib/host-scheme";
import { OverlayDirtyContext, type OverlayDirtyAPI } from "./dirtyContext";
import { SaveBar } from "./SaveBar";
import { stagePort } from "@/components/service/overlay/settings/stagePort";
import { classifyError } from "@/lib/error-kind";
import { lazyTab } from "@/components/shared/lazyTab";
import { EmptyState } from "@/components/shared/EmptyState";
import { DeletedServiceNotice } from "./DeletedServiceNotice";
import { binItemId } from "@/features/trash";
import Link from "next/link";
import { projectCanvasHref } from "./hrefs";
import { opensInPage, setComplexTabsInPage } from "./peekPref";
import { PackageX } from "lucide-react";
import { useReverting } from "@/features/revisions";
import { revealSettingsTarget } from "@/components/service/overlay/settings/reveal";
import { FieldError } from "@/components/ui/field-error";

// Each tab loads with the tab, not with the page: together they are most of
// a service page's JavaScript and only one is on screen. @xterm also touches
// browser globals the static prerender lacks.
const PANEL_IMPORTS = {
  deployments: () => import("../overlay/ServiceDeploymentsPanel"),
  variables: () => import("../overlay/ServiceVariablesPanel"),
  metrics: () => import("../overlay/ServiceMetricsPanel"),
  logs: () => import("../overlay/ServiceLogsPanel"),
  errors: () => import("../overlay/ServiceErrorsPanel"),
  requests: () => import("../overlay/ServiceRequestsPanel"),
  vulnerabilities: () => import("../overlay/ServiceVulnerabilitiesPanel"),
  shell: () => import("../overlay/ServiceTerminalPanel"),
  crons: () => import("../overlay/ServiceCronsPanel"),
  runs: () => import("../overlay/ServiceRunsPanel"),
  settings: () => import("../overlay/ServiceSettingsPanel"),
};
const preloadTab = (tab: Tab) => void PANEL_IMPORTS[tab]().catch(() => {});
const ServiceDeploymentsPanel = lazyTab(() => PANEL_IMPORTS.deployments().then((m) => m.ServiceDeploymentsPanel));
const ServiceVariablesPanel = lazyTab(() => PANEL_IMPORTS.variables().then((m) => m.ServiceVariablesPanel));
const ServiceMetricsPanel = lazyTab(() => PANEL_IMPORTS.metrics().then((m) => m.ServiceMetricsPanel));
const ServiceLogsPanel = lazyTab(() => PANEL_IMPORTS.logs().then((m) => m.ServiceLogsPanel));
const ServiceErrorsPanel = lazyTab(() => PANEL_IMPORTS.errors().then((m) => m.ServiceErrorsPanel));
const ServiceRequestsPanel = lazyTab(() => PANEL_IMPORTS.requests().then((m) => m.ServiceRequestsPanel));
const ServiceVulnerabilitiesPanel = lazyTab(() => PANEL_IMPORTS.vulnerabilities().then((m) => m.ServiceVulnerabilitiesPanel));
const ServiceTerminalPanel = lazyTab(() => PANEL_IMPORTS.shell().then((m) => m.ServiceTerminalPanel));
const ServiceCronsPanel = lazyTab(() => PANEL_IMPORTS.crons().then((m) => m.ServiceCronsPanel));
const ServiceRunsPanel = lazyTab(() => PANEL_IMPORTS.runs().then((m) => m.ServiceRunsPanel));
const ServiceSettingsPanel = lazyTab(() => PANEL_IMPORTS.settings().then((m) => m.ServiceSettingsPanel));

type Tab =
  | "deployments"
  | "variables"
  | "metrics"
  | "logs"
  | "errors"
  | "requests"
  | "vulnerabilities"
  | "shell"
  | "crons"
  | "runs"
  | "settings";
// Settings is pinned to the right of the strip (rendered outside
// the scrollable container) because it holds the destructive
// actions — Delete service, change runtime, change port, change
// scale. At 1280px the seven-peer-tab layout used to crop Settings
// behind the scroll edge; users had to scroll to discover the
// most-important destination. Pinning it surfaces the affordance
// at any viewport.
//
// Crons and Runs always show for users who can create them (admin —
// the server gates creation on secrets:read); for everyone else they
// only appear once the service has at least one cron / run.
// The strip keeps this order at every width (it scrolls when narrow);
// secondary tabs always sit under "More".
const ALL_MAIN_TABS: { id: Tab; label: string; chord?: string; alwaysShow?: boolean; secondary?: boolean }[] = [
  { id: "deployments", label: "Deployments", chord: "d", alwaysShow: true },
  { id: "variables", label: "Variables", chord: "v", alwaysShow: true },
  { id: "logs", label: "Logs", chord: "l", alwaysShow: true },
  { id: "metrics", label: "Metrics", chord: "m", alwaysShow: true },
  { id: "errors", label: "Errors", chord: "e", alwaysShow: true },
  { id: "shell", label: "Shell", chord: "t", alwaysShow: true },
  // Always under More, so every service type shows the same strip.
  { id: "requests", label: "Requests", chord: "q", alwaysShow: true, secondary: true },
  { id: "vulnerabilities", label: "Vulnerabilities", chord: "u", alwaysShow: true, secondary: true },
  { id: "crons", label: "Crons", chord: "c", secondary: true },
  { id: "runs", label: "Runs", chord: "r", secondary: true },
];
const PINNED_TAB: { id: Tab; label: string; chord?: string } = { id: "settings", label: "Settings", chord: "s" };

// TAB_ALIASES maps deep-link tab slugs that aren't overlay tabs onto the
// tab that owns that content. The server's failures.TabBuild ("build")
// tags build-time failures (build OOM, lockfile drift, missing
// Dockerfile, …); the failed build row with its remediation lives on
// Deployments, so that's where the banner has to render.
const TAB_ALIASES: Record<string, Tab> = { build: "deployments", vulns: "vulnerabilities" };

function resolveTab(slug: string | undefined): Tab | undefined {
  if (!slug) return undefined;
  const aliased = TAB_ALIASES[slug];
  if (aliased) return aliased;
  const match = [...ALL_MAIN_TABS, PINNED_TAB].find((t) => t.id === slug);
  return match?.id;
}

// EditableTitle renders the service's display name in the overlay header
// with inline click-to-edit. Click the title (or the pencil that appears
// on hover) → it becomes an input; Enter/blur saves, Escape cancels.
// Saving PATCHes spec.displayName only (a cosmetic label — no rebuild,
// no URL/CR-name change). Clearing the field falls the title back to the
// URL slug. This is the rename affordance users reach for in the header.
function EditableTitle({
  project,
  service,
  displayName,
}: {
  project: string;
  service: string;
  displayName: string;
}) {
  const text = "text-lg";
  const [editing, setEditing] = useState(false);
  const [value, setValue] = useState(displayName);
  const [invalid, setInvalid] = useState(false);
  const errorId = useId();
  const inputRef = useRef<HTMLInputElement>(null);
  const patch = usePatchService(project, service);
  // shown when not editing: displayName when set, else the slug.
  const shown = displayName || service;

  useEffect(() => {
    if (editing) {
      setValue(displayName);
      setInvalid(false);
      // focus + select after the input mounts
      requestAnimationFrame(() => inputRef.current?.select());
    }
  }, [editing, displayName]);

  const commit = useCallback(async () => {
    if (patch.isPending) return;
    const trimmed = value.trim();
    // No change → just close.
    if (trimmed === displayName) {
      setEditing(false);
      return;
    }
    if (trimmed && !/^[A-Za-z0-9 -]{1,60}$/.test(trimmed)) {
      setInvalid(true);
      return;
    }
    try {
      // Empty string clears the label back to the slug.
      await patch.mutateAsync({ displayName: trimmed });
      toast.success(trimmed ? `Renamed to "${trimmed}"` : "Display name cleared");
      setEditing(false);
    } catch (e) {
      toastError(e, "Rename failed");
    }
  }, [value, displayName, patch]);

  if (editing) {
    return (
      <span className="flex min-w-0 flex-col">
      <input
        ref={inputRef}
        value={value}
        onChange={(e) => {
          setValue(e.target.value);
          setInvalid(false);
        }}
        onBlur={commit}
        onKeyDown={(e) => {
          if (e.key === "Enter") {
            e.preventDefault();
            void commit();
          } else if (e.key === "Escape") {
            e.preventDefault();
            setEditing(false);
          }
        }}
        maxLength={60}
        spellCheck={false}
        placeholder={service}
        aria-label="Service display name"
        aria-invalid={invalid || undefined}
        aria-describedby={invalid ? errorId : undefined}
        className={cn("font-heading font-semibold tracking-tight bg-transparent", text, " border-b border-[var(--accent)] outline-none min-w-0 w-[20ch] max-w-full aria-invalid:border-[var(--danger)]")}
      />
      <FieldError id={errorId}>{invalid && "Use letters, digits, spaces and hyphens"}</FieldError>
      </span>
    );
  }

  return (
    <button
      type="button"
      onClick={() => setEditing(true)}
      title="Rename (visual label only)"
      className="group/title flex min-w-0 max-w-full items-center gap-1.5 text-left"
    >
      <span
        className={cn(
          "truncate font-heading font-semibold tracking-tight underline decoration-transparent decoration-dotted underline-offset-4 transition-colors group-hover/title:decoration-[var(--text-tertiary)]",
          text,
        )}
      >
        {shown}
      </span>
      <Pencil aria-hidden className="hidden h-3.5 w-3.5 shrink-0 text-[var(--text-tertiary)] pointer-coarse:block" />
    </button>
  );
}

export type WorkspaceVariant = "peek" | "page";

// What a shell (the side-panel peek or the full page) gets to wrap the
// workspace in. `open` stays true while a dirty form holds a closed or
// switched resource on screen, so the shell must not unmount early.
export interface WorkspaceFrameArgs {
  open: boolean;
  label: string;
  content: React.ReactNode;
  // Guarded close (asks about unsaved edits first). Peek backdrop uses it.
  requestClose: () => void;
  tab: string;
}

interface Props {
  variant: WorkspaceVariant;
  project: string;
  service: string | null;
  env?: string; // "production" | env-group short name
  // Requested tab (?tab=). Undefined falls back to the last-used tab.
  defaultTab?: string;
  // Failure deep-link (?kind=) from the bell: a FailureBanner renders on
  // the routed tab until the user switches tabs.
  failureKind?: string;
  // Called on every tab change (and once on open when no tab was
  // requested) so the shell can keep ?tab= in the URL.
  onTabChange?: (tab: string) => void;
  // Puts the held resource back in the URL after "Keep editing" on a
  // switch, so the address bar matches what's shown.
  onRestore?: (service: string, env: string, tab: string) => void;
  // Peek only: closing (X, Escape, backdrop) and "Open full page".
  onClose?: () => void;
  onOpenPage?: (tab: string) => void;
  frame?: (args: WorkspaceFrameArgs) => React.ReactNode;
}

// Content width on the full page: one measure for every tab, so switching
// never moves the column; the two terminal-like tabs take the whole width.
const FULL_WIDTH_TABS: ReadonlySet<Tab> = new Set(["logs", "shell"]);

// Tabs that describe the running environment: with no environment list they
// would call a live service "not deployed".
const ENV_TABS: ReadonlySet<Tab> = new Set(["deployments", "metrics", "logs", "shell"]);

// ServiceWorkspace is everything about one service: header, health
// strip, tabs and panels, the unified SaveBar and the leave guard. It is
// rendered by two shells: ServiceOverlay (a "peek" side panel over the
// canvas) and the full page at /projects/<p>/services/<s>. All state that
// matters lives in the URL, so moving between the two keeps the tab.
export function ServiceWorkspace({
  variant,
  project,
  service: serviceProp,
  env: envParamProp = "production",
  defaultTab,
  failureKind,
  onTabChange,
  onRestore,
  onClose,
  onOpenPage,
  frame,
}: Props) {
  const page = variant === "page";
  const [tab, setTab] = useState<Tab>("deployments");
  const tabRef = useRef(tab);
  tabRef.current = tab;
  const rootRef = useRef<HTMLDivElement>(null);

  const [panels, setPanels] = useState<Record<string, DirtyPanel>>({});
  const anyDirty = dirtyPanelKeys(panels).length > 0;
  const dirtyAPI = useMemo<OverlayDirtyAPI>(
    () => ({
      setPanel: (key, entry) => setPanels((prev) => ({ ...prev, [key]: entry })),
      clearPanel: (key) =>
        setPanels((prev) => {
          const next = { ...prev };
          delete next[key];
          return next;
        }),
    }),
    []
  );
  const clearPanels = useCallback(() => setPanels({}), []);
  const leave = useLeaveGuard(panels, clearPanels);
  useUnsavedGuard(page ? "service-page" : "service-overlay", anyDirty, { label: dirtyPanelLabels(panels).join(" and "), onDiscard: leave.discardAll });

  // Resource switch (⌘K to another service, the page rail, Back/Forward)
  // arrives as a new prop. While a form is dirty the workspace keeps
  // showing the service the edits belong to and asks first; Keep editing
  // points the URL back.
  const requested = { service: serviceProp, env: envParamProp };
  const [shownRes, setShownRes] = useState(requested);
  const [declined, setDeclined] = useState<string | null>(null);
  const reqKey = `${serviceProp ?? ""}|${envParamProp}`;
  const shownKey = `${shownRes.service ?? ""}|${shownRes.env}`;
  if (reqKey !== shownKey && (!anyDirty || !shownRes.service)) {
    setShownRes(requested);
  }
  const holding = reqKey !== shownKey && anyDirty && !!shownRes.service;
  const { guard } = leave;
  useEffect(() => {
    if (!holding || declined === reqKey) return;
    const held = shownRes;
    guard(
      serviceProp ? "switching to another service" : "closing",
      () => setShownRes({ service: serviceProp, env: envParamProp }),
      () => {
        setDeclined(reqKey);
        if (held.service) onRestore?.(held.service, held.env, tabRef.current);
      },
    );
  }, [holding, declined, reqKey, shownRes, serviceProp, envParamProp, guard, onRestore]);
  const service = shownRes.service;
  const envParam = shownRes.env;
  const open = !!service;

  const guardedClose = useCallback(() => {
    guard("closing", () => {
      setPanels({});
      onClose?.();
    });
  }, [guard, onClose]);

  const onTabChangeRef = useRef(onTabChange);
  onTabChangeRef.current = onTabChange;
  const switchTab = useCallback((next: Tab, anchor?: string) => {
    setPanels({});
    setTab(next);
    onTabChangeRef.current?.(next);
    if (anchor) {
      // reveal focuses and outlines a field target (e.g. "branch");
      // plain section anchors fall back to a scroll.
      window.setTimeout(() => {
        if (!revealSettingsTarget(anchor)) document.getElementById(anchor)?.scrollIntoView({ behavior: smoothScroll(), block: "start" });
      }, 250);
      // Cards above the target (domains, pods) can still be loading and
      // push it down after the first scroll; settle it once more.
      window.setTimeout(() => {
        document.getElementById(anchor)?.scrollIntoView({ behavior: smoothScroll(), block: "start" });
      }, 1200);
    }
  }, []);
  const guardedSetTab = useCallback(
    (next: Tab, anchor?: string) => {
      if (next === tabRef.current) {
        switchTab(next, anchor);
        return;
      }
      guard("switching tabs", () => switchTab(next, anchor));
    },
    [switchTab, guard],
  );

  const openPage = useCallback(() => {
    if (!onOpenPage) return;
    guard("opening the full page", () => {
      setPanels({});
      handOffFocusToPage();
      onOpenPage(tabRef.current);
    });
  }, [guard, onOpenPage]);

  // A tab picked from the strip or a g-chord. In the peek, Settings and
  // Logs go to the full page (peekPref); in-panel links (a fix button
  // jumping to a settings anchor) keep using guardedSetTab.
  const pickTab = useCallback(
    (next: Tab) => {
      if (page || !onOpenPage || !opensInPage(next)) {
        guardedSetTab(next);
        return;
      }
      guard("opening the full page", () => {
        setPanels({});
        handOffFocusToPage();
        onOpenPage(next);
        toast(`${next === "logs" ? "Logs" : "Settings"} opens in the full page`, {
          action: { label: "Use side panel", onClick: () => setComplexTabsInPage(false) },
        });
      });
    },
    [page, onOpenPage, guardedSetTab, guard],
  );

  // Land on the requested tab (?tab=, right-click "View logs" → Logs),
  // else the last-used tab in this session, else Deployments. Re-runs on
  // Back/Forward because the URL's tab flows back in as defaultTab.
  useEffect(() => {
    // While a dirty form holds the old service, ?tab= belongs to the next one.
    if (!service || holding) return;
    const show = (next: Tab) => {
      if (next === tabRef.current) return;
      guard("switching tabs", () => setTab(next), () => onTabChangeRef.current?.(tabRef.current));
    };
    const requestedTab = resolveTab(defaultTab);
    if (requestedTab) {
      show(requestedTab);
      return;
    }
    let remembered: Tab = "deployments";
    // A ?tab= that doesn't exist is a stale link: Deployments, not whatever
    // tab happened to be open last.
    if (!defaultTab) {
      try {
        remembered = resolveTab(window.sessionStorage.getItem("kuso-service-overlay-tab") ?? undefined) ?? remembered;
      } catch {
        // Storage blocked: Deployments it is.
      }
    }
    show(remembered);
    // Write the fallback into the URL so a reload or a shared link lands
    // on exactly this tab.
    onTabChangeRef.current?.(remembered);
  }, [service, defaultTab, holding, guard]);

  // The FailureBanner only shows on the tab the failure deep-link routed
  // to; switching tabs is the user saying they're done with the hint.
  const failureTab = failureKind ? resolveTab(defaultTab) : undefined;

  useEffect(() => {
    try {
      window.sessionStorage.setItem("kuso-service-overlay-tab", tab);
    } catch {
      // Storage blocked: the URL still carries the tab.
    }
  }, [tab]);

  useEffect(() => {
    if (!holding) setDeclined(null);
  }, [holding]);

  // Escape closes the peek. The full page has nothing to close.
  useEffect(() => {
    if (!open || !onClose) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== "Escape") return;
      if (escapeHandledAbove(e, rootRef.current?.closest<HTMLElement>("[role=dialog]") ?? rootRef.current)) return;
      guardedClose();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [open, onClose, guardedClose]);

  // The open tab's code starts loading with the data it will show, not
  // after it; another tab's when the pointer or focus reaches it.
  useEffect(() => {
    if (open) preloadTab(tab);
  }, [open, tab]);

  const svc = useService(project, service ?? "");
  // The per-service queries below wait until the service is known to
  // exist: the project listing (usually cached from the canvas) or the
  // service's own fetch says so. A link to a deleted service then costs
  // one 404, not five.
  const proj = useProject(project);
  const listed = service ? proj.data?.services.some((s) => s.metadata.name === `${project}-${service}`) : false;
  const binId = binItemId(svc.data?.metadata);
  // The project stopped listing a service this page still shows: it was
  // deleted elsewhere. Read it again to learn whether it is in the bin.
  const unlisted = !!service && proj.isSuccess && !listed && !!svc.data && !binId;
  const refetchService = svc.refetch;
  useEffect(() => {
    if (unlisted) void refetchService();
  }, [unlisted, proj.dataUpdatedAt, refetchService]);
  const known = service && !binId && (svc.isSuccess || listed) ? service : "";
  const drift = useDrift(project, known, envParam);
  const envs = useEnvironments(project);
  // Crons + Runs only show when the service has at least one (or the
  // user can create them). Shares cache keys with the panels.
  const canCreateJobs = useCanOnProject(project, Perms.SecretsRead);
  const canRunHere = useCanOnProject(project, Perms.SecretsRead, envParam);
  // Only viewers need the lists to decide whether the tabs exist.
  const crons = useServiceCrons(project, canCreateJobs && tab !== "crons" ? "" : known);
  const runs = useRuns(project, canCreateJobs && tab !== "runs" ? "" : known, envParam);
  const builds = useBuilds(project, known);
  // Build-time failure kinds carry the classifier's lineHint + remediation
  // on the build record; the bell link only has ?kind=.
  const failureClass = useMemo(
    () =>
      failureKind
        ? (builds.data ?? []).find((b) => b.failureClass?.kind === failureKind)?.failureClass
        : undefined,
    [builds.data, failureKind],
  );
  const showCrons = canCreateJobs || (crons.data?.length ?? -1) !== 0;
  const showRuns = canRunHere || (runs.data?.length ?? -1) !== 0;
  // Shell is project-admin only on the server; a terminal that can only
  // 403 on connect is worse than no tab.
  const canShell = useCanOnProject(project, Perms.ShellExec);
  const MAIN_TABS = useMemo(
    () =>
      ALL_MAIN_TABS.filter((t) => {
        if (t.id === "shell") return canShell;
        if (t.alwaysShow) return true;
        if (t.id === "crons") return showCrons || tab === "crons";
        if (t.id === "runs") return showRuns || tab === "runs";
        return true;
      }),
    [showCrons, showRuns, tab, canShell],
  );

  // Same count (and env scope) as the health strip's Errors cell and the
  // Errors tab headline.
  const errorCount =
    useServiceErrorCount(project, known, undefined, errorsEnvScope(envParam)).data?.occurrences ?? 0;
  const tabItems = useMemo<OverlayTabItem<Tab>[]>(
    () =>
      MAIN_TABS.map((t) =>
        t.id === "errors" && errorCount > 0 ? { ...t, badge: errorCount, badgeTone: "error" as const } : t,
      ),
    [MAIN_TABS, errorCount],
  );

  useOverlayKeyboard({
    open,
    panelRef: rootRef,
    restoreKey: service ? `service:${service}` : undefined,
    manageFocus: !page,
    keys: onOpenPage ? { o: openPage } : undefined,
    chords: Object.fromEntries(
      [...MAIN_TABS, PINNED_TAB].filter((t) => t.chord).map((t) => [t.chord as string, () => pickTab(t.id)]),
    ),
  });

  // If the visibility-driven tab list drops the current tab (the last
  // cron deleted), fall back to Deployments. Only on the true→false edge,
  // so a deep link into an empty Crons tab can still add the first one.
  const prevShowCrons = useRef(showCrons);
  const prevShowRuns = useRef(showRuns);
  useEffect(() => {
    if (tab === "settings") return;
    if (tab === "crons" && prevShowCrons.current && !showCrons) setTab("deployments");
    if (tab === "runs" && prevShowRuns.current && !showRuns) setTab("deployments");
    if (tab === "shell" && !canShell) setTab("deployments");
    prevShowCrons.current = showCrons;
    prevShowRuns.current = showRuns;
  }, [tab, showCrons, showRuns, canShell]);
  const fqn = service ? project + "-" + service : "";
  // The env CR for (service, envParam), matched on the canonical
  // kuso.sislelabs.com/env label; a staging clone carries
  // spec.kind="production" too, so spec.kind is only a legacy fallback.
  const env = (envs.data ?? []).find((e) => {
    if (e.spec.service !== fqn) return false;
    const envLabel = (e.metadata.labels ?? {})["kuso.sislelabs.com/env"];
    if (envParam === "production") {
      if (envLabel) return envLabel === "production";
      return e.spec.kind === "production";
    }
    if (envLabel) return envLabel === envParam;
    const parts = e.metadata.name.split("-");
    return parts[parts.length - 1] === envParam;
  });

  // isFetched stays true through a failed query's refetches, so an outage
  // reads as one steady error instead of flickering back to loading.
  const envUnread = envs.data ? undefined : envs.isFetched ? "error" : "pending";

  // URL fallback chain, mirroring the canvas ServiceNode so the header
  // and the node agree: internal → none; env custom domain; env auto
  // host; service custom domain; legacy env.status.url.
  const svcInternal = !!svc.data?.spec?.internal;
  const envHost = env?.spec?.host;
  const envTLS = env?.spec?.tlsEnabled ?? true;
  const envCustom = customPublicHost(env?.spec);
  const specDomain = svc.data?.spec?.domains?.find((d) => d?.host && !d.redirectTo && !d.path);
  const customDomain = specDomain?.host;
  const customTLS = specDomain?.tls ?? true;
  const url = svcInternal
    ? undefined
    : envCustom
      ? `${hostScheme(envTLS, envCustom.host)}://${envCustom.host}${envCustom.path}`
      : envHost
        ? `${hostScheme(envTLS, envHost)}://${envHost}`
        : customDomain
          ? `${customTLS ? "https" : "http"}://${customDomain}`
          : (env?.status?.url as string | undefined);
  // Same host the project card and canvas show while a custom domain is still pending.
  const noIssuer = useNoCertIssuer(project, known, envParam, !!env && !!url?.startsWith("https://"));
  const live = useLiveServiceUrl(project, service ?? "", env, url);
  const liveUrl = schemeFor(live.url, noIssuer);
  const openUrl = schemeFor(live.href, noIssuer);
  const rollingNow = !!drift.data?.rolloutPending;
  const rolloutSlow = useRolloutSlow(rollingNow, drift.data?.lastSpecMutation);
  const envGroup = env ? envGroupName(env) : envParam;
  // The one selector every surface (canvas card, rail dot, project card)
  // reads, fed the same latest-build query the canvas polls.
  const latestBuilds = useLatestBuilds(project, envGroup);
  const uptime = useProjectUptime(project);
  const latestBuild = service ? latestBuilds.data?.[service] : undefined;
  const derived = deriveServiceStatus({
    stopped: !!svc.data?.spec?.stopped,
    env,
    envUnread,
    latestBuild,
    uptime: uptimeCheckOf(uptime.data, service ?? "", env),
  });
  const stateDetail = env?.status?.stateDetail || undefined;
  const status = nodeServiceStatus(derived);
  const statusMeta = nodeStatusMeta(derived);
  const statusDetail = derived.detail || (derived.kind === "stuck" ? stuckFacts(env?.status)?.summary : undefined);
  // The full page has no canvas behind it to announce rollout changes.
  useAnnounceChange(envUnread ? undefined : statusMeta.label, (l) => `${service}: ${l}`, page && !!service);

  const stopped = !!svc.data?.spec?.stopped;
  // A state the problem table doesn't name yet (a newer server rollup)
  // still gets the banner when the selector calls it unhealthy.
  const silent = derived.kind === "not_responding";
  const problem =
    (silent ? "runtime" : null) ??
    healthProblem(env?.status?.state, status === "failing" ? "failed" : status) ??
    // A check that only just failed is being repeated; the strip says so.
    (isProblemStatus(derived) && !(derived.kind === "degraded" && env?.status?.state === "running") ? "runtime" : null);
  const restartNeeded = needsRestart(drift.data, env?.status?.state);
  const failureBannerVisible = !!failureKind && tab === failureTab;
  const firstRun = useMemo(() => firstRunState(env, builds.data), [env, builds.data]);
  const neverRan = firstRun.kind === "never";
  const isWorker = svc.data?.spec?.runtime === "worker";
  const fix = fixFirstAction({
    env,
    latestBuild: firstRun.kind === "never" ? firstRun.lastBuild : latestBuild,
    isImage: svc.data?.spec?.runtime === "image",
  });

  const navigateTo = useCallback(
    (slug: string, anchor?: string) => {
      const next = resolveTab(slug);
      if (!next) return;
      guardedSetTab(next, anchor);
    },
    [guardedSetTab],
  );
  const firstRunCtx = useMemo(() => ({ firstRun, onNavigate: navigateTo }), [firstRun, navigateTo]);

  const label = `Service ${svc.data?.spec.displayName?.trim() || service || ""}`;

  const diagnosticChip = (() => {
    // Purely actionable diagnostics; "rolling" itself is on the status pill.
    const d = drift.data;
    if (!d) return null;
    if (d.helmError && d.helmError.length > 0) {
      return (
        <span
          className="inline-flex items-center gap-1 rounded-md border border-[var(--error)]/40 bg-[var(--error-subtle)] px-2 py-0.5 text-xs text-[var(--error)]"
          title={d.helmError}
        >
          Config couldn&apos;t be applied
        </span>
      );
    }
    const stale = d.podsStale && d.podsStale.length > 0;
    const rolling = d.rolloutPending;
    const specOff = d.specPending && d.specPending.length > 0;
    // A stuck rollout already has its own banner with the reason.
    if (rolling && derived.kind === "stuck") return null;
    if (rolling && rolloutSlow) {
      return (
        <span className="inline-flex items-center gap-1.5 rounded-md border border-[var(--warning)]/40 bg-[var(--warning-subtle)] px-2 py-0.5 text-xs text-[var(--warning)]">
          <AlertTriangle aria-hidden className="h-3 w-3" />
          Rollout taking longer than expected
          <span aria-hidden>·</span>
          <button type="button" onClick={() => navigateTo("deployments", "pod-events")} className="underline underline-offset-2">
            View events
          </button>
        </span>
      );
    }
    // The status pill already says rolling out, or what is wrong with it.
    if (rolling && (derived.kind === "deploying" || isProblemStatus(derived))) return null;
    if (rolling) {
      // Naming the in-flight field (envVars/image/…) makes it obvious the
      // edit was accepted and is propagating.
      const fields = stale ? d.podsStale : [];
      const what = fields.length > 0 ? ` (${fields.join(", ")})` : "";
      return (
        <span
          className="inline-flex items-center gap-1.5 rounded-md border border-[var(--info)]/40 bg-[var(--info-subtle)] px-2 py-0.5 text-xs text-[var(--info)]"
          title={`Rolling out the latest spec${what}. The service is restarting to pick up your change.`}
        >
          <span className="size-1.5 animate-pulse rounded-full bg-[var(--info)]" />
          Applying changes{what}…
        </span>
      );
    }
    // Nothing has ever run, so there's nothing for a change to be pending against.
    if (specOff && !neverRan) {
      return (
        <span
          className="inline-flex items-center gap-1 rounded-md border border-[var(--info)]/40 bg-[var(--info-subtle)] px-2 py-0.5 text-xs text-[var(--info)]"
          title={`Spec out of sync on: ${d.specPending.join(", ")}`}
        >
          Pending changes
        </span>
      );
    }
    if (stale && restartNeeded && service && !neverRan) {
      return (
        <RestartControl
          project={project}
          service={service}
          envGroup={envGroup}
          variant="chip"
          title={`Still running the old ${d.podsStale.join(", ")}`}
        />
      );
    }
    return null;
  })();

  // Waits for `known` like the queries above: the header actions read the
  // service's builds, and a missing service has nothing to act on.
  const actions = known ? (
    <>
      {status === "sleeping" && !stopped ? (
        <WakeControl project={project} service={known} env={wakeEnvParam(env, envGroup)} />
      ) : null}
      <ServiceHeaderActions
        project={project}
        service={known}
        env={env}
        stopped={stopped}
        showRestart={!!env && !restartNeeded && status !== "sleeping" && problem !== "runtime"}
        hideDeploy={neverRan && fix?.id !== "image"}
        neverRan={neverRan}
        fix={neverRan && fix?.id === "branch" ? undefined : fix}
        onFix={(f) => {
          if (f.port && svc.data) stagePort({ project, service: known, svc: svc.data, port: f.port });
          else navigateTo(f.tab, f.anchor);
        }}
      />
    </>
  ) : null;

  const urlLine = liveUrl ? (
    <UrlPill url={liveUrl} href={openUrl ?? liveUrl} warning={live.warning} />
  ) : isWorker ? (
    <span className="text-[var(--text-tertiary)]">Background worker · no public endpoint</span>
  ) : svcInternal ? (
    <span className="text-[var(--text-tertiary)]">Internal only · no public endpoint</span>
  ) : envUnread ? (
    <span className="text-[var(--text-tertiary)]">{envUnread === "pending" ? "Loading…" : "Public URL unknown"}</span>
  ) : (
    <span className="text-[var(--text-tertiary)]">No public URL yet</span>
  );

  const TitleTag = page ? "h1" : "h2";
  const titleRow = service ? (
    <TitleTag className="min-w-0"><EditableTitle
      project={project}
      service={service}
      displayName={svc.data?.spec.displayName?.trim() || ""}
    /></TitleTag>
  ) : null;

  // Every env group this service runs in, so a rollback can say which
  // it touches and which it leaves alone.
  const serviceEnvGroups = useMemo(
    () => [...new Set((envs.data ?? []).filter((e) => e.spec.service === fqn).map((e) => envGroupName(e)))],
    [envs.data, fqn],
  );

  const alert =
    service && problem && !failureBannerVisible && !neverRan ? (
      <HealthBanner
        project={project}
        service={service}
        problem={problem}
        serverState={silent ? undefined : env?.status?.state}
        label={statusMeta.label}
        detail={silent ? statusDetail : (stateDetail ?? statusDetail)}
        env={env}
        envGroup={envGroup}
        otherEnvGroups={serviceEnvGroups.filter((g) => g !== envGroup)}
        onDeployments={tab === "deployments"}
        onNavigate={navigateTo}
      />
    ) : null;

  const strip = service ? (
    <ServiceHealthStrip
      project={project}
      service={service}
      env={env}
      envGroup={envGroup}
      status={statusMeta}
      statusDetail={statusDetail}
      failedBuild={failedBuildNote(derived, env, latestBuild)}
      alert={alert}
      lead={urlLine}
      firstRun={firstRun}
      firstRunPending={builds.isPending}
      fix={fix}
      onDeployments={tab === "deployments"}
      onNavigate={navigateTo}
    />
  ) : null;

  // Production is the default; only another env needs naming.
  const envChip = envGroup && envGroup !== "production" ? <EnvChip env={envGroup} /> : null;
  // The full page has no canvas behind it, so it keeps the project path.
  const pathLine = (
    <span className="min-w-0 truncate">
      {project}
      <span aria-hidden className="px-1 text-[var(--text-tertiary)]">/</span>
      <span className="font-mono">{service}</span>
    </span>
  );

  const firstLive = service ? (
    <FirstLiveNotice
      key={`${project}/${service}`}
      project={project}
      service={service}
      env={env}
      url={openUrl}
      live={derived.kind === "live"}
    />
  ) : null;

  // One header for both shells. The full page has no canvas behind it, so
  // it adds the project path; the peek adds open-full-page and close.
  const header = (
    <header
      className={cn(
        "shrink-0 border-b border-[var(--border-subtle)] bg-[var(--bg-secondary)]/40 py-3",
        page ? "px-4 sm:px-6 lg:px-8" : "px-3 sm:px-5",
      )}
    >
      <div className="flex items-start gap-2 sm:gap-3">
        <span className="mt-0.5 inline-flex h-9 w-9 shrink-0 items-center justify-center rounded-md bg-[var(--bg-tertiary)] text-[var(--text-primary)]">
          <RuntimeIcon runtime={svc.data?.spec.runtime} />
        </span>
        <div className="min-w-0 flex-1">
          <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1.5">
            <div className="flex min-w-0 items-center gap-2">
              {titleRow}
              <SharedStatusPill status={statusMeta} detail={statusDetail} />
              {env?.spec.maintenance?.enabled && derived.kind !== "maintenance" ? (
                <StatusChip tone="info" icon={Construction} title="Visitors get the maintenance page">
                  Maintenance
                </StatusChip>
              ) : null}
              {envChip}
            </div>
            {/* Actions share the title row; what doesn't fit lives in ⋯. */}
            <div className="ml-auto hidden flex-nowrap items-center gap-1.5 sm:flex">{actions}</div>
          </div>
          {/* Below lg the shell's breadcrumb already names project / service. */}
          {page ? <div className="mt-0.5 hidden min-w-0 text-xs text-[var(--text-secondary)] lg:flex">{pathLine}</div> : null}
          {strip}
        </div>
        {onOpenPage ? (
          <button
            type="button"
            onClick={openPage}
            title="Open full page (O)"
            aria-label="Open full page"
            aria-keyshortcuts="O"
            className="hidden h-8 w-8 shrink-0 items-center justify-center rounded-md text-[var(--text-tertiary)] hover:bg-[var(--bg-tertiary)] hover:text-[var(--text-primary)] sm:inline-flex"
          >
            <Maximize2 aria-hidden className="h-4 w-4" />
          </button>
        ) : null}
        {onClose ? (
          <button
            type="button"
            onClick={guardedClose}
            aria-label="Close"
            className="inline-flex h-8 w-8 shrink-0 items-center justify-center rounded-md text-[var(--text-tertiary)] hover:bg-[var(--bg-tertiary)] hover:text-[var(--text-primary)]"
          >
            <X className="h-4 w-4" />
          </button>
        ) : null}
      </div>
      {firstLive}
      {diagnosticChip ? <div className="mt-2.5 flex flex-wrap items-center gap-1.5">{diagnosticChip}</div> : null}
    </header>
  );

  const pad = page ? "px-4 py-5 sm:px-6 lg:px-8 lg:py-6" : "p-5";
  // Left-aligned, not centred: the column starts on the header/tab grid
  // line so the page reads as one sheet; the cap only limits line length.
  const width = page ? cn("w-full", FULL_WIDTH_TABS.has(tab) ? "max-w-none" : "max-w-[75rem]") : undefined;
  const section = (children: React.ReactNode, fill = false) => (
    <div className={cn(pad, width, fill && "h-full")}>{children}</div>
  );

  // A link to a deleted or mistyped service: say so instead of drawing a
  // workspace full of actions for something that isn't there.
  const missing = svc.isError && classifyError(svc.error) === "not-found";

  const content = !open ? null : missing ? (
    <div ref={rootRef} tabIndex={-1} className="relative flex h-full min-h-0 flex-col outline-none">
      {onClose ? (
        <button
          type="button"
          onClick={guardedClose}
          aria-label="Close"
          className="absolute right-3 top-3 inline-flex h-8 w-8 items-center justify-center rounded-md text-[var(--text-tertiary)] hover:bg-[var(--bg-tertiary)] hover:text-[var(--text-primary)]"
        >
          <X className="h-4 w-4" />
        </button>
      ) : null}
      <div className="p-6 lg:p-10">
        <EmptyState
          icon={<PackageX className="h-5 w-5" />}
          page={page}
          title={`No service called “${service}”`}
          description={`${project} has no service by that name in ${envParam}. It may have been deleted or renamed.`}
          action={
            <Link
              href={projectCanvasHref(project, envParam)}
              className="inline-flex h-8 items-center rounded-md border border-[var(--btn-primary-border)] bg-[var(--btn-primary-bg)] px-3 text-xs font-medium text-[var(--btn-primary-fg)] hover:bg-[var(--btn-primary-bg-hover)]"
            >
              Back to {project}
            </Link>
          }
        />
      </div>
    </div>
  ) : binId && service ? (
    <div ref={rootRef} tabIndex={-1} className="relative flex h-full min-h-0 flex-col outline-none">
      {onClose ? (
        <button
          type="button"
          onClick={guardedClose}
          aria-label="Close"
          className="absolute right-3 top-3 inline-flex h-8 w-8 items-center justify-center rounded-md text-[var(--text-tertiary)] hover:bg-[var(--bg-tertiary)] hover:text-[var(--text-primary)]"
        >
          <X className="h-4 w-4" />
        </button>
      ) : null}
      <div className="p-6 lg:p-10">
        <DeletedServiceNotice project={project} service={service} env={envParam} itemId={binId} page={page} />
      </div>
    </div>
  ) : (
    <div ref={rootRef} tabIndex={-1} className="flex h-full min-h-0 flex-col outline-none short:min-h-[32rem]">
      <FirstRunProvider value={firstRunCtx}>
        <FirstLiveHostContext.Provider value>
        {header}

        <OverlayTabs
          tabs={tabItems}
          pinned={{ ...PINNED_TAB }}
          active={tab}
          onChange={pickTab}
          onIntent={preloadTab}
          idPrefix="svc-overlay"
          label="Service sections"
          inset={page ? "px-3 lg:px-5" : undefined}
        />

        <div
          id="svc-overlay-panel"
          role="tabpanel"
          aria-labelledby={`svc-overlay-tab-${tab}`}
          className="relative flex-1 min-h-0 overflow-hidden"
        >
          {svc.isError && svc.data && (
            <div className={cn("pt-3", page ? "px-4 sm:px-6 lg:px-8" : "px-5")}>
              <p role="status" className="flex flex-wrap items-center gap-x-2 gap-y-1 rounded-md border border-[var(--warning)]/40 bg-[var(--warning-subtle)] px-3 py-2 text-[13px] text-[var(--text-primary)]">
                {describeError(svc.error, "The service couldn't be refreshed.")} Showing what was loaded before.
                <button type="button" onClick={() => void svc.refetch()} className="font-medium underline underline-offset-2">
                  Try again
                </button>
              </p>
            </div>
          )}
          {svc.isPending ? (
            <div className={cn("space-y-3", pad, width)}>
              <Skeleton className="h-8 w-48" />
              <Skeleton className="h-32 w-full" />
              <Skeleton className="h-32 w-full" />
            </div>
          ) : !svc.data ? (
            <div className={cn(pad, width)}>
              <QueryErrorState what="service" error={svc.error} onRetry={() => void svc.refetch()} />
            </div>
          ) : envUnread && ENV_TABS.has(tab) ? (
            <div className={cn("space-y-3", pad, width)}>
              {envUnread === "pending" ? (
                <>
                  <Skeleton className="h-8 w-48" />
                  <Skeleton className="h-32 w-full" />
                  <Skeleton className="h-32 w-full" />
                </>
              ) : (
                <QueryErrorState what="environments" error={envs.error ?? envs.failureReason} onRetry={() => void envs.refetch()} />
              )}
            </div>
          ) : (
            <OverlayDirtyContext.Provider value={dirtyAPI}>
              <AnimatePresence mode="wait">
                <motion.div
                  key={tab}
                  initial={{ opacity: 0, y: 4 }}
                  animate={{ opacity: 1, y: 0 }}
                  exit={{ opacity: 0, y: -4 }}
                  transition={{ duration: 0.12 }}
                  // Room for the staged-changes bar so it never covers the end of a tab.
                  className="h-full overflow-y-auto [scrollbar-gutter:stable] pad-staged-bar"
                >
                  {failureBannerVisible && (
                    <div className={cn(page ? "px-4 pt-5 sm:px-6 lg:px-8" : "px-5 pt-5", width)}>
                      <FailureBanner
                        kind={failureKind}
                        lineHint={failureClass?.lineHint}
                        remediation={failureClass?.remediation}
                        onNavigate={navigateTo}
                      />
                    </div>
                  )}
                  {tab === "deployments" &&
                    section(
                      <ServiceDeploymentsPanel project={project} service={service ?? ""} env={env} url={liveUrl} openUrl={openUrl} onNavigate={navigateTo} />,
                    )}
                  {tab === "variables" &&
                    section(
                      <ServiceVariablesPanel
                        key={`${project}/${service ?? ""}/${envGroup}`}
                        project={project}
                        service={service ?? ""}
                        env={envGroup}
                      />,
                    )}
                  {tab === "metrics" &&
                    section(
                      <ServiceMetricsPanel
                        project={project}
                        service={service ?? ""}
                        env={env}
                        memoryLimit={svc.data?.spec.resources?.limits?.memory}
                        onViewLogs={() => guardedSetTab("logs")}
                      />,
                    )}
                  {tab === "logs" &&
                    section(
                      <ServiceLogsPanel
                        key={env?.metadata.name ?? "none"}
                        project={project}
                        service={service ?? ""}
                        onOpenDeployments={() => guardedSetTab("deployments")}
                        defaultEnv={env ? envGroupName(env) : ""}
                        streamEnv={env?.metadata.name}
                        fill={page}
                      />,
                      page,
                    )}
                  {tab === "errors" &&
                    section(
                      <ServiceErrorsPanel
                        key={envGroup}
                        project={project}
                        service={service ?? ""}
                        onViewLogs={() => guardedSetTab("logs")}
                        defaultEnv={envGroup}
                      />,
                    )}
                  {tab === "requests" &&
                    section(
                      <ServiceRequestsPanel
                        key={envGroup}
                        project={project}
                        service={service ?? ""}
                        defaultEnv={envGroup}
                      />,
                    )}
                  {tab === "vulnerabilities" &&
                    section(
                      <ServiceVulnerabilitiesPanel
                        key={`${service ?? ""}/${env ? envGroupName(env) : envParam}`}
                        project={project}
                        service={service ?? ""}
                        env={env ? envGroupName(env) : envParam}
                      />,
                    )}
                  {tab === "shell" &&
                    section(
                      <ServiceTerminalPanel
                        project={project}
                        service={service ?? ""}
                        env={envParam}
                        blocked={stopped ? "stopped" : status === "sleeping" ? "asleep" : undefined}
                        wakeEnv={wakeEnvParam(env, envGroup)}
                      />,
                    )}
                  {tab === "crons" &&
                    section(
                      <ServiceCronsPanel
                        key={`${project}/${service ?? ""}`}
                        project={project}
                        service={service ?? ""}
                        env={envGroup}
                        runsHere={!env || env.metadata.name.endsWith("-production")}
                        // Deep link (canvas "Add cron…") into an empty
                        // list opens the create form straight away.
                        defaultAdding={defaultTab === "crons" && crons.data?.length === 0}
                      />,
                    )}
                  {tab === "runs" && section(<ServiceRunsPanel key={`${project}/${service ?? ""}/${envGroup}`} project={project} service={service ?? ""} env={envGroup} />)}
                  {tab === "settings" && (
                    // The settings panel pads itself (sticky section nav +
                    // sectioned form). Keyed on identity so switching to
                    // another service can't carry this form's edits onto it.
                    <div className={cn(width, page && "px-1 lg:px-3")}>
                      <ServiceSettingsPanel
                        key={`${project}/${service ?? ""}/${envParam ?? ""}`}
                        project={project}
                        service={service ?? ""}
                        svc={svc.data}
                        env={envParam}
                        onNavigate={navigateTo}
                      />
                    </div>
                  )}
                </motion.div>
              </AnimatePresence>
              <SaveBar entry={panels[tab]} />
            </OverlayDirtyContext.Provider>
          )}
        </div>
        {/* Phones: the actions live in a bar pinned to the bottom. It sits
            on the mobile nav, which already clears the home indicator, so
            it stays one compact row (no safe-area padding of its own). */}
        {service ? (
          <div className="flex shrink-0 items-center gap-1.5 border-t border-[var(--border-subtle)] bg-[var(--bg-secondary)] px-3 py-1.5 empty:hidden sm:hidden">
            {actions}
          </div>
        ) : null}
        </FirstLiveHostContext.Provider>
      </FirstRunProvider>
    </div>
  );

  return (
    <>
      {frame ? frame({ open, label, content, requestClose: guardedClose, tab }) : content}
      {leave.dialog}
    </>
  );
}

// HealthBanner is the first row of the health strip while the selected
// env is unhealthy (one block with the cells, not a second banner). Runtime problems (crashloop / degraded)
// get Logs + Roll back + Restart. Deploy problems (build or release
// hook failed) keep the last green version serving, so the only useful
// jump is to the failed build on Deployments.
const PROBLEM_LABEL: Record<string, string> = {
  crashlooping: "Crashing",
  degraded: "Degraded",
  build_failed: "Build failed",
  release_failed: "Release failed",
};

function HealthBanner({
  project,
  service,
  problem,
  serverState,
  label: fallbackLabel,
  detail,
  env,
  envGroup,
  otherEnvGroups,
  onDeployments,
  onNavigate,
}: {
  project: string;
  service: string;
  problem: Exclude<HealthProblem, null>;
  // Already on Deployments: the failed build is right below, so the
  // jump button would go nowhere.
  onDeployments: boolean;
  serverState?: string;
  // The selector's label, for states the table above doesn't name.
  label: string;
  detail?: string;
  env?: KusoEnvironment;
  envGroup: string;
  otherEnvGroups: string[];
  onNavigate: (tab: string) => void;
}) {
  // Matches the header button and Deployments card while a revert is in flight.
  const reverting = useReverting(project, service, serverState === "rollout_failing");
  const label = reverting ? "Reverting…" : (serverState && PROBLEM_LABEL[serverState]) || fallbackLabel;
  const runtime = problem === "runtime";
  const danger = runtime || problem === "stuck";
  // On Deployments the failure card below names the cause; say it once.
  const shown = onDeployments && !runtime ? undefined : trimRepeatedCause(label, detail);
  return (
    <div
      role="alert"
      className={cn(
        "flex flex-wrap items-center gap-x-2 gap-y-1.5 px-3 py-2",
        danger ? "bg-[var(--error)]/5" : "bg-[var(--warning)]/5",
      )}
    >
      <AlertTriangle
        className={cn("h-3.5 w-3.5 shrink-0", danger ? "text-[var(--error)]" : "text-[var(--warning)]")}
      />
      <span className="text-xs font-medium text-[var(--text-primary)]">{label}</span>
      {shown ? (
        <span className="order-last min-w-0 basis-full text-xs text-[var(--text-secondary)] sm:order-none sm:line-clamp-1 sm:flex-1 sm:basis-0" title={shown}>
          {shown}
        </span>
      ) : (
        <span className="flex-1" />
      )}
      <div className="ml-auto flex shrink-0 items-center gap-1.5">
        {runtime ? (
          <>
            <BannerButton onClick={() => onNavigate("logs")} icon={ScrollText}>
              Logs
            </BannerButton>
            <RollbackControl project={project} service={service} env={env} envGroup={envGroup} otherEnvGroups={otherEnvGroups} />
            <RestartControl project={project} service={service} envGroup={envGroup} variant="button" />
          </>
        ) : onDeployments ? null : (
          <BannerButton onClick={() => onNavigate("deployments")} icon={Rocket}>
            Deployments
          </BannerButton>
        )}
      </div>
    </div>
  );
}

const headerButtonClass =
  "inline-flex items-center gap-1 rounded-md border border-[var(--border-subtle)] bg-[var(--bg-secondary)] h-7 px-2.5 text-xs font-medium text-[var(--text-secondary)] hover:border-[var(--border-strong)] hover:text-[var(--text-primary)] disabled:opacity-50 disabled:hover:brightness-100 aria-disabled:cursor-not-allowed aria-disabled:opacity-50";

function BannerButton({
  onClick,
  icon: Icon,
  children,
}: {
  onClick: () => void;
  icon: React.ComponentType<{ className?: string }>;
  children: React.ReactNode;
}) {
  return (
    <button type="button" onClick={onClick} className={headerButtonClass}>
      <Icon className="h-3 w-3" />
      {children}
    </button>
  );
}

// RestartControl rolls the env's pods in place (same image). "chip" is
// the amber "Restart to apply" diagnostic; "button" the plain action.
function RestartControl({
  project,
  service,
  envGroup,
  variant,
  title,
}: {
  project: string;
  service: string;
  envGroup: string;
  variant: "chip" | "button";
  title?: string;
}) {
  const [confirming, setConfirming] = useState(false);
  const restart = useRestartService(project, service);
  const canWrite = useCanOnProject(project, Perms.Deploy, envGroup);
  const qc = useQueryClient();

  const onConfirm = async () => {
    try {
      const snap = await snapshotRollout(project, service, envGroup);
      await restart.mutateAsync(envGroup);
      trackRollout(snap, {
        label: service,
        qc,
        rollingText: `Restarting ${service} (${envGroup})…`,
        doneText: `Restarted ${service} (${envGroup})`,
      });
      setConfirming(false);
    } catch (e) {
      toastError(e, "Restart failed");
    }
  };

  return (
    <>
      <ReasonTooltip reason={canWrite ? undefined : "Requires editor access on this project"}>
        <button
          type="button"
          disabled={restart.isPending}
          aria-disabled={!canWrite || undefined}
          onClick={() => {
            if (canWrite) setConfirming(true);
          }}
          title={canWrite ? (title ?? `Restart ${envGroup}`) : undefined}
          className={
            variant === "chip"
              ? "inline-flex items-center gap-1 rounded-md border border-[var(--info)]/45 bg-[var(--info-subtle)] h-7 px-2.5 text-xs font-medium text-[var(--info)] hover:brightness-110 disabled:opacity-50 aria-disabled:cursor-not-allowed aria-disabled:opacity-50"
              : headerButtonClass
          }
        >
          <RotateCw className={cn("h-3 w-3", restart.isPending && "animate-spin")} />
          {variant === "chip" ? "Restart to apply" : "Restart"}
        </button>
      </ReasonTooltip>
      <ConfirmDialog
        open={confirming}
        title={`Restart ${service}`}
        body={`Starts ${envGroup} again, running the same version.`}
        confirmLabel="Restart"
        destructive={false}
        pending={restart.isPending}
        onConfirm={onConfirm}
        onCancel={() => setConfirming(false)}
      />
    </>
  );
}

// WakeControl scales a sleeping env back up now instead of waiting for
// the next request to cold-start it. env undefined = production.
function WakeControl({ project, service, env }: { project: string; service: string; env?: string }) {
  const wake = useWakeService(project, service);
  const canWrite = useCanOnProject(project, Perms.Deploy, env ?? "production");
  const onWake = async () => {
    try {
      await wake.mutateAsync(env);
      toast.success(`Waking ${service}`);
    } catch (e) {
      toastError(e, "Wake failed");
    }
  };
  return (
    <ReasonTooltip reason={canWrite ? undefined : "Requires editor access on this project"}>
      <button
        type="button"
        disabled={wake.isPending}
        aria-disabled={!canWrite || undefined}
        onClick={() => {
          if (canWrite) void onWake();
        }}
        title={canWrite ? "Wake it now instead of on the next request" : undefined}
        className="inline-flex items-center gap-1 rounded-md border border-[var(--success)]/45 bg-[var(--success-subtle)] h-7 px-2.5 text-xs font-medium text-[var(--success)] hover:brightness-110 disabled:opacity-50 aria-disabled:cursor-not-allowed aria-disabled:opacity-50"
      >
        <Sun className="h-3 w-3" />
        {wake.isPending ? "Waking…" : "Wake"}
      </button>
    </ReasonTooltip>
  );
}

// RollbackControl points the selected env back at the newest succeeded
// build on its branch that is older than what's live. Hidden when no
// such build exists (the server rejects cross-branch rollbacks).
function RollbackControl({
  project,
  service,
  env,
  envGroup,
  otherEnvGroups,
}: {
  project: string;
  service: string;
  env?: KusoEnvironment;
  envGroup: string;
  otherEnvGroups: string[];
}) {
  const builds = useBuilds(project, service);
  const [confirming, setConfirming] = useState(false);
  const qc = useQueryClient();
  const canWrite = useCanOnProject(project, Perms.Deploy, envGroup);
  const target = useMemo(
    () =>
      pickRollbackTarget(builds.data ?? [], {
        envGroup,
        branch: env?.spec.branch,
      }),
    [builds.data, envGroup, env?.spec.branch],
  );
  const m = useMutation({
    meta: { skipGlobalErrorToast: true },
    mutationFn: async (buildId: string) => {
      const snap = await snapshotRollout(project, service, envGroup);
      await rollbackBuild(project, service, buildId, envGroup);
      return snap;
    },
    onSuccess: (snap) => {
      const to = (target && buildRefLabel(target, 7)) || target?.id || "the previous build";
      trackRollout(snap, {
        label: service,
        qc,
        rollingText: `Rolling ${envGroup} back to ${to}…`,
        doneText: `${envGroup} is back on ${to}`,
      });
      qc.invalidateQueries({ queryKey: ["projects", project, "services", service, "builds"] });
      qc.invalidateQueries({ queryKey: ["projects", project, "envs"] });
      invalidateProjectDescribe(qc, project);
      setConfirming(false);
    },
    onError: (e) => {
      toastError(e, "Rollback failed");
      setConfirming(false);
    },
  });
  if (!target) return null;
  const sha = buildRefLabel(target, 7) || target.id.slice(0, 8);
  const ageStamp = target.finishedAt ? relativeAge(target.finishedAt) : "";
  return (
    <>
      <button
        type="button"
        disabled={!canWrite || m.isPending}
        onClick={() => setConfirming(true)}
        title={
          canWrite
            ? `Roll ${envGroup} back to ${sha}${ageStamp ? ` (${ageStamp})` : ""}`
            : "Requires editor access on this project"
        }
        className="inline-flex items-center gap-1 rounded-md border border-[var(--warning)]/45 bg-[var(--warning-subtle)] h-7 px-2.5 text-xs font-medium text-[var(--warning)] hover:brightness-110 disabled:opacity-50 disabled:hover:brightness-100"
      >
        <Undo2 className="h-3 w-3" />
        Roll back
      </button>
      <ConfirmDialog
        open={confirming}
        title={`Roll ${envGroup} back to ${sha}`}
        body={
          <span>
            Rolls back <strong className="text-[var(--text-primary)]">{envGroup}</strong> only: it will run build{" "}
            <span className="font-mono text-[var(--text-primary)]">{sha}</span>
            {ageStamp ? ` (${ageStamp})` : ""}.{" "}
            {otherEnvGroups.length > 0
              ? `${otherEnvGroups.join(", ")} ${otherEnvGroups.length === 1 ? "keeps" : "keep"} running what ${otherEnvGroups.length === 1 ? "it runs" : "they run"} now. `
              : ""}
            Redeploy to roll forward again.
          </span>
        }
        confirmLabel="Roll back"
        destructive={false}
        pending={m.isPending}
        onConfirm={() => m.mutate(target.id)}
        onCancel={() => setConfirming(false)}
      />
    </>
  );
}

// relativeAge formats an ISO timestamp as a compact "Nm/Nh/Nd ago"
// suffix for header chips. Falls back to the empty string on parse
// failure so the chip degrades cleanly to "rollback to <sha>" with
// no time hint.
function relativeAge(iso: string): string {
  const t = Date.parse(iso);
  if (!Number.isFinite(t)) return "";
  const secs = Math.max(0, Math.round((Date.now() - t) / 1000));
  if (secs < 60) return `${secs}s ago`;
  const mins = Math.round(secs / 60);
  if (mins < 60) return `${mins}m ago`;
  const hours = Math.round(mins / 60);
  if (hours < 48) return `${hours}h ago`;
  const days = Math.round(hours / 24);
  return `${days}d ago`;
}

// EnvChip names the environment the header's actions and edits apply to.
function EnvChip({ env }: { env: string }) {
  return (
    <span
      title={`You're viewing and editing the ${env} environment`}
      className="inline-flex shrink-0 items-center gap-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-secondary)] px-1.5 py-px text-xs text-[var(--text-secondary)]"
    >
      <span className="text-[var(--text-tertiary)]">env</span>
      <span className="font-medium text-[var(--text-primary)]">{env}</span>
    </span>
  );
}

function UrlPill({ url, href, warning }: { url: string; href: string; warning?: DomainWarningInfo }) {
  const display = url.replace(/^https?:\/\//, "");
  return (
    <span className="inline-flex min-w-0 max-w-full items-center gap-0.5">
      <a
        href={href}
        title={`Open ${href}`}
        target="_blank"
        rel="noreferrer"
        className="inline-flex min-h-6 min-w-0 items-center gap-1 font-mono text-xs text-[var(--text-primary)] hover:underline"
      >
        <span className="truncate">{display}</span>
        <ExternalLink aria-hidden className="h-3 w-3 shrink-0 text-[var(--text-tertiary)]" />
      </a>
      <CopyButton value={url} label="Copy URL" size="xs" />
      {warning && <DomainWarning host={display} warning={warning} />}
    </span>
  );
}

const ROLLOUT_SLOW_MS = 10 * 60_000;

// useRolloutSlow flags a rollout still pending ROLLOUT_SLOW_MS after the
// spec write that started it (or, on servers that don't report that
// write, after this panel first saw it pending), so a rollout that never
// finishes stops reading as "Applying changes…" forever.
function useRolloutSlow(rolling: boolean, specWrittenAt?: string): boolean {
  const [seenAt, setSeenAt] = useState<number | null>(null);
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    setSeenAt(rolling ? Date.now() : null);
  }, [rolling]);
  const written = specWrittenAt ? Date.parse(specWrittenAt) : NaN;
  const since = Number.isNaN(written) ? seenAt : written;
  useEffect(() => {
    if (!rolling || since === null) return;
    const left = since + ROLLOUT_SLOW_MS - Date.now();
    if (left <= 0) return;
    const t = setTimeout(() => setNow(Date.now()), left + 50);
    return () => clearTimeout(t);
  }, [rolling, since]);
  return rolling && since !== null && now - since >= ROLLOUT_SLOW_MS;
}
