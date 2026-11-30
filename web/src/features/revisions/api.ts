import { api } from "@/lib/api-client";

export type RevisionKind = "service" | "addon" | "environment" | "cron";

// Revision mirrors server-go db.Revision. snapshot is the stored
// mutation payload; for viewers without secrets:read it arrives redacted.
export interface Revision {
  id: string;
  project: string;
  kind: RevisionKind;
  name: string;
  actor?: string;
  summary?: string;
  snapshot: unknown;
  createdAt: string;
  // Key names a secret write touched (never values). Absent on servers
  // older than this field.
  changedKeys?: string[];
  // A variable change whose earlier values are still stored, so it can be
  // undone exactly. Absent on servers older than this field.
  undoable?: boolean;
}

export async function listRevisions(
  project: string,
  kind: RevisionKind,
  name: string,
  limit = 50,
): Promise<Revision[]> {
  return api(
    `/api/projects/${encodeURIComponent(project)}/revisions/${encodeURIComponent(kind)}/${encodeURIComponent(name)}?limit=${limit}`,
  );
}

// revertRevision replays a revision. env scopes an image rollback to that
// environment (the server answers kind "environment"); servers without
// env scoping ignore it and replay service-wide (kind "service").
export async function revertRevision(
  project: string,
  id: string,
  env?: string,
): Promise<{ status: string; kind: string }> {
  const qs = env ? `?env=${encodeURIComponent(env)}` : "";
  return api(
    `/api/projects/${encodeURIComponent(project)}/revisions/${encodeURIComponent(id)}/revert${qs}`,
    { method: "POST" },
  );
}

export interface VarUndoChange {
  name: string;
  action: "add" | "change" | "remove";
}

// planUndoRevision names what undoRevision would do, and changes nothing.
export async function planUndoRevision(project: string, id: string): Promise<VarUndoChange[]> {
  const res = await api<{ changes?: VarUndoChange[] }>(
    `/api/projects/${encodeURIComponent(project)}/revisions/${encodeURIComponent(id)}/revert?mode=undo&dryRun=true`,
    { method: "POST" },
  );
  return res.changes ?? [];
}

// undoRevision restores the variables to their state before the revision,
// taking every later variable change back with it. Only for rows the
// server lists as undoable: an older server would replay the row instead.
export async function undoRevision(project: string, id: string): Promise<{ status: string; kind: string; variables?: string[] }> {
  return api(
    `/api/projects/${encodeURIComponent(project)}/revisions/${encodeURIComponent(id)}/revert?mode=undo`,
    { method: "POST" },
  );
}
