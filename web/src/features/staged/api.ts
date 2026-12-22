import { api } from "@/lib/api-client";
import type { PatchServiceBody } from "@/features/services/api";
import type { KusoEnvVar } from "@/types/projects";

// A variable as the env read returned it.
export type SeenVar = Pick<KusoEnvVar, "name" | "value" | "valueFrom" | "source" | "addon">;

export interface ServiceChangesBody {
  envSet?: { name: string; value: string }[];
  envUnset?: string[];
  patch?: PatchServiceBody;
  // Set values that replace a shared secret the service subscribes to.
  force?: boolean;
  // What the review showed for each variable (null: not there). The server
  // answers 409 env_changed when one is different by now.
  envSeen?: Record<string, SeenVar | null>;
  // Free-form note recorded in the audit log with the change.
  message?: string;
}

export interface ServiceChangeResult {
  kind: "env-set" | "env-unset" | "patch";
  name?: string;
  ok: boolean;
  error?: string;
}

export interface ServiceChangesResult {
  results: ServiceChangeResult[];
  // True when the env CRs were written (one rollout per env).
  rolledOut: boolean;
  flushError?: string;
}

// Applies a service's staged edits in one request; the server writes each
// environment once, so the pods roll once.
export async function applyServiceChanges(
  project: string,
  service: string,
  body: ServiceChangesBody,
): Promise<ServiceChangesResult> {
  return api(`/api/projects/${encodeURIComponent(project)}/services/${encodeURIComponent(service)}/changes`, {
    method: "POST",
    body,
  });
}
