import { useQuery } from "@tanstack/react-query";
import { testHealthcheck, type HealthcheckTestResult } from "@/features/services";
import { useCanOnProject, Perms } from "@/features/auth";

// Paths apps commonly answer health on, in the order we offer them.
export const HEALTH_CANDIDATES = ["/healthz", "/health", "/api/health"] as const;

// A detected path must answer 2xx: a 3xx is usually a redirect to a login
// page, which would pass the probe and hide a real outage.
export function answersHealthy(r: HealthcheckTestResult | null): boolean {
  return !!r && !r.error && r.status !== undefined && r.status >= 200 && r.status < 300;
}

// detectHealthPath asks the running service which common health path it
// answers. null when none does.
export async function detectHealthPath(
  probe: (path: string) => Promise<HealthcheckTestResult | null>,
): Promise<string | null> {
  for (const path of HEALTH_CANDIDATES) {
    if (answersHealthy(await probe(path).catch(() => null))) return path;
  }
  return null;
}

// healthPathQuery runs detectHealthPath only when refetched. Each candidate
// the app lacks shows up in its logs (and so in its error count) as a 404,
// so opening the settings must not send them.
export function healthPathQuery(project: string, service: string, env: string, probe: typeof testHealthcheck = testHealthcheck) {
  return {
    queryKey: ["health-path-detect", project, service, env],
    enabled: false,
    staleTime: 10 * 60_000,
    retry: false,
    queryFn: () => detectHealthPath((path) => probe(project, service, { path, env })),
  };
}

export function useDetectedHealthPath(args: { project: string; service: string; env: string }) {
  const canProbe = useCanOnProject(args.project, Perms.Deploy);
  const q = useQuery(healthPathQuery(args.project, args.service, args.env));
  return { canProbe, detect: () => void q.refetch(), data: q.data, isFetching: q.isFetching, isFetched: q.isFetched };
}
