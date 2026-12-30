import { useEffect } from "react";
import { useQuery } from "@tanstack/react-query";
import { api } from "@/lib/api-client";
import { SLOW_POLL_MS } from "@/lib/polling";
import { useProjectRole } from "@/features/auth/hooks";
import { adoptStagedService, discardService, getStagedState, hasUnpersistedStaged, isSending, markStagedSecrets, onStagedReset, persistable, subscribeStaged, SYNCED_KEY } from "./store";
import type { StagedService } from "./types";

// The server copy of staged edits (GET/PUT/DELETE /api/projects/{p}/staged).
// The server stores what persistable() keeps, and blanks secret values
// again itself, so a secret typed here stays in this tab only.

export interface RemoteStagedChange {
  service: string;
  userId: string;
  username: string;
  mine: boolean;
  data: StagedService;
  updatedAt: string;
}

const base = (project: string) => `/api/projects/${encodeURIComponent(project)}/staged`;

export async function listRemoteStaged(project: string): Promise<RemoteStagedChange[]> {
  const res = await api<{ changes?: RemoteStagedChange[] }>(base(project));
  return res.changes ?? [];
}

interface ServerSecrets {
  set: string[];
  unset: string[];
}

function prop(value: unknown, key: string): unknown {
  return value && typeof value === "object" ? Reflect.get(value, key) : undefined;
}

function sensitiveNames(list: unknown): string[] {
  if (!Array.isArray(list)) return [];
  return list.flatMap((item: unknown) => {
    const name = prop(item, "name");
    return typeof name === "string" && prop(item, "sensitive") === true ? [name] : [];
  });
}

// secretsIn reads which variables the server blanked out of a PUT answer
// ({ data: <what it stored> }).
function secretsIn(res: unknown): ServerSecrets {
  const env = prop(prop(res, "data"), "env");
  return { set: sensitiveNames(prop(env, "set")), unset: sensitiveNames(prop(env, "unset")) };
}

// The server decides what is a secret; its answer names the ones it blanked.
async function putRemoteStaged(project: string, service: string, data: StagedService | null): Promise<ServerSecrets> {
  const path = `${base(project)}/${encodeURIComponent(service)}`;
  if (data) return secretsIn(await api<unknown>(path, { method: "PUT", body: data }));
  await api(path, { method: "DELETE" });
  return { set: [], unset: [] };
}

export const remoteStagedQueryKey = (project: string) => ["projects", project, "staged"] as const;

const DEBOUNCE_MS = 700;
// What the server last has, per "project/service", as storedForm gives it
// ("" = nothing). Kept in sessionStorage next to the edits: after a reload
// it is what tells an edit still waiting to be sent from one that another
// tab has deployed since.
const synced = new Map<string, string>();
let loaded = false;
const timers = new Map<string, ReturnType<typeof setTimeout>>();
// When this tab's last write per key finished (Infinity while one is in
// flight): a list fetched before then can't say the server copy is gone.
const writtenAt = new Map<string, number>();
const projects = new Map<string, number>();
let unsubscribe: (() => void) | null = null;

function loadSynced() {
  if (loaded || typeof window === "undefined") return;
  loaded = true;
  try {
    const parsed: unknown = JSON.parse(window.sessionStorage.getItem(SYNCED_KEY) ?? "{}");
    if (!parsed || typeof parsed !== "object") return;
    for (const [k, v] of Object.entries(parsed)) if (typeof v === "string") synced.set(k, v);
  } catch {
    // Unreadable: as in a new tab, the first list decides.
  }
}

// saveSynced leaves out a write still in flight: one cut off by a reload
// must be sent again.
function saveSynced() {
  if (typeof window === "undefined") return;
  try {
    const known = [...synced].filter(([key]) => writtenAt.get(key) !== Infinity);
    if (known.length === 0) window.sessionStorage.removeItem(SYNCED_KEY);
    else window.sessionStorage.setItem(SYNCED_KEY, JSON.stringify(Object.fromEntries(known)));
  } catch {
    // Private mode / quota: the edits themselves aren't kept either.
  }
}

// canonical is JSON with sorted keys: Postgres hands jsonb back reordered.
function canonical(value: unknown): string {
  return JSON.stringify(value, (_, v: unknown) =>
    v && typeof v === "object" && !Array.isArray(v) ? Object.fromEntries(Object.entries(v).sort(([a], [b]) => (a < b ? -1 : 1))) : v,
  );
}

function formOf(project: string, service: string, data: StagedService | undefined): string {
  if (!data) return "";
  const kept = persistable({ [project]: { [service]: data } })[project]?.[service];
  return kept ? canonical(kept) : "";
}

// storedForm is what the server should hold for one service: the same
// secret-free shape sessionStorage gets, or "" for nothing staged.
export function storedForm(project: string, service: string): string {
  return formOf(project, service, getStagedState()[project]?.[service]);
}

