import { api } from "@/lib/api-client";

function buildPath(project: string, service: string, build: string): string {
  return `/api/projects/${encodeURIComponent(project)}/services/${encodeURIComponent(service)}/builds/${encodeURIComponent(build)}`;
}

// rollbackToBuild re-points the env at this build's image. force skips
// the server's branch-mismatch guard (400 without it).
export async function rollbackToBuild(
  project: string,
  service: string,
  build: string,
  env: string,
  force = false,
): Promise<unknown> {
  const qs = env ? `?env=${encodeURIComponent(env)}` : "";
  return api(`${buildPath(project, service, build)}/rollback${qs}`, {
    method: "POST",
    body: force ? { force: true } : undefined,
  });
}

export interface RetryReleaseResult {
  job: string;
}

export async function retryRelease(
  project: string,
  service: string,
  build: string,
): Promise<RetryReleaseResult> {
  return api(`${buildPath(project, service, build)}/retry-release`, { method: "POST" });
}

export type RehearsalStatus = "pending" | "running" | "passed" | "failed" | "error";

// Rehearsal mirrors the server's db.Rehearsal: the release hook of an
// image run on a throwaway copy of an environment's Postgres.
export interface Rehearsal {
  id: number;
  image: string;
  build?: string;
  status: RehearsalStatus;
  step?: string;
  message?: string;
  createdAt: string;
  finishedAt?: string;
  // Only on a single read: the evidence as plain text.
  report?: string;
}

function rehearsalsPath(project: string, service: string): string {
  return `/api/projects/${encodeURIComponent(project)}/services/${encodeURIComponent(service)}/rehearsals`;
}

// The rehearsal routes default to production, so production goes unnamed.
function otherEnv(env: string): string | undefined {
  return env && env !== "production" ? env : undefined;
}

export async function startRehearsal(project: string, service: string, build: string, env: string): Promise<Rehearsal> {
  return api(rehearsalsPath(project, service), { method: "POST", body: { build, env: otherEnv(env) } });
}

export async function getRehearsal(project: string, service: string, id: number, env: string): Promise<Rehearsal> {
  const e = otherEnv(env);
  return api(`${rehearsalsPath(project, service)}/${id}${e ? `?env=${encodeURIComponent(e)}` : ""}`);
}

export async function setAutoDeployPaused(project: string, service: string, paused: boolean): Promise<unknown> {
  return api(`/api/projects/${encodeURIComponent(project)}/services/${encodeURIComponent(service)}`, {
    method: "PATCH",
    body: { autoDeployPaused: paused },
  });
}
