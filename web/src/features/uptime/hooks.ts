"use client";

import { useQuery } from "@tanstack/react-query";
import { STATUS_POLL_MS } from "@/lib/polling";
import { getProjectUptime } from "./api";

export function useProjectUptime(project: string) {
  return useQuery({
    queryKey: ["uptime", project],
    queryFn: () => getProjectUptime(project),
    enabled: !!project,
    refetchInterval: STATUS_POLL_MS,
  });
}
