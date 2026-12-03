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
}

export const trashQueryKey = (project: string) => ["projects", project, "trash"] as const;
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

export async function purgeTrash(project: string, item: TrashItem): Promise<void> {
  await api(`${base(project)}/${encodeURIComponent(item.id)}?confirm=${encodeURIComponent(item.name)}`, { method: "DELETE" });
}
