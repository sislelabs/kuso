"use client";

import { useQuery } from "@tanstack/react-query";
import { api } from "@/lib/api-client";
import { ENV_GROUP_LABEL } from "@/lib/env-group";
import { hostScheme } from "@/lib/host-scheme";
import type { KusoEnvironmentSummary } from "@/types/projects";
import { customPublicHost } from "@/features/services/domainRules";
import type { ProjectDomain } from "./facts";

// The slice of GET .../envs/{env}/domains/status the card needs.
interface DomainCheck {
  host: string;
  dns: { status: string };
  tls: { status: string; cause?: string };
}

// customDomainServing: false only when the status says the domain can't
// answer yet (DNS not pointed here, cert still issuing or failed). An
// unknown answer keeps the custom domain.
export function customDomainServing(d: DomainCheck | undefined): boolean {
  if (!d) return true;
  if (d.dns.status === "mismatch" || d.dns.status === "unresolved") return false;
  return !["issuing", "failed", "missing"].includes(d.tls.status);
}

// useCustomHostServing asks the domain status endpoint whether a custom
// host answers yet. undefined = not asked / no answer yet (keep the
// custom host), false also when the check failed. One cached request per
// service env, shared by the project card, the canvas node and the list view.
function useCustomHostServing(
  project: string,
  service: string | undefined,
  envSegment: string,
  host: string | undefined,
): boolean | undefined {
  const status = useQuery({
    queryKey: ["projects", project, "domain-status", service, envSegment],
    queryFn: () =>
      api<{ domains?: DomainCheck[] }>(
        `/api/projects/${encodeURIComponent(project)}/services/${encodeURIComponent(service ?? "")}/envs/${encodeURIComponent(envSegment)}/domains/status`,
      ),
    enabled: !!service && !!host,
    staleTime: 5 * 60_000,
    refetchOnWindowFocus: false,
    retry: false,
  });
  if (!host) return undefined;
  // A failed check can't vouch for the custom host; the auto host is
  // kuso's own and always answers.
  if (status.isError && !status.data) return false;
  if (!status.data) return undefined;
  const d = status.data.domains?.find((x) => x.host.toLowerCase() === host.toLowerCase());
  return customDomainServing(d);
}

// useNoCertIssuer: the cluster has nothing to issue certificates with, so
// its hosts answer on plain HTTP whatever the environment's TLS flag says.
export function useNoCertIssuer(project: string, service: string, envSegment: string, enabled: boolean): boolean {
  const status = useQuery({
    queryKey: ["projects", project, "domain-status", service, envSegment],
    queryFn: () =>
      api<{ domains?: DomainCheck[] }>(
        `/api/projects/${encodeURIComponent(project)}/services/${encodeURIComponent(service)}/envs/${encodeURIComponent(envSegment)}/domains/status`,
      ),
    enabled: enabled && !!service,
    staleTime: 5 * 60_000,
    refetchOnWindowFocus: false,
    retry: false,
    meta: { skipGlobalErrorToast: true },
  });
  return !!status.data?.domains?.some((d) => d.tls.cause === "cert_manager_missing");
}

export function schemeFor(url: string | undefined, noIssuer: boolean): string | undefined {
  return noIssuer ? url?.replace(/^https:/, "http:") : url;
}

// useLiveProjectDomain swaps a project's custom headline domain for its
// kuso auto host while the custom one isn't serving.
export function useLiveProjectDomain(project: string, primary: ProjectDomain | undefined): ProjectDomain | undefined {
  const custom = primary?.custom;
  const serving = useCustomHostServing(project, custom?.service, "production", custom?.fallback ? primary?.host : undefined);
  if (!primary || !custom?.fallback || serving !== false) return primary;
  return custom.fallback;
}

// liveUrlFallback: when url is the env's custom domain, that host and
// the env's kuso auto-host URL to show while it isn't serving. Plain
// data, so non-hook callers (the palette index) can carry it around.
export interface LiveUrlFallback {
  customHost: string;
  fallbackUrl: string;
  envSegment: string;
}

export function liveUrlFallback(env: KusoEnvironmentSummary | undefined, url: string | undefined): LiveUrlFallback | undefined {
  const custom = customPublicHost(env?.spec)?.host;
  const auto = env?.spec.host;
  if (!url || !custom || !auto) return undefined;
  try {
    if (new URL(url).host.toLowerCase() !== custom.toLowerCase()) return undefined;
  } catch {
    return undefined;
  }
  return {
    customHost: custom,
    fallbackUrl: `${hostScheme(env?.spec.tlsEnabled ?? true, auto)}://${auto}`,
    envSegment: env?.metadata.labels?.[ENV_GROUP_LABEL] ?? "production",
  };
}

// useLiveUrl applies a precomputed fallback: the custom URL while it
// serves (or while the check is pending), else the auto host.
export function useLiveUrl(
  project: string,
  serviceShort: string,
  url: string | undefined,
  fallback: LiveUrlFallback | undefined,
): string | undefined {
  const serving = useCustomHostServing(project, serviceShort, fallback?.envSegment ?? "production", fallback?.customHost);
  if (!fallback || serving !== false) return url;
  return fallback.fallbackUrl;
}

// useLiveServiceUrl is the same rule for one service: when its URL is the
// env's custom domain and that domain isn't serving yet, show the env's
// kuso auto host instead, exactly as the project card does.
export function useLiveServiceUrl(
  project: string,
  serviceShort: string,
  env: KusoEnvironmentSummary | undefined,
  url: string | undefined,
): string | undefined {
  return useLiveUrl(project, serviceShort, url, liveUrlFallback(env, url));
}
