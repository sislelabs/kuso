"use client";

import { useMutation, useQueries, useQuery, useQueryClient } from "@tanstack/react-query";
import { toast } from "sonner";
import { ApiError } from "@/lib/api-client";
import { toastError } from "@/lib/errors";
import { listBackups } from "@/features/projects";
import {
  addonBackupsQueryKey,
  getBackupJob,
  isBackupsNotConfigured,
  isJobDone,
  listBackupJobs,
  runBackupNow,
} from "./backups";
import type { BackupJob } from "./backups";
import { getSubscribedAddons, setSubscribedAddons, type SubscribedAddons } from "./api";
import { invalidateProjectDescribe } from "@/features/projects/hooks";
import { putSubscriptionRebased } from "./subscriptionDelta";

export const subscribedAddonsQueryKey = (project: string, service: string) =>
  ["projects", project, "services", service, "subscribed-addons"] as const;

export function useSubscribedAddonsForServices(project: string, services: string[]) {
  return useQueries({
    queries: services.map((service) => ({
      queryKey: subscribedAddonsQueryKey(project, service),
      queryFn: () => getSubscribedAddons(project, service),
      enabled: !!project,
    })),
  });
}

// useToggleAddonSubscription adds/removes one addon from one service's
// subscription list, computed from the service's current list.
export function useToggleAddonSubscription(project: string) {
  const qc = useQueryClient();
  return useMutation({
    // Callers pass a per-call onError; skip the global toast so failures toast once.
    meta: { skipGlobalErrorToast: true },
    mutationFn: async (vars: { service: string; addon: string; on: boolean; current: SubscribedAddons }) => {
      // The PUT replaces the whole list, so toggle against a fresh read
      // rather than this tab's cache (`current`), which may predate another
      // user's change and would silently drop it.
      await putSubscriptionRebased(
        async () => (await getSubscribedAddons(project, vars.service)).subscribed,
        (fresh) => (vars.on ? Array.from(new Set([...fresh, vars.addon])) : fresh.filter((a) => a !== vars.addon)),
        (next, expected) => setSubscribedAddons(project, vars.service, next, expected),
      );
    },
    onSettled: () => {
      // Subscribing rewrites the env's envFromSecrets, which drives the
      // canvas edges, env rows and the service Variables tab (its rows are
      // derived server-side from envFromSecrets). The services prefix also
      // covers the subscribed-addons query.
      qc.invalidateQueries({ queryKey: ["projects", project, "services"] });
      qc.invalidateQueries({ queryKey: ["projects", project, "envs"] });
      invalidateProjectDescribe(qc, project);
    },
  });
}

// useAddonBackups is the one backups-list query: the Overview tile, the
// header's Back up now and the Backups tab all read this cache.
export function useAddonBackups(project: string, addon: string, enabled = true) {
  return useQuery({
    queryKey: addonBackupsQueryKey(project, addon),
    queryFn: () => listBackups(project, addon),
    enabled: enabled && !!project && !!addon,
    refetchInterval: (q) => (isBackupsNotConfigured(q.state.error) ? false : 30_000),
    // A 503 "S3 not set up" is an answer, not a blip worth retrying.
    // So is the storage not answering: the server waited for it already.
    retry: (n, e) => !(e instanceof ApiError) && n < 2,
  });
}

// useBackupJobs lists the addon's recent backup and restore jobs, quickly
// while one is running. Seeing one finish refreshes the stored backups.
export function useBackupJobs(project: string, addon: string) {
  const qc = useQueryClient();
  return useQuery({
    queryKey: [...addonBackupsQueryKey(project, addon), "jobs"] as const,
    queryFn: async () => {
      const key = [...addonBackupsQueryKey(project, addon), "jobs"];
      const before = qc.getQueryData<BackupJob[]>(key) ?? [];
      const jobs = await listBackupJobs(project, addon);
      if (before.some((b) => !isJobDone(b) && isJobDone(jobs.find((j) => j.name === b.name)))) {
        void qc.invalidateQueries({ queryKey: addonBackupsQueryKey(project, addon), exact: true });
      }
      return jobs;
    },
    refetchInterval: (q) => (q.state.data?.some((j) => !isJobDone(j)) ? 3_000 : 20_000),
    refetchIntervalInBackground: false,
    meta: { skipGlobalErrorToast: true },
  });
}

// useBackupJob follows one job to its end, with the reason when it failed.
export function useBackupJob(project: string, addon: string, job: string | undefined, enabled = true) {
  return useQuery({
    queryKey: [...addonBackupsQueryKey(project, addon), "jobs", job ?? ""] as const,
    queryFn: () => getBackupJob(project, addon, job ?? ""),
    enabled: enabled && !!job,
    refetchInterval: (q) => (isJobDone(q.state.data) || q.state.status === "error" ? false : 3_000),
    meta: { skipGlobalErrorToast: true },
  });
}

// useBackupNow runs the addon's scheduled backup job once, on demand.
export function useBackupNow(project: string, addon: string) {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: () => runBackupNow(project, addon),
    onSuccess: (res) => {
      toast.success("Backup started", {
        description: `Follow it under Backups (job ${res.job}).`,
      });
      void qc.invalidateQueries({ queryKey: addonBackupsQueryKey(project, addon) });
    },
    onError: (e) => toastError(e, "Couldn't start the backup"),
  });
}
