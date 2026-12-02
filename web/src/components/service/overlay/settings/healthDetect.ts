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

// useDetectedHealthPath asks the running service, once, which common
// health path it answers. null while unknown or when none does.
export function useDetectedHealthPath(args: { project: string; service: string; env: string; enabled: boolean }) {
  const canProbe = useCanOnProject(args.project, Perms.Deploy);
  return useQuery({
    queryKey: ["health-path-detect", args.project, args.service, args.env],
    enabled: args.enabled && canProbe,
    staleTime: 10 * 60_000,
    retry: false,
    queryFn: async (): Promise<string | null> => {
      for (const path of HEALTH_CANDIDATES) {
        const r = await testHealthcheck(args.project, args.service, { path, env: args.env }).catch(() => null);
        if (answersHealthy(r)) return path;
      }
      return null;
    },
  });
}
