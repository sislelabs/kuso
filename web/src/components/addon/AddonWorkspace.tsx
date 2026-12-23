"use client";

import { ENV_GROUP_LABEL } from "@/lib/env-group";
import Link from "next/link";
import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState } from "react";
import { useAddons } from "@/features/projects";
import { Settled } from "@/components/shared/Settled";
import { Skeleton } from "@/components/ui/skeleton";
import { preloadOnIdle } from "@/lib/preload";
import { AddonIcon, addonLabel } from "@/components/addon/AddonIcon";
import { useCanOnProject, Perms, useNoWriteReason } from "@/features/auth";
import { X, ExternalLink, DatabaseBackup, Maximize2 } from "lucide-react";
import { StatusPill } from "@/components/ui/status-pill";
import {
  useAddonHealth,
  addonVersionLabel,
  useAddonBackups,
  useBackupNow,
  backupNowState,
  backupsApplicable,
  backupsListState,
} from "@/features/addons";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip";
import { addonHasPods } from "./overlay/LogsTab";
import type { KusoAddon } from "@/types/projects";
import { cn, serviceShortName } from "@/lib/utils";
import { escapeHandledAbove } from "@/lib/escape-layer";
import { useUnsavedGuard } from "@/lib/unsaved-guard";
import { lazyTab } from "@/components/shared/lazyTab";
import { QueryErrorState } from "@/components/shared/QueryErrorState";

import { OverviewTab } from "./overlay/OverviewTab";
import { OverlayTabs, type OverlayTabItem } from "@/components/service/overlay/OverlayTabs";
import { handOffFocusToPage, useOverlayKeyboard } from "@/components/service/overlay/useOverlayKeyboard";
import { useLeaveGuard, dirtyPanelKeys, type DirtyPanel } from "@/components/service/overlay/leaveGuard";
import { SaveBar } from "@/components/service/workspace/SaveBar";
import type { WorkspaceFrameArgs, WorkspaceVariant } from "@/components/service/workspace/ServiceWorkspace";
import { ProductionGateNote } from "@/components/shared/ProductionGateNote";

// Per-panel dirty registry, mirroring the service workspace: each form
// section (Configuration, Placement, Resync …) registers its dirty state
// + onSave/onDiscard so the shell renders one SaveBar and the leave guard
// asks before a tab switch or close drops typed values.
type AddonOverlayDirtyAPI = {
  setPanel: (key: string, entry: DirtyPanel) => void;
  clearPanel: (key: string) => void;
  project: string;
  addon: string;
};
const AddonOverlayDirtyContext = createContext<AddonOverlayDirtyAPI | null>(null);
export const addonDraftKey = (project: string, addon: string, panel: string) => `addon:${project}/${addon}/${panel}`;
export function useAddonOverlayDirty(
  panelKey: string,
  dirty: boolean,
  opts?: {
    // unknown: callers commonly pass a mutateAsync() returning the typed
    // response; only whether it rejects matters here.
    onSave?: () => unknown;
    onDiscard?: () => void;
    saving?: boolean;
    saveError?: string;
    // Comes back after signing in again (addonDraftKey reads it).
    draft?: () => unknown;
  }
) {
  const api = useContext(AddonOverlayDirtyContext);
  useUnsavedGuard(addonDraftKey(api?.project ?? "", api?.addon ?? "", panelKey), dirty, {
    label: "Addon settings",
    onDiscard: opts?.onDiscard,
    draft: opts?.draft,
  });
  // Callers pass fresh closures every render; read them through refs so
  // registering doesn't loop setPanel → re-render forever.
  const onSaveRef = useRef(opts?.onSave);
  const onDiscardRef = useRef(opts?.onDiscard);
  useEffect(() => {
    onSaveRef.current = opts?.onSave;
    onDiscardRef.current = opts?.onDiscard;
  });
  const hasSave = !!opts?.onSave;
  const hasDiscard = !!opts?.onDiscard;
  useEffect(() => {
    if (!api) return;
    api.setPanel(panelKey, {
      dirty,
      onSave: hasSave ? () => onSaveRef.current?.() : undefined,
      onDiscard: hasDiscard ? () => onDiscardRef.current?.() : undefined,
      saving: opts?.saving,
      saveError: opts?.saveError,
    });
    return () => api.clearPanel(panelKey);
  }, [api, panelKey, dirty, hasSave, hasDiscard, opts?.saving, opts?.saveError]);
}

