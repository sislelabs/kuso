"use client";

import { useEffect, useState, useSyncExternalStore } from "react";
import dynamic from "next/dynamic";
import { Button } from "@/components/ui/button";
import { ConfirmDialog } from "@/components/shared/ConfirmDialog";
import { useCanOnProject, Perms, useProductionGate } from "@/features/auth";
import { useQueries } from "@tanstack/react-query";
import {
  adoptStagedService,
  countServiceChanges,
  discardProject,
  hasUnpersistedStaged,
  lostNames,
  onStagedReviewRequest,
  useStagedProject,
  useStagedSync,
  type RemoteStagedChange,
} from "@/features/staged";
import { getService } from "@/features/services/api";
import { serviceQueryKey } from "@/features/services/hooks";
import { preloadOnIdle } from "@/lib/preload";
import { reviewItemCount } from "./plan";
import { cn } from "@/lib/utils";
import { useAnnounceChange } from "@/components/shared/LiveAnnouncer";
import { resourceGroup } from "@/lib/env-group";

// The review brings the settings and variables code with it, so it loads
// once something is staged.
const importReview = () => import("./StagedReviewDialog");
const StagedReviewDialog = dynamic(() => importReview().then((m) => m.StagedReviewDialog), { ssr: false });

// Page shells mount a fixed bar; the settings and variables panels mount
// a sticky one at the end of their content. The sticky one wins while
// it's mounted: it sits in the panel's own scroll flow (so it never
// covers the last rows) and stays visible above the overlay, which would
// otherwise hide a viewport-fixed bar. There's never two.
let stickyBars = 0;
const barListeners = new Set<() => void>();
function setStickyBars(delta: number) {
  stickyBars += delta;
  for (const l of barListeners) l();
}
function useStickyBarMounted(): boolean {
  return useSyncExternalStore(
    (fn) => {
      barListeners.add(fn);
      return () => barListeners.delete(fn);
    },
    () => stickyBars > 0,
    () => false,
  );
}

// --staged-bar-space is the room the fixed bar takes at the bottom of the
// viewport (0 while it's hidden). Scroll containers it can overlap pad
// and scroll-pad their end by it with the pad-fixed-bars utility.
// Other fixed bars (the nodes save bar) reserve theirs the same way.
const SPACE_VAR = "--staged-bar-space";
export function useReserveBarSpace(el: HTMLElement | null) {
  useEffect(() => {
    if (!el) return;
    const root = document.documentElement;
    const apply = () => {
      const r = el.getBoundingClientRect();
      // Height plus its offset from the viewport bottom plus a gap.
      root.style.setProperty(SPACE_VAR, `${Math.ceil(window.innerHeight - r.top + 12)}px`);
    };
    apply();
    const ro = new ResizeObserver(apply);
    ro.observe(el);
    window.addEventListener("resize", apply);
    return () => {
      ro.disconnect();
      window.removeEventListener("resize", apply);
      root.style.removeProperty(SPACE_VAR);
    };
  }, [el]);
}

