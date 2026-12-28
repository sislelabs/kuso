"use client";

import {
  MutationCache,
  QueryCache,
  QueryClient,
  QueryClientProvider,
  type Mutation,
} from "@tanstack/react-query";
import { useEffect, useState } from "react";
import { clearJwt, onApiWarning, type ApiWarning } from "./api-client";
import { kt } from "./toast";
import { toastError } from "./errors";
import { stashDrafts } from "./unsaved-guard";
import { resetStaged } from "@/features/staged/store";

// onAuthError centralises the "session expired" handling. Triggered
// from BOTH the QueryCache and MutationCache so a 401 from any path
// (background refetch, button click, dropdown menu mount) lands the
// user back on /login instead of leaving them stuck on a half-broken
// page or, worse, surfacing as the Next.js runtime "This page
// couldn't load" overlay when an error bubbles up to render.
// snapshotFormDrafts walks every <input>, <textarea>, and contenteditable
// in the page and stashes their values keyed on form-field path so the
// post-login bounce can restore them. Without this, a session expiry
// mid-edit (env var name typed, service description filled in, env-var
// editor mid-add) loses everything and the user has to retype.
//
// Best-effort: storage failures (quota, private mode) silently skip.
//
// Only routes that call restoreFormDraft are snapshotted: anywhere else
// the draft would sit in sessionStorage unread, and some fields there
// hold secrets that aren't type=password (the GitHub App PEM textarea).
const DRAFT_ROUTES = new Set(["/projects/new"]);

function snapshotFormDrafts() {
  if (typeof window === "undefined") return;
  try {
    const route = window.location.pathname;
    if (!DRAFT_ROUTES.has(route)) return;
    const draft: Record<string, string> = {};
    for (const el of Array.from(document.querySelectorAll<HTMLElement>("input,textarea,[contenteditable=true]"))) {
      // Skip password fields and anything marked data-no-draft — never
      // persist secrets through a redirect.
      if (el instanceof HTMLInputElement && el.type === "password") continue;
      if (el.hasAttribute("data-no-draft")) continue;
      const key = el.getAttribute("name") || el.id;
      if (!key) continue;
      let value: string;
      if (el instanceof HTMLInputElement || el instanceof HTMLTextAreaElement) {
        value = el.value;
      } else {
        value = el.textContent || "";
      }
      if (value && value.length > 0) draft[key] = value;
    }
    if (Object.keys(draft).length > 0) {
      window.sessionStorage.setItem(
        `kuso.form-draft.${route}`,
        JSON.stringify({ at: Date.now(), draft }),
      );
    }
  } catch {
    /* noop — storage failure is acceptable */
  }
}

function onAuthError(err: unknown) {
  if (!err || typeof err !== "object" || !("status" in err)) return;
  const s = (err as { status: number }).status;
  if (s !== 401) return;
  // Stash whatever the user was typing before we yank them to login.
  // restoreFormDraft on the post-login page can re-populate fields by
  // matching name/id; consumers don't have to opt in unless they want
  // the better UX.
  snapshotFormDrafts();
  stashDrafts();
  // Whoever signs in next may not be this user: staged edits go too.
  resetStaged();
  // Clear the bad token and bounce to login. The AuthGate would
  // eventually do this on the next session refetch, but doing it
  // here is faster and stops cascading failures from re-firing
  // queries with the dead token.
  clearJwt();
  if (typeof window !== "undefined") {
    // Keep the query string: ?service=web&tab=variables&env=staging is
    // where the user was, not just the page.
    const next = encodeURIComponent(window.location.pathname + window.location.search);
    if (!window.location.pathname.startsWith("/login")) {
      window.location.replace(`/login?next=${next}`);
    }
  }
}