// Several forms can live on one tab; the one bar saves and discards them all.
function mergeDirty(panels: Record<string, DirtyPanel>): DirtyPanel | undefined {
  const forms = Object.values(panels).filter((p) => p.dirty && p.onSave);
  if (forms.length === 0) return undefined;
  return {
    dirty: true,
    onSave: async () => {
      for (const p of forms) await p.onSave?.();
    },
    onDiscard: () => forms.forEach((p) => p.onDiscard?.()),
    saving: forms.some((p) => p.saving),
    saveError: forms.find((p) => p.saveError)?.saveError,
  };
}

type Tab = "overview" | "logs" | "backups" | "sql" | "vulnerabilities" | "settings";
// No icons: same tab language as the service overlay.
const TABS: OverlayTabItem<Tab>[] = [
  { id: "overview", label: "Overview", chord: "o" },
  { id: "logs", label: "Logs", chord: "l" },
  { id: "backups", label: "Backups", chord: "b" },
  { id: "sql", label: "Data", chord: "q" },
  { id: "vulnerabilities", label: "Vulnerabilities", chord: "u" },
  { id: "settings", label: "Settings", chord: "s" },
];

// Loaded with the tab, like the service workspace; Overview is the default.
const TAB_IMPORTS = {
  logs: () => import("./overlay/LogsTab"),
  backups: () => import("./overlay/BackupsTab"),
  sql: () => import("./overlay/SQLTab"),
  vulnerabilities: () => import("./overlay/VulnerabilitiesTab"),
  settings: () => import("./overlay/SettingsTab"),
};
const LogsTab = lazyTab(() => TAB_IMPORTS.logs().then((m) => m.LogsTab));
const BackupsTab = lazyTab(() => TAB_IMPORTS.backups().then((m) => m.BackupsTab));
const SQLTab = lazyTab(() => TAB_IMPORTS.sql().then((m) => m.SQLTab));
const VulnerabilitiesTab = lazyTab(() => TAB_IMPORTS.vulnerabilities().then((m) => m.VulnerabilitiesTab));
const SettingsTab = lazyTab(() => TAB_IMPORTS.settings().then((m) => m.SettingsTab));

// Slugs people guess from the label, or that older links carry.
const TAB_ALIASES: Partial<Record<string, Tab>> = { data: "sql", vulns: "vulnerabilities" };

interface Props {
  variant: WorkspaceVariant;
  project: string;
  // Full CR name (<project>-<addon>).
  addon: string | null;
  // Requested tab (?tab=). Falls back to "overview".
  defaultTab?: string;
  onTabChange?: (tab: string) => void;
  // Puts the held addon back in the URL after "Keep editing" on a switch.
  onRestore?: (addon: string, tab: string) => void;
  // Peek only.
  onClose?: () => void;
  onOpenPage?: (tab: string) => void;
  frame?: (args: WorkspaceFrameArgs) => React.ReactNode;
}

