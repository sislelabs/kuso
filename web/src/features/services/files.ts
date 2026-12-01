"use client";

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api } from "@/lib/api-client";

// Mirrors projects.ServiceFile (server-go). Exactly one of content and
// secretKey is meaningful; an empty content is an empty file.
export interface ServiceFile {
  path: string;
  content?: string;
  secretKey?: string;
  mode?: string;
  // Environments that don't mount it: its secret isn't set there.
  missing?: string[];
}

export type FileDraft =
  | { kind: "content"; path: string; mode: string; content: string }
  | { kind: "secret"; path: string; mode: string; secretKey: string };

// Mirrors maxFileContent in server-go/internal/projects/files.go.
export const MAX_FILE_BYTES = 64 * 1024;

// The server's placeholder for a content the caller may not read.
const MASK = "••••••••";

export function isMasked(f: ServiceFile): boolean {
  return f.content === MASK;
}

// fileProblem is what the server would refuse, said before the save. The
// server has the whole rule (system paths, overlaps, volumes).
export function fileProblem(d: FileDraft): string | undefined {
  if (!d.path.startsWith("/")) return "The path must start with /";
  if (!/^\/[A-Za-z0-9._@+/-]+$/.test(d.path) || d.path.includes("//") || d.path.endsWith("/") || /(^|\/)\.\.?(\/|$)/.test(d.path)) {
    return "Use the plain path of one file, e.g. /etc/nginx/nginx.conf";
  }
  if (d.mode && !/^0[0-7]{3}$/.test(d.mode)) return "Permissions are octal, like 0444 or 0755";
  if (d.kind === "secret") return /^[A-Za-z_][A-Za-z0-9_]*$/.test(d.secretKey) ? undefined : "Name the secret, e.g. TLS_KEY";
  return new TextEncoder().encode(d.content).length > MAX_FILE_BYTES ? "A file can be 64 KiB" : undefined;
}

function filesPath(project: string, service: string): string {
  return `/api/projects/${encodeURIComponent(project)}/services/${encodeURIComponent(service)}/files`;
}

const filesKey = (project: string, service: string) => ["projects", project, "services", service, "files"] as const;

export function useServiceFiles(project: string, service: string) {
  return useQuery({
    queryKey: filesKey(project, service),
    queryFn: async () => (await api<{ files: ServiceFile[] | null }>(filesPath(project, service))).files ?? [],
    retry: false,
    meta: { skipGlobalErrorToast: true },
  });
}

export function useServiceFileMutations(project: string, service: string) {
  const qc = useQueryClient();
  const onSuccess = () => {
    void qc.invalidateQueries({ queryKey: filesKey(project, service) });
    void qc.invalidateQueries({ queryKey: ["projects", project] });
  };
  const set = useMutation({
    meta: { skipGlobalErrorToast: true },
    mutationFn: (d: FileDraft) =>
      api<void>(filesPath(project, service), {
        method: "PUT",
        body: { path: d.path, mode: d.mode || undefined, ...(d.kind === "secret" ? { secretKey: d.secretKey } : { content: d.content }) },
      }),
    onSuccess,
  });
  const remove = useMutation({
    meta: { skipGlobalErrorToast: true },
    mutationFn: (path: string) => api<void>(`${filesPath(project, service)}?path=${encodeURIComponent(path)}`, { method: "DELETE" }),
    onSuccess,
  });
  return { set, remove };
}
