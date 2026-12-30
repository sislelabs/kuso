import { useSyncExternalStore } from "react";
import type { StagedEnv, StagedHealthcheckTest, StagedProject, StagedService, StagedSettings, StagedState } from "./types";

// A module-level store, so staged edits outlive the panel, the overlay
// and the full-page shell, and every view of a service reads the same
// set. Mirrored to sessionStorage (this tab only) so a reload keeps them,
// and to the server (sync.ts) so a closed tab and teammates do too.

const STORAGE_KEY = "kuso.staged.v1";
// sync.ts keeps it, but resetStaged runs on pages that never load sync.ts.
export const SYNCED_KEY = "kuso.staged.synced";
const OWNER_KEY = "kuso.staged.owner";
// Write-only credential: never persisted, even per tab.
const VOLATILE_FIELDS = new Set(["repoToken"]);
const EMPTY: StagedState = {};

let state: StagedState = EMPTY;
let hydrated = false;
// Services whose edits are being sent. They stay in memory, not in
// storage: a reload mid-deploy can't tell whether they applied, and a
// sent edit brought back by a reload was offered again after a revert.
const sending = new Set<string>();
const listeners = new Set<() => void>();

function hydrate() {
  if (hydrated || typeof window === "undefined") return;
  hydrated = true;
  try {
    const raw = window.sessionStorage.getItem(STORAGE_KEY);
    if (!raw) return;
    const parsed: unknown = JSON.parse(raw);
    if (parsed && typeof parsed === "object" && !Array.isArray(parsed)) state = parsed as StagedState;
  } catch {
    state = EMPTY;
  }
}

// persistable drops what must not touch storage: secret-looking variable
// values and write-only fields. Their names stay, marked lost, so a reload
// can't quietly deploy the rest without them.
export function persistable(s: StagedState): StagedState {
  const out: StagedState = {};
  for (const [project, services] of Object.entries(s)) {
    const p: StagedProject = {};
    for (const [service, svc] of Object.entries(services)) {
      const next: StagedService = {};
      if (svc.env) {
        const env: StagedEnv = {
          set: svc.env.set.map((e) =>
            e.sensitive ? { ...e, value: "", before: e.before === null ? null : undefined, lost: true } : e,
          ),
          unset: svc.env.unset.map((u) => (u.sensitive ? { ...u, before: undefined } : u)),
        };
        if (env.set.length || env.unset.length) next.env = env;
      }
      if (svc.settings) {
        const fields = Object.fromEntries(Object.entries(svc.settings.fields).filter(([k]) => !VOLATILE_FIELDS.has(k)));
        const lost = [
          ...new Set([...(svc.settings.lost ?? []), ...Object.keys(svc.settings.fields).filter((k) => VOLATILE_FIELDS.has(k))]),
        ];
        if (Object.keys(fields).length || lost.length) {
          next.settings = { fields, base: svc.settings.base, ...(lost.length ? { lost } : {}) };
        }
      }
      if (svc.healthcheckTest) next.healthcheckTest = svc.healthcheckTest;
      if (next.env || next.settings) p[service] = next;
    }
    if (Object.keys(p).length) out[project] = p;
  }
  return out;
}

function persist() {
  if (typeof window === "undefined") return;
  try {
    const data = persistable(withoutSending(state));
    if (Object.keys(data).length === 0) window.sessionStorage.removeItem(STORAGE_KEY);
    else window.sessionStorage.setItem(STORAGE_KEY, JSON.stringify(data));
  } catch {
    // Private mode / quota: staging still works for this page load.
  }
}

function withoutSending(s: StagedState): StagedState {
  if (sending.size === 0) return s;
  const out: StagedState = {};
  for (const [project, services] of Object.entries(s)) {
    const kept = Object.fromEntries(Object.entries(services).filter(([service]) => !sending.has(`${project}/${service}`)));
    if (Object.keys(kept).length) out[project] = kept;
  }
  return out;
}

// markSending keeps a service's edits out of storage while they are sent;
// call it again with false once the outcome is in.
export function markSending(project: string, service: string, on: boolean) {
  hydrate();
  if (on) sending.add(`${project}/${service}`);
  else sending.delete(`${project}/${service}`);
  persist();
  for (const l of listeners) l();
}

function isEmptyService(s: StagedService): boolean {
  const env = s.env && (s.env.set.length > 0 || s.env.unset.length > 0);
  const settings = s.settings && (Object.keys(s.settings.fields).length > 0 || !!s.settings.lost?.length);
  // An error with nothing left staged (a rollout that didn't start) still
  // has to reach the review dialog.
  const errors = s.errors && Object.keys(s.errors).length > 0;
  return !env && !settings && !errors;
}

function commit(project: string, service: string, fn: (prev: StagedService) => StagedService) {
  hydrate();
  const proj = state[project] ?? {};
  const next = fn(proj[service] ?? {});
  const nextProj: StagedProject = { ...proj };
  if (isEmptyService(next)) delete nextProj[service];
  else nextProj[service] = next;
  const nextState: StagedState = { ...state };
  if (Object.keys(nextProj).length === 0) delete nextState[project];
  else nextState[project] = nextProj;
  state = nextState;
  persist();
  for (const l of listeners) l();
}