// onMutationError is the MutationCache-level default so a mutation that
// forgot to wire its own error handling still surfaces the failure
// instead of dying silently (token revoke, alert-channel toggle, user
// toggleActive all used to no-op on error). It runs FIRST, then the
// mutation's own onError (React Query v5 fires both). To avoid a double
// toast we suppress the default when the mutation handles errors itself
// — either via an options.onError callback, or by setting
// meta.skipGlobalErrorToast (the opt-out for callers that mutateAsync
// + try/catch + toast in the catch, which don't register an
// options.onError). This is TanStack's documented "one place for
// mutation errors" pattern.
function onMutationError(
  err: unknown,
  _variables: unknown,
  _context: unknown,
  mutation: Mutation<unknown, unknown, unknown, unknown>,
) {
  // 401s are a session-expiry redirect, handled globally — never toast.
  onAuthError(err);
  if (err && typeof err === "object" && "status" in err) {
    if ((err as { status: number }).status === 401) return;
  }
  // The mutation handles its own errors — don't double up.
  if (mutation.options.onError) return;
  if ((mutation.meta as { skipGlobalErrorToast?: boolean } | undefined)?.skipGlobalErrorToast) {
    return;
  }
  toastError(err, "Something went wrong");
}

// restoreFormDraft is called by pages that want post-login restoration.
// Returns the draft map for the current pathname (or null) and clears
// the entry so a future refresh doesn't surprise-fill the form.
export function restoreFormDraft(): Record<string, string> | null {
  if (typeof window === "undefined") return null;
  try {
    const key = `kuso.form-draft.${window.location.pathname}`;
    const raw = window.sessionStorage.getItem(key);
    if (!raw) return null;
    window.sessionStorage.removeItem(key);
    const parsed = JSON.parse(raw) as { at: number; draft: Record<string, string> };
    // Drop drafts older than 30 minutes — if the user took that long,
    // restoring would surprise them more than help.
    if (!parsed.at || Date.now() - parsed.at > 30 * 60 * 1000) return null;
    return parsed.draft || null;
  } catch {
    return null;
  }
}

export function createQueryClient(): QueryClient {
  const qc: QueryClient = new QueryClient({
    // Cache-level handlers fire for every query/mutation; a global
    // session-expiry redirect lives here so individual hooks don't
    // each have to remember to handle 401 themselves.
    queryCache: new QueryCache({ onError: onAuthError }),
    mutationCache: new MutationCache({
      onError: onMutationError,
      // Every change writes an audit row server-side; open audit
      // views show it without a reload.
      onSuccess: () => void qc.invalidateQueries({ queryKey: ["audit"] }),
    }),
    defaultOptions: {
      queries: {
        staleTime: 30_000,
        refetchOnWindowFocus: true,
        // throwOnError defaults to false in v5; explicit so render
        // boundaries don't accidentally catch every API hiccup.
        // Pages that want to surface errors do so by reading
        // query.isError on the return value.
        throwOnError: false,
        retry: (failureCount, err) => {
          if (err && typeof err === "object" && "status" in err) {
            const s = (err as { status: number }).status;
            if (s === 401 || s === 403 || s === 404) return false;
          }
          return failureCount < 2;
        },
      },
      // TanStack's default ("online") pauses a mutation while the browser
      // reports offline and sends it on reconnect, after the user has
      // given up on it. Fail at once so the error toast shows.
      mutations: { networkMode: "always" },
    },
  });
  return qc;
}

// Every screen that creates an addon connects it to the services the user
// ticked and says which, so the server's "not mounted anywhere" (written
// before that) would contradict it.
export function warningText(w: ApiWarning): string {
  if (w.method !== "POST" || !/\/addons$/.test(w.path)) return w.message;
  return w.message
    .replace(/not mounted anywhere: .*?\(it then replaces those variables\)(; )?/, "")
    .replace(/; $/, "");
}

export function QueryProvider({ children }: { children: React.ReactNode }) {
  const [client] = useState(createQueryClient);
  useEffect(
    () =>
      onApiWarning((w) => {
        const text = warningText(w);
        if (text) kt.warning(text);
      }),
    [],
  );
  return <QueryClientProvider client={client}>{children}</QueryClientProvider>;
}
