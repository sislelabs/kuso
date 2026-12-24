"use client";

import { useEffect, useRef } from "react";
import { trackHistoryIndex } from "./history-index";
import { useUnsavedEdits } from "./unsaved-edits";

// Forms that lose their edits when the page goes away. While one is dirty
// UnsavedChangesGuard asks before a link, Back or Forward leaves the page,
// and the browser asks before a reload or a closed tab.

interface GuardedForm {
  label: string;
  onDiscard?: () => void;
  draft?: () => unknown;
}

export interface UnsavedGuardOptions {
  /** Names the form in "Your edits in … haven't been saved". */
  label: string;
  /** Resets the form when the user picks Discard. */
  onDiscard?: () => void;
  /**
   * What to bring back after signing in again when the session ends
   * mid-edit (takeStashedDraft reads it). It goes to sessionStorage, so
   * leave this out for a form that can hold a secret.
   */
  draft?: () => unknown;
}

const forms = new Map<string, GuardedForm>();

export function guardedLabels(): string[] {
  return [...new Set([...forms.values()].map((f) => f.label))];
}

export function hasGuardedEdits(): boolean {
  return forms.size > 0;
}

export function discardGuarded(): void {
  for (const f of [...forms.values()]) f.onDiscard?.();
  forms.clear();
}

export function registerGuarded(source: string, form: GuardedForm): () => void {
  forms.set(source, form);
  return () => {
    if (forms.get(source) === form) forms.delete(source);
  };
}

export function useUnsavedGuard(source: string, dirty: boolean, options: UnsavedGuardOptions): void {
  useUnsavedEdits(source, dirty);
  const latest = useRef(options);
  useEffect(() => {
    latest.current = options;
  });
  const { label } = options;
  useEffect(() => {
    if (!dirty) return;
    return registerGuarded(source, {
      label,
      onDiscard: () => latest.current.onDiscard?.(),
      draft: () => latest.current.draft?.(),
    });
  }, [source, dirty, label]);
}

// leavesPage: does going to `to` drop the page at `from`? A query or hash
// change on the same path keeps the forms mounted. null = not a page of
// this app (another site, a download from the API).
export function leavesPage(from: string, to: string): boolean | null {
  const a = new URL(from);
  const b = new URL(to, from);
  if (a.origin !== b.origin || b.pathname.startsWith("/api/")) return null;
  return a.pathname.replace(/\/+$/, "") !== b.pathname.replace(/\/+$/, "");
}

type AskToLeave = (proceed: () => void) => void;
let ask: AskToLeave | null = null;

export function setLeavePrompt(fn: AskToLeave | null): void {
  ask = fn;
}

// guardLeave wraps a router.push/replace made from code: it runs at once
// when nothing would be lost, otherwise after the user picks Discard.
export function guardLeave(href: string, proceed: () => void): void {
  if (ask && hasGuardedEdits() && leavesPage(window.location.href, href)) ask(proceed);
  else proceed();
}

// guardDiscard is guardLeave for closing a form without leaving its page.
export function guardDiscard(proceed: () => void): void {
  if (ask && hasGuardedEdits()) ask(proceed);
  else proceed();
}

// Next's router listens for popstate too and window listeners run in the
// order they were added, capture or not. This module loads with the root
// layout, before the router's own effect, so the handler here gets to stop
// the event.
// `moved` is how far the traversal went, where the Navigation API can't say.
type PopStateHandler = (e: PopStateEvent, moved: number | undefined) => void;
let onPopState: PopStateHandler | null = null;
if (typeof window !== "undefined") {
  const distance = "navigation" in window && window.navigation ? undefined : trackHistoryIndex(window.history);
  window.addEventListener("popstate", (e) => {
    const moved = distance?.(e);
    onPopState?.(e, moved);
  });
}

export function setPopStateHandler(fn: PopStateHandler | null): void {
  onPopState = fn;
}

const STASH_PREFIX = "kuso.unsaved.";
// As long as the /projects/new draft: later than this it would surprise.
const STASH_TTL_MS = 30 * 60_000;
let owner = "";

/** Whose edits these are; another account signing in never sees them. */
export function setDraftOwner(userId: string): void {
  owner = userId;
}

// stashDrafts runs when the session has ended and the page is about to be
// replaced by the login screen. A stashed form is no longer guarded: its
// edits are safe, so the browser needn't ask.
export function stashDrafts(): void {
  for (const [source, form] of [...forms]) {
    const draft = form.draft?.();
    if (draft === undefined || !owner) continue;
    try {
      window.sessionStorage.setItem(STASH_PREFIX + source, JSON.stringify({ at: Date.now(), owner, draft }));
      forms.delete(source);
    } catch {
      // No storage: the form stays guarded and the browser asks.
    }
  }
}

export function takeStashedDraft<T extends object>(source: string): Partial<T> | null {
  try {
    const raw = window.sessionStorage.getItem(STASH_PREFIX + source);
    if (!raw) return null;
    window.sessionStorage.removeItem(STASH_PREFIX + source);
    const saved = JSON.parse(raw) as { at: number; owner: string; draft: Partial<T> };
    return saved.owner === owner && Date.now() - saved.at < STASH_TTL_MS ? saved.draft : null;
  } catch {
    return null;
  }
}

// changedFields is the part of a form worth stashing: untouched fields must
// come back as whatever is live by then.
export function changedFields<T extends object>(form: T, base: T): Partial<T> {
  return Object.fromEntries(
    Object.entries(form).filter(([k, v]) => JSON.stringify(v) !== JSON.stringify(base[k as keyof T])),
  ) as Partial<T>;
}

// keepEdits brings a form up to date after its stored value went from `was`
// to `now`: fields edited (or removed) here stay, the others take the new
// value.
export function keepEdits<T extends object>(form: T, was: T, now: T): T {
  const next = { ...now, ...changedFields(form, was) };
  return Object.fromEntries(Object.entries(next).filter(([k]) => k in form || !(k in was))) as T;
}