function subscribe(fn: () => void) {
  listeners.add(fn);
  return () => listeners.delete(fn);
}

export const subscribeStaged = subscribe;

export function isSending(project: string, service: string): boolean {
  return sending.has(`${project}/${service}`);
}

// adoptStagedService takes in edits saved elsewhere (the server copy from
// another tab or a teammate), unless this tab already has its own.
export function adoptStagedService(project: string, service: string, data: StagedService): boolean {
  hydrate();
  if (state[project]?.[service] || isEmptyService(data)) return false;
  commit(project, service, () => ({ env: data.env, settings: data.settings, healthcheckTest: data.healthcheckTest }));
  return true;
}

// markStagedSecrets records the server's verdict on variables the editor
// took for plain: from here on they are kept like any other secret (in
// memory, out of storage) and the stored form matches the server's.
export function markStagedSecrets(project: string, service: string, names: { set: readonly string[]; unset: readonly string[] }) {
  hydrate();
  const env = state[project]?.[service]?.env;
  if (!env) return;
  const set = new Set(names.set);
  const unset = new Set(names.unset);
  if (!env.set.some((e) => !e.sensitive && set.has(e.name)) && !env.unset.some((u) => !u.sensitive && unset.has(u.name))) return;
  commit(project, service, (prev) => ({
    ...prev,
    env: prev.env && {
      set: prev.env.set.map((e) => (!e.sensitive && set.has(e.name) ? { ...e, sensitive: true } : e)),
      unset: prev.env.unset.map((u) => (!u.sensitive && unset.has(u.name) ? { ...u, sensitive: true } : u)),
    },
  }));
}

export function getStagedState(): StagedState {
  hydrate();
  return state;
}

function withoutKey(errors: Record<string, string> | undefined, match: (k: string) => boolean) {
  if (!errors) return undefined;
  const next = Object.fromEntries(Object.entries(errors).filter(([k]) => !match(k)));
  return Object.keys(next).length ? next : undefined;
}

export function stageEnv(project: string, service: string, env: StagedEnv | undefined) {
  commit(project, service, (prev) => ({
    ...prev,
    env: env && (env.set.length || env.unset.length) ? env : undefined,
    errors: withoutKey(prev.errors, (k) => k.startsWith("env:")),
  }));
}

export function stageSettings(project: string, service: string, settings: StagedSettings | undefined) {
  commit(project, service, (prev) => {
    // A lost field stays until it's typed again or everything is discarded.
    const lost = settings ? (prev.settings?.lost ?? []).filter((k) => !(k in settings.fields)) : [];
    return {
      ...prev,
      settings:
        settings && (Object.keys(settings.fields).length || lost.length)
          ? { fields: settings.fields, base: settings.base, ...(lost.length ? { lost } : {}) }
          : undefined,
      errors: withoutKey(prev.errors, (k) => k === "settings"),
    };
  });
}

// discardLostField gives up on a lost write-only field.
export function discardLostField(project: string, service: string, field: string) {
  commit(project, service, (prev) => {
    const lost = (prev.settings?.lost ?? []).filter((k) => k !== field);
    return { ...prev, settings: prev.settings && { ...prev.settings, lost: lost.length ? lost : undefined } };
  });
}

// Records the last health check test. A service with nothing staged
// keeps no record (the test was of the deployed path).
export function recordHealthcheckTest(project: string, service: string, test: StagedHealthcheckTest | undefined) {
  hydrate();
  if (!state[project]?.[service] && test) return;
  commit(project, service, (prev) => ({ ...prev, healthcheckTest: test }));
}

export function setStagedErrors(project: string, service: string, errors: Record<string, string> | undefined) {
  commit(project, service, (prev) => ({ ...prev, errors: errors && Object.keys(errors).length ? errors : undefined }));
}

function sameValue(a: unknown, b: unknown): boolean {
  return a === b || JSON.stringify(a) === JSON.stringify(b);
}

// Drops what applied: the given env names and/or the settings, as they were
// in `sent`. An edit staged while they were being applied stays, now against
// the value that was just deployed.
export function clearApplied(
  project: string,
  service: string,
  applied: { sent: StagedService; env: string[]; settings: boolean },
) {
  const { sent } = applied;
  const names = new Set(applied.env);
  const sentSet = new Map((sent.env?.set ?? []).map((e) => [e.name, e]));
  const sentUnset = new Set((sent.env?.unset ?? []).map((u) => u.name));
  commit(project, service, (prev) => {
    const set = (prev.env?.set ?? []).flatMap((e) => {
      const s = names.has(e.name) ? sentSet.get(e.name) : undefined;
      if (s) return s.value === e.value ? [] : [{ ...e, before: s.value }];
      return names.has(e.name) && sentUnset.has(e.name) ? [{ ...e, before: null }] : [e];
    });
    const unset = (prev.env?.unset ?? []).filter((u) => !(names.has(u.name) && sentUnset.has(u.name)));
    return { ...prev, env: prev.env && { set, unset }, ...(applied.settings ? leftSettings(prev, sent) : {}) };
  });
}

