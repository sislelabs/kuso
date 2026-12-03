"use client";

import { useQuery, useQueryClient } from "@tanstack/react-query";
import { projectPollMs } from "@/lib/polling";
import { listAddonPods, listServicePods } from "./api";

export function useServicePods(project: string, service: string, env: string | undefined) {
  const qc = useQueryClient();
  return useQuery({
    queryKey: ["pods", "service", project, service, env ?? ""],
    queryFn: () => listServicePods(project, service, env ?? ""),
    enabled: !!project && !!service && !!env,
    refetchInterval: () => projectPollMs(qc, project),
  });
}

export function useAddonPods(project: string, addon: string) {
  return useQuery({
    queryKey: ["pods", "addon", project, addon],
    queryFn: () => listAddonPods(project, addon),
    enabled: !!project && !!addon,
    refetchInterval: 15_000,
  });
}