// AddonWorkspace is everything about one addon (header, tabs, panels,
// SaveBar, leave guard), rendered by the AddonOverlay peek and by the
// full page at /projects/<p>/addons/<a>.
export function AddonWorkspace({
  variant,
  project,
  addon: addonProp,
  defaultTab,
  onTabChange,
  onRestore,
  onClose,
  onOpenPage,
  frame,
}: Props) {
  const page = variant === "page";
  const [tab, setTab] = useState<Tab>("overview");
  const tabRef = useRef(tab);
  tabRef.current = tab;
  const rootRef = useRef<HTMLDivElement>(null);

  const [panels, setPanels] = useState<Record<string, DirtyPanel>>({});
  const anyDirty = dirtyPanelKeys(panels).length > 0;
  // A new addon prop while a form is dirty keeps the current addon on
  // screen until the user decides.
  const [shown, setShown] = useState(addonProp);
  const [declined, setDeclined] = useState<string | null | undefined>(undefined);
  if (addonProp !== shown && (!anyDirty || !shown)) setShown(addonProp);
  const holding = addonProp !== shown && anyDirty && !!shown;
  const dirtyAPI = useMemo<AddonOverlayDirtyAPI>(
    () => ({
      project,
      addon: shown ?? "",
      setPanel: (key, entry) => {
        setPanels((prev) => ({ ...prev, [key]: entry }));
      },
      clearPanel: (key) => {
        setPanels((prev) => {
          const next = { ...prev };
          delete next[key];
          return next;
        });
      },
    }),
    [project, shown]
  );
  const clearPanels = useCallback(() => setPanels({}), []);
  const { guard, dialog: leaveDialog } = useLeaveGuard(panels, clearPanels);
  useEffect(() => {
    if (!holding) {
      setDeclined(undefined);
      return;
    }
    if (declined === addonProp) return;
    const held = shown;
    guard(
      addonProp ? "switching to another addon" : "closing",
      () => setShown(addonProp),
      () => {
        setDeclined(addonProp);
        if (held) onRestore?.(held, tabRef.current);
      },
    );
  }, [holding, declined, addonProp, shown, guard, onRestore]);
  const addon = shown;
  const open = !!addon;

  const guardedSetTab = (next: Tab) => {
    if (next === tab) return;
    guard("switching tabs", () => {
      setTab(next);
      onTabChange?.(next);
    });
  };
  const guardedClose = useCallback(() => {
    guard("closing", () => {
      setPanels({});
      onClose?.();
    });
  }, [guard, onClose]);
  const openPage = useCallback(() => {
    if (!onOpenPage) return;
    guard("opening the full page", () => {
      setPanels({});
      handOffFocusToPage();
      onOpenPage(tabRef.current);
    });
  }, [guard, onOpenPage]);

  // The URL is the source of truth for the tab. Panels are only reset
  // when the addon itself changes — resetting on a tab change would wipe
  // the registration the new tab just made.
  useEffect(() => {
    setPanels({});
  }, [addon]);
  const onTabChangeRef = useRef(onTabChange);
  onTabChangeRef.current = onTabChange;
  useEffect(() => {
    // While a dirty form holds the old addon, ?tab= belongs to the next one.
    if (!addon || holding) return;
    const requested = (defaultTab && TAB_ALIASES[defaultTab]) ?? defaultTab;
    const next = TABS.find((t) => t.id === requested)?.id ?? "overview";
    if (next !== tabRef.current) {
      guard("switching tabs", () => setTab(next), () => onTabChangeRef.current?.(tabRef.current));
    }
    if (!defaultTab) onTabChangeRef.current?.("overview");
  }, [addon, defaultTab, holding, guard]);

  useEffect(() => {
    if (!open || !onClose) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== "Escape") return;
      // A dialog opened from inside (restore confirm, …) handles its own
      // Escape; don't also close the overlay under it.
      if (escapeHandledAbove(e, rootRef.current?.closest<HTMLElement>("[role=dialog]") ?? rootRef.current)) return;
      guardedClose();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [open, onClose, guardedClose]);

  useEffect(() => {
    if (!open) return;
    if (tab !== "overview") void TAB_IMPORTS[tab]().catch(() => {});
    return preloadOnIdle(Object.values(TAB_IMPORTS));
  }, [open, tab]);

  const addons = useAddons(project);
  const data = (addons.data ?? []).find((a) => a.metadata.name === addon);
  const kind = data?.spec.kind ?? "";
  // The SQL browser works against any postgres-wire addon.
  const isSQLCapable = kind === "postgres" || kind === "postgres-ha";
  const canSQL = useCanOnProject(project, Perms.SQLRead, data?.metadata.labels?.[ENV_GROUP_LABEL] ?? "");
  const canWriteAddon = useCanOnProject(project, Perms.AddonsWrite, data?.metadata.labels?.[ENV_GROUP_LABEL]);
  // Until the addon loads, keep the slots of the tabs it most likely has,
  // so they don't pop in between the others (or under ?tab=backups).
  const loading = !data && addons.isPending;
  const visibleTabs = TABS.filter((t) => {
    if (t.id === "logs") return loading || addonHasPods(data);
    if (t.id === "backups") return loading || backupsApplicable(data);
    if (t.id === "sql") return (loading || isSQLCapable) && canSQL;
    if (t.id === "settings") return canWriteAddon;
    return true;
  });
  useOverlayKeyboard({
    open,
    panelRef: rootRef,
    restoreKey: addon ? `addon:${addon}` : undefined,
    manageFocus: !page,
    keys: onOpenPage ? { o: openPage } : undefined,
    chords: Object.fromEntries(visibleTabs.map((t) => [t.chord as string, () => guardedSetTab(t.id)])),
  });

  // The Data browser is full-bleed on the page; the rest read better at a measure.
  const width = page ? cn("flow-root w-full", tab === "sql" ? "h-full max-w-none" : "max-w-[75rem] lg:px-3 lg:py-2") : "h-full";
  const saveEntry = mergeDirty(panels);

  const content = open ? (
    <div ref={rootRef} tabIndex={-1} className="flex h-full min-h-0 flex-col outline-none short:min-h-[32rem]">
      <AddonHeader
        project={project}
        addon={addon ?? ""}
        kind={kind}
        cr={data}
        page={page}
        onOpenBackups={() => guardedSetTab("backups")}
        onOpenPage={onOpenPage ? openPage : undefined}
        onClose={onClose ? guardedClose : undefined}
      />

      <OverlayTabs
        tabs={visibleTabs.filter((t) => t.id !== "settings")}
        pinned={visibleTabs.find((t) => t.id === "settings")}
        active={tab}
        onChange={guardedSetTab}
        idPrefix="addon-overlay"
        label="Addon sections"
        inset={page ? "px-3 lg:px-5" : undefined}
      />

      <div className="relative flex min-h-0 flex-1 flex-col">
        <div
          id="addon-overlay-panel"
          role="tabpanel"
          aria-labelledby={`addon-overlay-tab-${tab}`}
          className="relative min-h-0 flex-1 overflow-y-auto [scrollbar-gutter:stable]"
        >
          <AddonOverlayDirtyContext.Provider value={dirtyAPI}>
            <div className={width}>
              {data && <ProductionGateNote project={project} env={data.metadata.labels?.[ENV_GROUP_LABEL]} className="px-5 pt-4" />}
              {!data && addons.isError ? (
                <div className="p-6">
                  <QueryErrorState what="addon" error={addons.error} onRetry={() => void addons.refetch()} />
                </div>
              ) : !data && addons.isSuccess ? (
                <div className="p-6">
                  <p className="text-sm text-[var(--text-secondary)]">
                    No addon called <span className="font-mono">{addon}</span> in {project}.
                  </p>
                </div>
              ) : !data ? (
                <TabSkeleton />
              ) : tab === "overview" ? (
                <Settled key="overview" skeleton={<TabSkeleton />}>
                  <OverviewTab project={project} addon={addon!} kind={kind} cr={data} onLogs={() => guardedSetTab("logs")} />
                </Settled>
              ) : tab === "logs" ? (
                <LogsTab project={project} addon={serviceShortName(project, addon!)} />
              ) : tab === "backups" ? (
                <Settled key="backups" skeleton={<TabSkeleton />}>
                  <BackupsTab project={project} addon={addon!} />
                </Settled>
              ) : tab === "sql" ? (
                <SQLTab project={project} addon={addon!} />
              ) : tab === "vulnerabilities" ? (
                <VulnerabilitiesTab key={addon} project={project} addon={addon!} />
              ) : !canWriteAddon ? (
                <p className="p-5 text-sm text-[var(--text-secondary)]">Changing this addon needs editor access on the project.</p>
              ) : (
                <SettingsTab project={project} addon={addon!} cr={data} onClose={guardedClose} />
              )}
            </div>
          </AddonOverlayDirtyContext.Provider>
        </div>
        <SaveBar entry={saveEntry} />
      </div>
    </div>
  ) : null;

  return (
    <>
      {frame ? frame({ open, label: `Addon ${addon ?? ""}`, content, requestClose: guardedClose, tab }) : content}
      {leaveDialog}
    </>
  );
}

