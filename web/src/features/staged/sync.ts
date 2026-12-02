import { useEffect } from "react";
import { useQuery } from "@tanstack/react-query";
import { api } from "@/lib/api-client";
import { adoptStagedService, getStagedState, isSending, onStagedReset, persistable, subscribeStaged } from "./store";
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

async function putRemoteStaged(project: string, service: string, data: StagedService | null): Promise<void> {
  const path = `${base(project)}/${encodeURIComponent(service)}`;
  if (data) await api(path, { method: "PUT", body: data });
  else await api(path, { method: "DELETE" });
}

export const remoteStagedQueryKey = (project: string) => ["projects", project, "staged"] as const;

const DEBOUNCE_MS = 700;
// What the server last has, per "project/service", as JSON ("" = nothing).
const synced = new Map<string, string>();
const timers = new Map<string, ReturnType<typeof setTimeout>>();
const projects = new Map<string, number>();
let unsubscribe: (() => void) | null = null;

// storedForm is what the server should hold for one service: the same
// secret-free shape sessionStorage gets, or "" for nothing staged.
export function storedForm(project: string, service: string): string {
  const live = getStagedState()[project]?.[service];
  if (!live) return "";
  const kept = persistable({ [project]: { [service]: live } })[project]?.[service];
  return kept ? JSON.stringify(kept) : "";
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
      // Best effort: a failed write leaves the edit in this tab, as before.
      putRemoteStaged(project, service, now ? (JSON.parse(now) as StagedService) : null).catch(() => synced.delete(key));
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

// takeRemote brings the server's copy of my own edits into this tab the
// first time it sees them (a new tab, or after the old one closed). From
// then on this tab is the author: a later refetch must not bring back an
// edit it just deployed or discarded.
export function takeRemote(project: string, changes: readonly RemoteStagedChange[]) {
  for (const c of changes) {
    if (!c.mine) continue;
    const key = `${project}/${c.service}`;
    if (synced.has(key)) continue;
    synced.set(key, JSON.stringify(c.data));
    if (!adoptStagedService(project, c.service, c.data)) schedule(project, c.service);
  }
}

// useStagedSync keeps this project's staged edits on the server while a
// surface showing them is mounted, and returns teammates' staged edits.
export function useStagedSync(project: string): RemoteStagedChange[] {
  const q = useQuery({
    queryKey: remoteStagedQueryKey(project),
    queryFn: () => listRemoteStaged(project),
    enabled: !!project,
    refetchInterval: 30_000,
    retry: false,
    meta: { skipGlobalErrorToast: true },
  });
  useEffect(() => (project ? startSync(project) : undefined), [project]);
  useEffect(() => {
    if (q.data) takeRemote(project, q.data);
  }, [project, q.data]);
  return (q.data ?? []).filter((c) => !c.mine);
}

// Another identity: what the server holds is the previous user's, and
// clearing this tab must not delete the next user's rows.
onStagedReset(() => __resetStagedSyncForTests());

// Test hook.
export function __resetStagedSyncForTests() {
  synced.clear();
  for (const t of timers.values()) clearTimeout(t);
  timers.clear();
}
