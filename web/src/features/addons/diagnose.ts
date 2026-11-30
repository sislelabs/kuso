import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api, ApiError } from "@/lib/api-client";

// Mirrors addons.AddonLog / AddonEvent (server-go/internal/addons/diagnose.go).
export interface AddonLog {
  pod: string;
  container: string;
  // The run before the container's last restart.
  previous?: boolean;
  lines: string[];
  error?: string;
}

export interface AddonEvent {
  type: string;
  reason: string;
  message: string;
  summary?: string;
  object: string;
  count: number;
  firstSeen?: string;
  lastSeen?: string;
}

const base = (project: string, addon: string) =>
  `/api/projects/${encodeURIComponent(project)}/addons/${encodeURIComponent(addon)}`;

// Older servers have no such route, and viewers may not read the logs.
const settled = (e: unknown) => e instanceof ApiError && (e.status === 404 || e.status === 403);
const retry = (n: number, e: unknown) => !settled(e) && n < 2;

export function useAddonLogs(project: string, addon: string, opts: { enabled: boolean; tail?: number; poll?: boolean }) {
  const tail = opts.tail ?? 100;
  return useQuery({
    queryKey: ["addons", project, addon, "logs", tail],
    queryFn: async () => (await api<{ logs: AddonLog[] | null }>(`${base(project, addon)}/logs?tail=${tail}`)).logs ?? [],
    enabled: opts.enabled,
    refetchInterval: (q) => (opts.poll === false || settled(q.state.error) ? false : 10_000),
    retry,
  });
}

export function useAddonEvents(project: string, addon: string, enabled: boolean) {
  return useQuery({
    queryKey: ["addons", project, addon, "events"],
    queryFn: async () => (await api<{ events: AddonEvent[] | null }>(`${base(project, addon)}/events`)).events ?? [],
    enabled,
    refetchInterval: (q) => (settled(q.state.error) ? false : 15_000),
    retry,
  });
}

export function useRestartAddon(project: string, addon: string) {
  const qc = useQueryClient();
  return useMutation({
    meta: { skipGlobalErrorToast: true },
    mutationFn: () => api<{ restarted: string[] }>(`${base(project, addon)}/restart`, { method: "POST" }),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["pods", "addon", project, addon] });
      qc.invalidateQueries({ queryKey: ["addons", project, addon] });
      qc.invalidateQueries({ queryKey: ["projects", project, "addons"] });
    },
  });
}

// lastWords is what a failing addon said most recently: the run that died
// when there was one, else the current run. Empty runs don't count.
export function lastWords(logs: readonly AddonLog[], lines: number): { pod: string; container: string; previous: boolean; lines: string[] } | null {
  const pick = logs.find((l) => !l.previous && l.lines.length > 0) ?? logs.find((l) => l.lines.length > 0);
  if (!pick) return null;
  const died = pick.previous ? undefined : logs.find((l) => l.previous && l.pod === pick.pod && l.container === pick.container && l.lines.length > 0);
  // A fresh restart has barely spoken; the run that died says why.
  const src = died && pick.lines.length < lines ? died : pick;
  return { pod: src.pod, container: src.container, previous: !!src.previous, lines: src.lines.slice(-lines) };
}