// StagedChangesBar is the one place staged edits get deployed: "3 changes
// across 2 services · Review · Discard all". Mount it once per surface
// that shows a project (canvas, service page, service panel). It renders
// nothing while nothing is staged.
//
// placement="fixed" pins it to the bottom of the viewport (page shells);
// "sticky" keeps it at the bottom of the nearest scroll container (inside
// a panel).
export function StagedChangesBar({
  project,
  placement = "fixed",
  className,
}: {
  project: string;
  placement?: "fixed" | "sticky";
  className?: string;
}) {
  const staged = useStagedProject(project);
  const [reviewOpen, setReviewOpen] = useState(false);
  // Stays mounted after the first open, so closing animates and keeps the note.
  const [reviewed, setReviewed] = useState(false);
  if (reviewOpen && !reviewed) setReviewed(true);
  const panelHasBar = useStickyBarMounted();
  const hidden = placement === "fixed" && panelHasBar;
  const teammates = useStagedSync(project).filter((c) => countServiceChanges(c.data) > 0);
  useEffect(() => {
    if (placement !== "sticky") return;
    setStickyBars(1);
    return () => setStickyBars(-1);
  }, [placement]);
  const [fixedEl, setFixedEl] = useState<HTMLDivElement | null>(null);
  const [barEl, setBarEl] = useState<HTMLDivElement | null>(null);
  const [confirmDiscard, setConfirmDiscard] = useState(false);
  const services = Object.keys(staged ?? {}).sort();
  // The same count the review shows (rows, not raw form fields).
  const svcQueries = useQueries({
    queries: services.map((s) => ({
      queryKey: serviceQueryKey(project, s),
      queryFn: () => getService(project, s),
      staleTime: 30_000,
    })),
  });
  // Production's, unless every service staged here is another environment's.
  const stagedEnv = svcQueries.map((q) => q.data && resourceGroup(q.data.metadata.labels)).find((g) => !g || g === "production") ?? (
    svcQueries.length > 0 ? resourceGroup(svcQueries[0]?.data?.metadata.labels) : undefined
  );
  const canWrite = useCanOnProject(project, Perms.ServicesWrite, stagedEnv);
  const gate = useProductionGate(project, stagedEnv);
  const counts = services.map((s, i) => reviewItemCount(svcQueries[i]?.data, staged?.[s]));
  const changes = counts.reduce((n, c) => n + c, 0);
  const changedServices = services.filter((_, i) => (counts[i] ?? 0) > 0);
  useWarnOnUnload(project);
  const anyStaged = services.length > 0;
  useEffect(() => (anyStaged ? preloadOnIdle([importReview]) : undefined), [anyStaged]);
  const lost = services.reduce((n, s) => n + lostNames(staged?.[s]).length, 0);
  const failed = services.some((s) => Object.keys(staged?.[s]?.errors ?? {}).length > 0);

  // ⌘⇧Enter / Ctrl⇧Enter opens the review from anywhere on the page.
  useEffect(() => {
    if (changes === 0 || !canWrite || hidden) return;
    const onKey = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.shiftKey && e.key === "Enter") {
        e.preventDefault();
        setReviewOpen(true);
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [changes, canWrite, hidden]);

  useEffect(() => {
    if (!canWrite || hidden) return;
    return onStagedReviewRequest(project, () => setReviewOpen(true));
  }, [project, canWrite, hidden]);

  useReserveBarSpace(placement === "fixed" && !hidden && changes > 0 ? fixedEl : null);
  useKeepFocusClear(!hidden && changes > 0 ? barEl : null);
  useAnnounceChange(String(changes), (n) => (n === "0" ? "No staged changes" : `${n} staged ${n === "1" ? "change" : "changes"}`), !hidden);

  if (hidden) return null;
  if (changes === 0 && !reviewOpen) {
    return teammates.length > 0 ? <TeammatesStaged changes={teammates} project={project} placement={placement} className={className} /> : null;
  }
  return (
    <>
      {changes > 0 && (
        <div
          ref={placement === "fixed" ? setFixedEl : undefined}
          className={cn(
            "pointer-events-none z-30 flex justify-center px-3",
            // On phones the bar clears the bottom nav; the space it reserves
            // moves a service page's action bar above it.
            placement === "fixed"
              ? "fixed inset-x-0 bottom-[calc(var(--mobile-nav-h)+0.5rem+env(safe-area-inset-bottom))] sm:bottom-4"
              : "sticky bottom-3",
            className,
          )}
        >
          <div
            ref={setBarEl}
            role="region"
            aria-label="Staged changes"
            className="pointer-events-auto flex max-w-full flex-wrap items-center relative gap-x-3 gap-y-2 rounded-lg border border-[var(--accent)]/40 bg-[var(--bg-elevated)] py-2 pr-2 pl-3 shadow-[var(--shadow-lg)]"
          >
            <span className="inline-flex min-w-0 items-center gap-2 text-[13px] text-[var(--text-primary)]">
              <span
                aria-hidden
                className={cn("h-2 w-2 shrink-0 rounded-full", failed ? "bg-[var(--error)]" : "bg-[var(--accent)]")}
              />
              <span>
                <span className="font-medium">
                  {changes} staged<span className="max-sm:sr-only"> {changes === 1 ? "change" : "changes"}</span>
                </span>
                {changedServices.length > 1 && (
                  <span className="text-[var(--text-secondary)] max-sm:sr-only"> across {changedServices.length} services</span>
                )}
                {changedServices.length === 1 && <span className="text-[var(--text-secondary)] max-sm:sr-only"> to {changedServices[0]}</span>}
                {lost > 0 && (
                  <span className="text-[var(--warning)]">
                    {" "}· {lost} {lost === 1 ? "needs its value" : "need their values"} again
                  </span>
                )}
                {failed && <span className="text-[var(--error)]"> · some failed</span>}
                {teammates.length > 0 && (
                  <span className="text-[var(--text-secondary)]"> · {teammateSummary(teammates)}</span>
                )}
              </span>
            </span>
            <div className="flex flex-wrap items-center gap-1.5">
              {!canWrite && <span className="text-xs text-[var(--text-secondary)]">{gate ?? "Read-only for your role"}</span>}
              {/* Discard needs no role: a change that can't be deployed must
                  still be droppable, or it sits in the bar on every page. */}
              <Button variant="ghost" size="sm" onClick={() => setConfirmDiscard(true)}>
                Discard all
              </Button>
              {canWrite && (
                <Button size="sm" onClick={() => setReviewOpen(true)} title="Review and deploy (⌘⇧↵)">
                  <span>Review<span className="max-sm:sr-only"> and deploy</span></span>
                </Button>
              )}
            </div>
          </div>
        </div>
      )}
      {reviewed && <StagedReviewDialog project={project} open={reviewOpen} onOpenChange={setReviewOpen} />}
      <ConfirmDialog
        open={confirmDiscard}
        title="Discard all staged changes?"
        body={`${changes} ${changes === 1 ? "change" : "changes"} across ${changedServices.length} ${changedServices.length === 1 ? "service" : "services"} will be dropped. Nothing deployed changes.`}
        confirmLabel="Discard all"
        destructive
        onCancel={() => setConfirmDiscard(false)}
        onConfirm={() => {
          discardProject(project);
          setConfirmDiscard(false);
        }}
      />
    </>
  );
}

// teammateSummary: "ana has 2 staged on api" / "2 teammates have staged changes".
function teammateSummary(changes: readonly RemoteStagedChange[]): string {
  const people = [...new Set(changes.map((c) => c.username || "a teammate"))];
  if (people.length > 1) return `${people.length} teammates have staged changes`;
  const n = changes.reduce((sum, c) => sum + countServiceChanges(c.data), 0);
  const services = [...new Set(changes.map((c) => c.service))];
  return `${people[0]} has ${n} staged ${n === 1 ? "change" : "changes"} on ${services.length === 1 ? services[0] : `${services.length} services`}`;
}

// TeammatesStaged: nothing staged here, but a teammate has edits waiting.
// Continuing copies them into this tab (their copy stays theirs); a secret
// they typed comes across blank, to be typed again.
function TeammatesStaged({
  changes,
  project,
  placement,
  className,
}: {
  changes: readonly RemoteStagedChange[];
  project: string;
  placement: "fixed" | "sticky";
  className?: string;
}) {
  const canWrite = useCanOnProject(project, Perms.ServicesWrite);
  return (
    <div
      className={cn(
        "pointer-events-none z-30 flex justify-center px-3",
        placement === "fixed"
          ? "fixed inset-x-0 bottom-[calc(var(--mobile-nav-h)+0.5rem+env(safe-area-inset-bottom))] sm:bottom-4"
          : "sticky bottom-3",
        className,
      )}
    >
      <div
        role="region"
        aria-label="Teammates' staged changes"
        className="pointer-events-auto flex max-w-full flex-wrap items-center gap-x-3 gap-y-2 rounded-lg border border-[var(--border-default)] bg-[var(--bg-elevated)] py-2 pr-2 pl-3 shadow-[var(--shadow-lg)]"
      >
        <span className="text-[13px] text-[var(--text-secondary)]">
          {teammateSummary(changes)}, not deployed yet.
        </span>
        {canWrite && (
          <Button
            size="sm"
            variant="outline"
            onClick={() => {
              for (const c of changes) adoptStagedService(project, c.service, c.data);
            }}
          >
            Continue their changes
          </Button>
        )}
      </div>
    </div>
  );
}

// useKeepFocusClear scrolls the focused control up when the bar sits on
// top of it: the bar appears on the first keystroke, often right over
// the field being typed into, and later focus moves can land under it.
function useKeepFocusClear(bar: HTMLElement | null) {
  useEffect(() => {
    if (!bar) return;
    const clear = (el: Element | null) => {
      if (!(el instanceof HTMLElement) || bar.contains(el) || el === document.body) return;
      const r = el.getBoundingClientRect();
      const top = bar.getBoundingClientRect().top - 12;
      if (r.bottom <= top || r.top >= bar.getBoundingClientRect().bottom) return;
      let scroller: HTMLElement | null = el.parentElement;
      while (scroller && !/(auto|scroll)/.test(getComputedStyle(scroller).overflowY)) scroller = scroller.parentElement;
      const delta = r.bottom - top;
      if (scroller) scroller.scrollBy({ top: delta });
      else window.scrollBy({ top: delta });
    };
    clear(document.activeElement);
    const onFocus = (e: FocusEvent) => clear(e.target as Element | null);
    document.addEventListener("focusin", onFocus);
    return () => document.removeEventListener("focusin", onFocus);
  }, [bar]);
}

// useWarnOnUnload asks before a reload or tab close would drop staged
// edits. Most survive a reload and a closed tab (sessionStorage and the
// server copy); secret values and write-only fields are never stored, so
// those would be lost.
function useWarnOnUnload(project: string) {
  const staged = useStagedProject(project);
  const atRisk = !!staged && hasUnpersistedStaged(project);
  useEffect(() => {
    if (!atRisk) return;
    const onUnload = (e: BeforeUnloadEvent) => {
      if (!hasUnpersistedStaged(project)) return;
      e.preventDefault();
      // Chrome < 119 needs returnValue set.
      e.returnValue = "";
    };
    window.addEventListener("beforeunload", onUnload);
    return () => window.removeEventListener("beforeunload", onUnload);
  }, [atRisk, project]);
}
