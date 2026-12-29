"use client";

import { useQuery } from "@tanstack/react-query";
import { listKubeEvents } from "./api";

export function useKubeEvents(namespace: string, enabled: boolean) {
  return useQuery({
    queryKey: ["kubernetes", "events", namespace],
    queryFn: () => listKubeEvents(namespace),
    enabled,
    // The server reads events at most every 10s.
    refetchInterval: 30_000,
  });
}
