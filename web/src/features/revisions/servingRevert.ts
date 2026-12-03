import { useQuery } from "@tanstack/react-query";
import { api } from "@/lib/api-client";
import { IDLE_POLL_MS } from "@/lib/polling";

export interface ServingChange {
  field: string;
  // The variable, file path or volume, for those fields.
  name?: string;
  action: "change" | "add" | "remove";
  from?: string;
  to?: string;
  scope: "service" | "environment";
}

// ServingRevert is the server's plan to go back to what the version still
// serving runs (read from the cluster, not from the list of changes).
export interface ServingRevert {
  environment: string;
  available: boolean;
  reason?: string;
  // Names exactly this plan; apply refuses any other.
  token?: string;
  servingSince?: string;
  servingImage?: string;
  changes: ServingChange[];
  kept: string[];
  otherEnvironments: string[];
}

const path = (project: string, service: string, env: string) =>
  `/api/projects/${encodeURIComponent(project)}/services/${encodeURIComponent(service)}/envs/${encodeURIComponent(env)}/serving-revert`;

export async function previewServingRevert(project: string, service: string, env: string): Promise<ServingRevert> {
  return api(path(project, service, env));
}

export async function applyServingRevert(project: string, service: string, env: string, token: string): Promise<ServingRevert> {
  return api(path(project, service, env), { method: "POST", body: { token } });
}

export function useServingRevert(project: string, service: string, env: string | undefined) {
  return useQuery({
    queryKey: ["projects", project, "serving-revert", service, env ?? ""],
    queryFn: () => previewServingRevert(project, service, env ?? ""),
    enabled: !!env,
    refetchInterval: IDLE_POLL_MS,
    retry: false,
    meta: { skipGlobalErrorToast: true },
  });
}

// changeSubject names one change: "port 80 → 81", "variable FOO", "file /etc/a".
export function changeSubject(c: ServingChange): string {
  return c.name ? `${c.field} ${c.name}` : c.field;
}

// servingChangeLabel names what differs from the serving config in a few words.
export function servingChangeLabel(changes: readonly ServingChange[]): string {
  const shown = changes.slice(0, 2).map(changeSubject).join(", ");
  return changes.length > 2 ? `${shown} +${changes.length - 2} more` : shown;
}

// describeServingChange says what the revert does to it.
export function describeServingChange(c: ServingChange): string {
  if (c.from && c.to) return `${c.from} → ${c.to}`;
  if (c.to) return `back to ${c.to}`;
  switch (c.action) {
    case "add":
      return "comes back";
    case "remove":
      return "is removed";
    case "change":
      return "goes back to what serves";
    default: {
      const _exhaustive: never = c.action;
      return _exhaustive;
    }
  }
}
