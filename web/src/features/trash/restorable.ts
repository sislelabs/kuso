import type { TrashItem } from "./api";

export type ProjectRole = "admin" | "editor" | "viewer" | "";

// Mirrors the server's bin rules (TrashHandler.item): a project editor
// restores; a whole project, or an item whose data goes with it, takes the
// project's admin.
export function canRestore(item: Pick<TrashItem, "kind" | "purgeData">, role: ProjectRole): boolean {
  if (role === "admin") return true;
  return role === "editor" && item.kind !== "project" && !item.purgeData;
}

// The caller's role in project, as useProjectRole reads it from the session.
export function roleIn(
  session: { adminAll: boolean; projectRoles?: Record<string, "admin" | "editor" | "viewer"> } | undefined,
  project: string,
): ProjectRole {
  if (!session) return "";
  if (session.adminAll) return "admin";
  return session.projectRoles?.[project] ?? "";
}

// How long until the bin deletes it for good: "5 h left", "2 d left".
export function timeLeft(purgeAt: string, now: number = Date.now()): string {
  const ms = new Date(purgeAt).getTime() - now;
  if (Number.isNaN(ms)) return "";
  if (ms <= 0) return "being deleted";
  const h = Math.floor(ms / 3_600_000);
  if (h < 1) return "under an hour left";
  if (h < 48) return `${h} h left`;
  return `${Math.floor(h / 24)} d left`;
}

// Mirrors kube.AnnInBin: the id of the bin item holding an object, or ""
// when it isn't in the recycle bin.
export function binItemId(metadata: { annotations?: Record<string, string> } | undefined): string {
  return metadata?.annotations?.["kuso.sislelabs.com/in-bin"] ?? "";
}