function TabSkeleton() {
  return (
    <div className="space-y-4 p-5">
      <Skeleton className="h-36 w-full" />
      <Skeleton className="h-11 w-full" />
      <Skeleton className="h-20 w-full" />
      <Skeleton className="h-44 w-full" />
    </div>
  );
}

const headerButtonClass =
  "inline-flex h-8 items-center gap-1.5 rounded-md border border-[var(--border-subtle)] bg-[var(--bg-secondary)] px-2.5 text-xs font-medium text-[var(--text-secondary)] hover:border-[var(--border-strong)] hover:text-[var(--text-primary)] disabled:opacity-50 aria-disabled:cursor-not-allowed aria-disabled:opacity-50 aria-disabled:hover:border-[var(--border-subtle)] aria-disabled:hover:text-[var(--text-secondary)]";

// AddonHeader matches the service overlay's header: icon, name + status
// pill, a context line, then the actions you reach for on a datastore.
function AddonHeader({
  project,
  addon,
  kind,
  cr,
  onOpenBackups,
  onOpenPage,
  onClose,
  page,
}: {
  project: string;
  addon: string;
  kind: string;
  cr?: KusoAddon;
  onOpenBackups: () => void;
  onOpenPage?: () => void;
  onClose?: () => void;
  page: boolean;
}) {
  const health = useAddonHealth(project, addon, cr);
  const version = cr?.spec.version;
  const publicPort = cr?.spec.publicTCP?.enabled ? cr.spec.publicTCP.port : undefined;
  // Same naming as the canvas and the service overlay: the short name is
  // the title, the real resource name sits underneath.
  const displayName = serviceShortName(project, addon);
  const TitleTag = page ? "h1" : "h2";
  return (
    <header
      className={cn(
        "flex shrink-0 items-start gap-2 border-b border-[var(--border-subtle)] bg-[var(--bg-secondary)]/40",
        page ? "px-4 py-4 sm:gap-3 sm:px-6 lg:px-8 lg:py-6" : "px-3 py-3 sm:gap-3 sm:px-5",
      )}
    >
      <span
        className={cn(
          "mt-0.5 inline-flex shrink-0 items-center justify-center text-[var(--text-primary)]",
          page
            ? "h-11 w-11 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-elevated)] shadow-[var(--shadow-sm)]"
            : "h-9 w-9 rounded-md bg-[var(--bg-tertiary)]",
        )}
      >
        <AddonIcon kind={kind} />
      </span>
      <div className="flex min-w-0 flex-1 flex-wrap items-start justify-between gap-x-3 gap-y-2">
        <div className="min-w-0">
        <div className="flex items-center gap-2">
          <TitleTag className={cn("truncate font-heading font-semibold tracking-tight", page ? "text-2xl" : "text-lg")} title={addon}>
            {displayName}
          </TitleTag>
          {cr && <StatusPill status={health.status} detail={health.detail} />}
        </div>
        <div className="mt-1 flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 text-xs text-[var(--text-secondary)]">
          <span className="min-w-0 truncate">
            {page && (
              <>
                {project}
                <span aria-hidden className="px-1 text-[var(--text-tertiary)]">/</span>
                <span className="font-mono">{addon}</span>
                <span aria-hidden className="px-1 text-[var(--text-tertiary)]">·</span>
              </>
            )}
            <span>{addonVersionLabel(addonLabel(kind), version, health.runningVersion)}</span>
          </span>
          {publicPort ? (
            <span className="rounded border border-[var(--warning)]/40 px-1.5 py-px text-[var(--warning)]">Public · port {publicPort}</span>
          ) : cr && !cr.spec.external ? (
            <span className="text-[var(--text-tertiary)]">Private network only</span>
          ) : null}
        </div>
        </div>
        {/* On a phone the actions are their own row; hold it while the addon loads. */}
        {!cr && <div aria-hidden className="h-8 w-full sm:hidden" />}
        {(backupsApplicable(cr) || cr?.spec.webUI?.enabled) && (
        <div className="flex flex-wrap items-center gap-1.5 sm:flex-row-reverse sm:pt-0.5">
          {backupsApplicable(cr) && (
            <BackupNowButton project={project} addon={addon} cr={cr} onOpenBackups={onOpenBackups} />
          )}
          {/* Only addons whose spec.webUI is on (mailpit/nats today); the
              proxy requires the dashboard session. */}
          {cr?.spec.webUI?.enabled && (
            <a
              href={`/api/projects/${project}/addons/${addon}/webui/`}
              target="_blank"
              rel="noreferrer"
              title="Open the addon's built-in web console"
              className={headerButtonClass}
            >
              Open web UI
              <ExternalLink className="h-3 w-3" aria-hidden />
            </a>
          )}
        </div>
        )}
      </div>
      {onOpenPage ? (
        <button
          type="button"
          onClick={onOpenPage}
          title="Open the full page (O)"
          aria-label="Open the full page"
          aria-keyshortcuts="O"
          className="hidden h-8 w-8 shrink-0 items-center justify-center rounded-md text-[var(--text-tertiary)] hover:bg-[var(--bg-tertiary)] hover:text-[var(--text-primary)] sm:inline-flex"
        >
          <Maximize2 aria-hidden className="h-4 w-4" />
        </button>
      ) : null}
      {onClose ? (
        <button
          type="button"
          onClick={onClose}
          aria-label="Close"
          className="inline-flex h-8 w-8 shrink-0 items-center justify-center rounded-md text-[var(--text-tertiary)] hover:bg-[var(--bg-tertiary)] hover:text-[var(--text-primary)]"
        >
          <X className="h-4 w-4" />
        </button>
      ) : null}
    </header>
  );
}

