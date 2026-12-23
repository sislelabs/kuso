"use client";

import { useQuery } from "@tanstack/react-query";
import { api, ApiError } from "@/lib/api-client";
import { servicePageHref } from "@/components/service/workspace/hrefs";
import { ENV_GROUP_LABEL } from "@/lib/env-group";
import { hostScheme } from "@/lib/host-scheme";
import type { KusoEnvironmentSummary } from "@/types/projects";
import { customPublicHost } from "@/features/services/domainRules";
import type { ProjectDomain } from "./facts";

// The slice of a domain status answer the pages need.
interface DomainCheck {
  host: string;
  dns: { status: string; message?: string };
  tls: { status: string; cause?: string };
}

export interface DomainProblem {
  // A phrase for next to the host: "DNS points elsewhere".
  text: string;
  // Something is wrong, or the domain is still being set up.
  tone: "warning" | "info";
}

// customDomainProblem is why a custom domain can't answer: DNS not pointed
// here, or no valid certificate. An unknown answer is no problem.
export function customDomainProblem(d: DomainCheck | undefined): DomainProblem | undefined {
  if (!d) return undefined;
  if (d.dns.status === "mismatch") return { text: "DNS points elsewhere", tone: "warning" };
  if (d.dns.status === "unresolved") return { text: "No DNS record found", tone: "warning" };
  switch (d.tls.status) {
    case "failed":
      return { text: d.tls.cause === "expired" ? "Certificate expired" : "Certificate failed", tone: "warning" };
    case "issuing":
    case "missing":
      if (d.tls.cause === "cert_manager_missing") return { text: "No certificate, HTTP only", tone: "info" };
      return { text: "Waiting for a certificate", tone: "info" };
    default:
      return undefined;
  }
}

// domainUnproven: the read left open whether the domain answers. A DNS check
// skipped without a message is one kuso never makes (internal hosts).
export function domainUnproven(d: DomainCheck | undefined): boolean {
  if (!d) return true;
  if (customDomainProblem(d)?.tone === "warning") return false;
  if (d.tls.status === "issuing" || d.tls.status === "missing") return d.tls.cause !== "cert_manager_missing";
  return d.tls.status === "unknown" || (d.dns.status === "skipped" && !!d.dns.message);
}

export interface FleetDomains {
  projects: Record<string, { service: string; env: string; domains: DomainCheck[] }[]>;
}

export type ProjectDomains = FleetDomains["projects"][string];

// projectDomainsOf is one project's part of the fleet read; undefined until
// the read has answered.
export function projectDomainsOf(fleet: FleetDomains | undefined, project: string): ProjectDomains | undefined {
  return fleet && (fleet.projects[project] ?? []);
}

const FLEET_DOMAINS_KEY = ["fleet", "domains"] as const;

// useFleetDomains reads the custom domains of every production service the
// caller can see, once for the whole page.
export function useFleetDomains(enabled = true) {
  return useQuery({
    queryKey: FLEET_DOMAINS_KEY,
    queryFn: () => api<FleetDomains>("/api/domains/status"),
    enabled,
    staleTime: 60_000,
    refetchInterval: 2 * 60_000,
    refetchOnWindowFocus: false,
    retry: false,
    meta: { skipGlobalErrorToast: true },
  });
}

// useDomainProblem looks one custom host up in the fleet read. Other envs, and
// servers without the fleet endpoint, are asked per environment. A failed or
// pending read says nothing against the domain.
function useDomainProblem(
  project: string,
  service: string | undefined,
  envSegment: string,
  host: string | undefined,
): DomainProblem | undefined {
  const asked = !!service && !!host;
  const inFleet = envSegment === "production";
  const fleet = useFleetDomains(asked && inFleet);
  const unsupported = fleet.error instanceof ApiError && fleet.error.status === 404;
  const single = useQuery({
    queryKey: ["projects", project, "domain-status", service, envSegment],
    queryFn: () =>
      api<{ domains?: DomainCheck[] }>(
        `/api/projects/${encodeURIComponent(project)}/services/${encodeURIComponent(service ?? "")}/envs/${encodeURIComponent(envSegment)}/domains/status`,
      ),
    enabled: asked && (!inFleet || unsupported),
    staleTime: 5 * 60_000,
    refetchOnWindowFocus: false,
    retry: false,
    meta: { skipGlobalErrorToast: true },
  });
  if (!host) return undefined;
  const domains =
    inFleet && !unsupported
      ? fleet.data?.projects[project]?.find((e) => e.service === service)?.domains
      : single.data?.domains;
  return customDomainProblem(domains?.find((x) => x.host.toLowerCase() === host.toLowerCase()));
}

// domainSettingsHref opens the service's domain settings.
function domainSettingsHref(project: string, service: string, envSegment: string): string {
  return `${servicePageHref(project, service, { env: envSegment, tab: "settings" })}#domains`;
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

// A problem with the custom domain on show, and where to fix it.
export interface DomainWarning extends DomainProblem {
  settingsHref: string;
}

// useLiveProjectDomain keeps a project's custom domain on show while it can't
// answer, says why, and links to the kuso host that does.
export function useLiveProjectDomain(
  project: string,
  primary: ProjectDomain | undefined,
): (Pick<ProjectDomain, "host" | "href"> & { warning?: DomainWarning }) | undefined {
  const custom = primary?.custom;
  const problem = useDomainProblem(project, custom?.service, "production", custom ? primary?.host : undefined);
  if (!primary || !custom || !problem) return primary;
  return {
    host: primary.host,
    href: custom.fallback?.href ?? primary.href,
    warning: { ...problem, settingsHref: domainSettingsHref(project, custom.service, "production") },
  };
}

// liveUrlFallback: when url is the env's custom domain, that host and
// the env's kuso auto-host URL to open while it isn't serving. Plain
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

export interface LiveUrl {
  // The address to show.
  url: string | undefined;
  // Where its link goes: the kuso host while the custom domain can't answer.
  href: string | undefined;
  warning?: DomainWarning;
}

// useLiveUrl applies a precomputed fallback to a URL.
export function useLiveUrl(
  project: string,
  serviceShort: string,
  url: string | undefined,
  fallback: LiveUrlFallback | undefined,
): LiveUrl {
  const envSegment = fallback?.envSegment ?? "production";
  const problem = useDomainProblem(project, serviceShort, envSegment, fallback?.customHost);
  if (!fallback || !problem) return { url, href: url };
  return { url, href: fallback.fallbackUrl, warning: { ...problem, settingsHref: domainSettingsHref(project, serviceShort, envSegment) } };
}

// useLiveServiceUrl is the same rule for one service's own URL.
export function useLiveServiceUrl(
  project: string,
  serviceShort: string,
  env: KusoEnvironmentSummary | undefined,
  url: string | undefined,
): LiveUrl {
  return useLiveUrl(project, serviceShort, url, liveUrlFallback(env, url));
}