// clearRequested un-stages what went out as a change request: none of it
// is applied yet, but keeping it staged would offer a Retry that files the
// same request again. Edits staged while it was sending stay.
export function clearRequested(project: string, service: string, sent: StagedService) {
  const env = [...(sent.env?.set ?? []).map((e) => e.name), ...(sent.env?.unset ?? []).map((u) => u.name)];
  clearApplied(project, service, { sent, env, settings: true });
  setStagedErrors(project, service, undefined);
}

function leftSettings(prev: StagedService, sent: StagedService): Pick<StagedService, "settings" | "healthcheckTest"> {
  const done = sent.settings?.fields ?? {};
  const left = Object.entries(prev.settings?.fields ?? {}).filter(([k, v]) => !(k in done) || !sameValue(v, done[k]));
  if (left.length === 0) return { settings: undefined, healthcheckTest: undefined };
  return {
    settings: { fields: Object.fromEntries(left), base: { ...prev.settings?.base, ...done } },
    healthcheckTest: prev.healthcheckTest,
  };
}

export function discardService(project: string, service: string) {
  commit(project, service, () => ({}));
}

export function discardProject(project: string) {
  hydrate();
  if (!state[project]) return;
  const next = { ...state };
  delete next[project];
  state = next;
  persist();
  for (const l of listeners) l();
}

// resetStaged drops every staged edit, in memory and in storage. Called
// when the signed-in identity changes so one user's edits can't be
// applied under the next user's session.
const resetHooks = new Set<() => void>();

// onStagedReset runs `fn` whenever resetStaged drops everything.
export function onStagedReset(fn: () => void) {
  resetHooks.add(fn);
}

export function resetStaged() {
  for (const fn of resetHooks) fn();
  state = EMPTY;
  hydrated = true;
  if (typeof window !== "undefined") {
    try {
      window.sessionStorage.removeItem(STORAGE_KEY);
      window.sessionStorage.removeItem(SYNCED_KEY);
    } catch {
      // Storage blocked: nothing was persisted either.
    }
  }
  for (const l of listeners) l();
}

// keepStagedForSignIn runs when the session expired and the page is about to
// become the login screen. The edits stay in storage: claimStaged gives them
// back to the same user and drops them for another.
let sessionEnded = false;

export function keepStagedForSignIn() {
  sessionEnded = true;
}

// claimStaged records who is signed in and drops what another account left in
// this tab. It has to run before anything reads the store for that user.
export function claimStaged(userId: string) {
  if (typeof window === "undefined") return;
  sessionEnded = false;
  try {
    const owner = window.sessionStorage.getItem(OWNER_KEY);
    if (owner === userId) return;
    if (owner !== null) resetStaged();
    window.sessionStorage.setItem(OWNER_KEY, userId);
  } catch {
    // Storage blocked: nothing outlives the page that staged it.
  }
}

// hasUnpersistedStaged: some of the project's staged edits exist only in
// memory (secret values, write-only fields) and a reload would drop them.
export function hasUnpersistedStaged(project: string): boolean {
  hydrate();
  const live = state[project];
  // The login screen replaces the page whatever the user would answer.
  if (!live || sessionEnded) return false;
  const kept = persistable({ [project]: live })[project] ?? {};
  return Object.entries(live).some(([service, svc]) => lostNames(svc).length < lostNames(kept[service]).length);
}

// lostNames: staged items whose value went with a reload.
export function lostNames(s: StagedService | undefined): string[] {
  return [...(s?.env?.set ?? []).filter((e) => e.lost).map((e) => e.name), ...(s?.settings?.lost ?? [])];
}

export function countServiceChanges(s: StagedService | undefined): number {
  if (!s) return 0;
  return (s.env?.set.length ?? 0) + (s.env?.unset.length ?? 0) + Object.keys(s.settings?.fields ?? {}).length + (s.settings?.lost?.length ?? 0);
}

export function useStagedProject(project: string): StagedProject | undefined {
  return useSyncExternalStore(
    subscribe,
    () => getStagedState()[project],
    () => undefined,
  );
}

export function useStagedService(project: string, service: string): StagedService | undefined {
  return useSyncExternalStore(
    subscribe,
    () => getStagedState()[project]?.[service],
    () => undefined,
  );
}

const REVIEW_EVENT = "kuso:staged-review";

// requestStagedReview opens the project's review dialog, wherever its bar is.
export function requestStagedReview(project: string) {
  if (typeof window !== "undefined") window.dispatchEvent(new CustomEvent<string>(REVIEW_EVENT, { detail: project }));
}

export function onStagedReviewRequest(project: string, open: () => void): () => void {
  const onEvent = (e: Event) => {
    if (e instanceof CustomEvent && e.detail === project) open();
  };
  window.addEventListener(REVIEW_EVENT, onEvent);
  return () => window.removeEventListener(REVIEW_EVENT, onEvent);
}

// Test hook: reset module state between cases.
export function __resetStagedForTests() {
  state = EMPTY;
  hydrated = false;
  sessionEnded = false;
  sending.clear();
}
