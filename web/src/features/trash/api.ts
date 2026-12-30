// The recycle bin: deleted services, environments, env groups, addons and projects,
// stopped with their data until their time is up.
import { api } from "@/lib/api-client";

export type TrashKind = "service" | "environment" | "envgroup" | "addon" | "project";

export interface TrashItem {
  id: string;
  kind: TrashKind;
  project: string;
  name: string;
  purgeData: boolean;
  deletedBy: string;
  // The deleter's username; absent when the user no longer exists.
  deletedByName?: string;
  deletedAt: string;
  purgeAt: string;
  lastError?: string;
  restore: string;
  // How a person reads name ("web · staging"); absent when name is it.
  label?: string;
}

// trashItemName is what the bin shows for it. The purge confirmation still
// types it.name, the name the server checks.
export function trashItemName(it: TrashItem): string {
  return it.label || (it.kind === "project" ? it.project : it.name);
}

// What a delete answers when it moved the object to the bin.
export type BinnedItem = Pick<TrashItem, "id" | "project" | "purgeAt">;

// binnedItem reads a delete response: the bin entry when the delete went
// to the recycle bin, null when it was deleted for good (bin off, purge).
export function binnedItem(res: unknown): BinnedItem | null {
  if (typeof res !== "object" || res === null || !("inBin" in res) || res.inBin !== true || !("item" in res)) return null;
  const it = res.item;
  if (typeof it !== "object" || it === null || !("id" in it) || !("project" in it) || !("purgeAt" in it)) return null;
  if (typeof it.id !== "string" || typeof it.project !== "string" || typeof it.purgeAt !== "string") return null;
  return { id: it.id, project: it.project, purgeAt: it.purgeAt };
}

// usedByText reads who still holds a deleted service's address out of a
// delete answer (references: [{kind, name, vars}]): "service web (API_URL),
// cron ping (url)", or "" when nobody does or the server doesn't say.
export function usedByText(res: unknown): string {
  if (typeof res !== "object" || res === null || !("references" in res) || !Array.isArray(res.references)) return "";
  return res.references
    .flatMap((ref: unknown) => {
      if (typeof ref !== "object" || ref === null || !("name" in ref) || typeof ref.name !== "string") return [];
      const kind = "kind" in ref && typeof ref.kind === "string" ? `${ref.kind} ` : "";
      const vars = "vars" in ref && Array.isArray(ref.vars) ? ref.vars.filter((v): v is string => typeof v === "string") : [];
      return [`${kind}${ref.name}${vars.length ? ` (${vars.join(", ")})` : ""}`];
    })
    .join(", ");
}

export const trashQueryKey =(project: string) => ["projects", project, "trash"] as const;
export const allTrashQueryKey = ["trash"] as const;

// Every project's bin the caller has a role in.
export async function listAllTrash(): Promise<TrashItem[]> {
  return (await api<TrashItem[] | null>("/api/trash")) ?? [];
}

const base = (project: string) => `/api/projects/${encodeURIComponent(project)}/trash`;

export async function listTrash(project: string): Promise<TrashItem[]> {
  return (await api<TrashItem[] | null>(base(project))) ?? [];
}

export async function restoreTrash(project: string, id: string): Promise<void> {
  await api(`${base(project)}/${encodeURIComponent(id)}/restore`, { method: "POST" });
}

export async function purgeTrash(project: string, item: TrashItem, force = false): Promise<void> {
  await api(`${base(project)}/${encodeURIComponent(item.id)}?confirm=${encodeURIComponent(item.name)}${force ? "&force=true" : ""}`, { method: "DELETE" });
}
