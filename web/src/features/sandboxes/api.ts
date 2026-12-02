// Sandboxes: disposable pods that run as one environment until they expire.
// Created and used from the CLI and MCP; the web lists and deletes them.
import { api } from "@/lib/api-client";

export type SandboxPhase = "pending" | "running" | "succeeded" | "failed" | "cancelled";

export interface Sandbox {
  name: string;
  project: string;
  service?: string;
  env: string;
  image: string;
  phase: SandboxPhase | "";
  message?: string;
  createdAt: string;
  expiresAt: string;
  createdBy?: string;
  productionData?: boolean;
}

export const sandboxesQueryKey = (project: string) => ["projects", project, "sandboxes"] as const;

const base = (project: string) => `/api/projects/${encodeURIComponent(project)}/sandboxes`;

export async function listSandboxes(project: string): Promise<Sandbox[]> {
  return (await api<Sandbox[] | null>(base(project))) ?? [];
}

export async function deleteSandbox(project: string, name: string): Promise<void> {
  await api(`${base(project)}/${encodeURIComponent(name)}`, { method: "DELETE" });
}