function schedule(project: string, service: string) {
  const key = `${project}/${service}`;
  if (isSending(project, service)) return;
  const next = storedForm(project, service);
  if ((synced.get(key) ?? "") === next) return;
  clearTimeout(timers.get(key));
  timers.set(
    key,
    setTimeout(() => {
      timers.delete(key);
      const now = storedForm(project, service);
      if ((synced.get(key) ?? "") === now) return;
      synced.set(key, now);
      writtenAt.set(key, Infinity);
      // Best effort: a failed write leaves the edit in this tab, as before.
      putRemoteStaged(project, service, now ? (JSON.parse(now) as StagedService) : null)
        .then((secrets) => {
          // An edit made while the write was out goes with the next one.
          if (storedForm(project, service) !== now) return;
          markStagedSecrets(project, service, secrets);
          synced.set(key, storedForm(project, service));
        })
        .catch(() => synced.delete(key))
        .finally(() => {
          writtenAt.set(key, Date.now());
          saveSynced();
        });
    }, DEBOUNCE_MS),
  );
}

function onStoreChange() {
  const state = getStagedState();
  for (const project of projects.keys()) {
    const services = new Set([...Object.keys(state[project] ?? {})]);
    for (const key of synced.keys()) if (key.startsWith(`${project}/`)) services.add(key.slice(project.length + 1));
    for (const service of services) schedule(project, service);
  }
}

export function startSync(project: string): () => void {
  loadSynced();
  projects.set(project, (projects.get(project) ?? 0) + 1);
  if (!unsubscribe) unsubscribe = subscribeStaged(onStoreChange);
  return () => {
    const n = (projects.get(project) ?? 1) - 1;
    if (n > 0) projects.set(project, n);
    else projects.delete(project);
    if (projects.size === 0 && unsubscribe) {
      unsubscribe();
      unsubscribe = null;
    }
  };
}

function withTypedValues(theirs: StagedService, held: StagedService | undefined): StagedService {
  const typed = new Map((held?.env?.set ?? []).filter((e) => !e.lost).map((e) => [e.name, e]));
  if (!theirs.env || typed.size === 0) return theirs;
  return { ...theirs, env: { ...theirs.env, set: theirs.env.set.map((e) => (e.lost ? (typed.get(e.name) ?? e) : e)) } };
}

// takeRemote brings the server's copy of my own edits into this tab the
// first time it sees them (a new tab, or after the old one closed). From
// then on this tab is the author: a later refetch must not bring back an
// edit it just deployed or discarded. An edit this tab holds unchanged
// since it last matched the server follows the server: gone or different
// there means deployed, discarded or edited elsewhere (another tab or
// device), and deploying the old one again would undo that.
// fetchedAt is when the list was asked for.
export function takeRemote(project: string, changes: readonly RemoteStagedChange[], fetchedAt = Date.now()) {
  loadSynced();
  const mine = new Set<string>();
  // This tab has nothing newer than its last exchange with the server, and
  // the list was fetched after that.
  const follows = (key: string, service: string) =>
    !timers.has(key) &&
    !isSending(project, service) &&
    (writtenAt.get(key) ?? 0) < fetchedAt &&
    storedForm(project, service) === synced.get(key);
  for (const c of changes) {
    if (!c.mine) continue;
    mine.add(c.service);
    const key = `${project}/${c.service}`;
    const theirs = formOf(project, c.service, c.data);
    if (!synced.has(key)) {
      synced.set(key, theirs);
      if (!adoptStagedService(project, c.service, c.data)) schedule(project, c.service);
      continue;
    }
    // Replacing an edit would lose a secret typed here: the server has none.
    if (theirs === synced.get(key) || !follows(key, c.service) || hasUnpersistedStaged(project)) continue;
    // The server never has a secret's value: a blank one there is not an
    // edit, and must not replace the value typed here.
    const data = withTypedValues(c.data, getStagedState()[project]?.[c.service]);
    synced.set(key, theirs);
    if (formOf(project, c.service, data) === storedForm(project, c.service)) continue;
    discardService(project, c.service);
    adoptStagedService(project, c.service, data);
  }
  for (const [key, held] of synced) {
    if (!held || !key.startsWith(`${project}/`)) continue;
    const service = key.slice(project.length + 1);
    if (mine.has(service) || !follows(key, service)) continue;
    synced.set(key, "");
    discardService(project, service);
  }
  saveSynced();
  // An edit whose write a reload cut off.
  for (const service of Object.keys(getStagedState()[project] ?? {})) schedule(project, service);
}

// useStagedSync keeps this project's staged edits on the server while a
// surface showing them is mounted, and returns teammates' staged edits.
// Viewers can't stage anything and the server refuses them the list.
export function useStagedSync(project: string): RemoteStagedChange[] {
  const role = useProjectRole(project);
  const on = !!project && (role === "editor" || role === "admin");
  const q = useQuery({
    queryKey: remoteStagedQueryKey(project),
    queryFn: async () => {
      const askedAt = Date.now();
      return { askedAt, changes: await listRemoteStaged(project) };
    },
    enabled: on,
    refetchInterval: SLOW_POLL_MS,
    retry: false,
    meta: { skipGlobalErrorToast: true },
  });
  useEffect(() => (on ? startSync(project) : undefined), [on, project]);
  const { data } = q;
  useEffect(() => {
    if (data) takeRemote(project, data.changes, data.askedAt);
  }, [project, data]);
  return (data?.changes ?? []).filter((c) => !c.mine);
}

// Another identity: what the server holds is the previous user's, and
// clearing this tab must not delete the next user's rows.
onStagedReset(() => __resetStagedSyncForTests());

// Test hook.
export function __resetStagedSyncForTests() {
  synced.clear();
  writtenAt.clear();
  for (const t of timers.values()) clearTimeout(t);
  timers.clear();
  saveSynced();
}