// BackupNowButton is the overlay's only "Back up now". backupNowState
// holds the rules; a blocked button stays focusable (aria-disabled) so
// hover and keyboard users can still read why.
function BackupNowButton({
  project,
  addon,
  cr,
  onOpenBackups,
}: {
  project: string;
  addon: string;
  cr?: KusoAddon;
  onOpenBackups: () => void;
}) {
  const canWrite = useCanOnProject(project, Perms.AddonsWrite, cr?.metadata.labels?.[ENV_GROUP_LABEL]);
  const noWrite = useNoWriteReason(project, cr?.metadata.labels?.[ENV_GROUP_LABEL]);
  const list = useAddonBackups(project, addon);
  const run = useBackupNow(project, addon);
  const listState = backupsListState(list);
  const state = backupNowState(cr, { canWrite, noWrite, list: listState });
  const blocked = !state.enabled || run.isPending;
  const reasonId = `backup-now-reason-${addon}`;
  // The two blockers you can fix from here get the fix inline.
  const fixable = !state.enabled && canWrite && cr?.spec.kind === "postgres" && !cr.spec.external && !cr.spec.useInstanceAddon;
  // S3 comes first: a schedule without it still backs up nothing.
  const fix = !fixable
    ? null
    : listState.kind === "no-s3"
      ? { text: "Needs S3 storage", action: "Set up S3", href: "/settings/backups#s3-storage" }
      : !cr?.spec.backup?.schedule?.trim()
        ? { text: "Needs a backup schedule", action: "Set one up", onClick: onOpenBackups }
        : null;
  return (
    <>
      <Tooltip>
        <TooltipTrigger
          render={
            <button
              type="button"
              aria-disabled={blocked || undefined}
              aria-describedby={reasonId}
              onClick={() => {
                if (!blocked) run.mutate();
              }}
              className={headerButtonClass}
            >
              <DatabaseBackup className="h-3 w-3" aria-hidden />
              {run.isPending ? "Starting…" : "Back up now"}
            </button>
          }
        />
        <TooltipContent side="bottom" className="block max-w-64 text-left">
          {state.reason}
        </TooltipContent>
      </Tooltip>
      {/* Outside the button so it describes it without joining its name. */}
      <span id={reasonId} className="sr-only">
        {state.reason}
      </span>
      {/* A blocked button says why in plain sight, not only on hover. */}
      {!fix && !state.enabled && !!cr && listState.kind !== "loading" && (
        <span className="text-xs text-[var(--text-tertiary)]">{state.reason}</span>
      )}
      {fix && (
        <span className="inline-flex items-center gap-1 text-xs text-[var(--text-tertiary)]">
          {fix.text}
          <span aria-hidden>·</span>
          {fix.href ? (
            <Link href={fix.href} className="font-medium text-[var(--link)] hover:underline">
              {fix.action}
            </Link>
          ) : (
            <button type="button" onClick={fix.onClick} className="font-medium text-[var(--link)] hover:underline">
              {fix.action}
            </button>
          )}
        </span>
      )}
    </>
  );
}
