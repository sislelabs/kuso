"use client";

import { useQuery } from "@tanstack/react-query";
import { STATUS_POLL_MS } from "@/lib/polling";
import { getFleetUptime, getProjectUptime } from "./api";

export function useProjectUptime(project: string) {
  return useQuery({
    queryKey: ["uptime", project],
    queryFn: () => getProjectUptime(project),
    enabled: !!project,
    refetchInterval: STATUS_POLL_MS,
  });
}

export function useFleetUptimeChecks(enabled = true) {
  return useQuery({
    queryKey: ["fleet", "uptime"],
    queryFn: getFleetUptime,
    enabled,
    refetchInterval: 60_000,
    staleTime: 30_000,
    retry: false,
  });
}
