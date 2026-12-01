"use client";

import { useEffect } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api } from "@/lib/api-client";
import { env as appEnv } from "@/lib/env";
import type { StatusMeta } from "@/lib/status";

export interface VolumeBackupState {
  volume: string;
  scheduled: boolean;
  schedule?: string;
  retentionDays: number;
  stopDuring?: boolean;
  unprotected: boolean;
  healthy: boolean;
  secretPresent: boolean;
  lastSuccessAt?: string;
  running?: string;
  // Scheduled, but kuso hasn't set the backup up yet.
  pending?: boolean;
  detail?: string;
}

export interface VolumeBackupStatus {
  environment: string;
  production: boolean;
  storageConfigured: boolean;
  volumes: VolumeBackupState[];
}

export interface VolumeBackup {
  key: string;
  size: number;
  when: string;
  kind: "scheduled" | "manual" | "pre-restore";
  consistency?: "stable" | "changed";
  stopped?: boolean;
}

export type VolumeJobPhase = "Stopping" | "Running" | "Succeeded" | "Failed";

export interface VolumeJob {
  job: string;
  kind: string;
  phase: VolumeJobPhase;
  into?: string;
  message?: string;
}

export interface VolumeRef {
  project: string;
  service: string;
  volume: string;
  env: string;
}

const base = (project: string, service: string) =>
  `/api/projects/${encodeURIComponent(project)}/services/${encodeURIComponent(service)}/volumes`;
const one = (r: VolumeRef) => `${base(r.project, r.service)}/${encodeURIComponent(r.volume)}/backups`;
const q = (env: string) => `?env=${encodeURIComponent(env)}`;

const statusKey = (project: string, service: string, env: string) =>
  ["projects", project, "services", service, "volume-backups", env] as const;
const listKey = (r: VolumeRef) => [...statusKey(r.project, r.service, r.env), r.volume] as const;

export function useVolumeBackupStatus(project: string, service: string, env: string, enabled: boolean) {
  return useQuery({
    queryKey: statusKey(project, service, env),
    queryFn: () => api<VolumeBackupStatus>(`${base(project, service)}/backups${q(env)}`),
    enabled: enabled && !!project && !!service,
    refetchInterval: 30_000,
  });
}

export function useVolumeBackups(ref: VolumeRef, enabled: boolean) {
  return useQuery({
    queryKey: listKey(ref),
    queryFn: () => api<VolumeBackup[]>(one(ref) + q(ref.env)),
    enabled,
  });
}

// useVolumeJob follows a job until it ends, then refreshes what it changed.
export function useVolumeJob(ref: VolumeRef, job: string | null) {
  const qc = useQueryClient();
  const query = useQuery({
    queryKey: [...listKey(ref), "job", job],
    queryFn: () => api<VolumeJob>(`${one(ref)}/jobs/${encodeURIComponent(job ?? "")}${q(ref.env)}`),
    enabled: job !== null,
    refetchInterval: (s) => (isFinalPhase(s.state.data?.phase) || s.state.status === "error" ? false : 3000),
  });
  const done = isFinalPhase(query.data?.phase);
  const { project, service, env } = ref;
  useEffect(() => {
    if (done) void qc.invalidateQueries({ queryKey: statusKey(project, service, env) });
  }, [done, qc, project, service, env]);
  return query;
}

export function isFinalPhase(p: VolumeJobPhase | undefined): boolean {
  return p === "Succeeded" || p === "Failed";
}

export function useRunVolumeBackup(ref: VolumeRef) {
  return useMutation({
    mutationFn: (stop: boolean | undefined) =>
      api<{ job: string; stops: boolean }>(`${one(ref)}/run`, { method: "POST", body: { env: ref.env, stop } }),
    meta: { skipGlobalErrorToast: true },
  });
}

export interface RestoreVolumeInput {
  key: string;
  into?: string;
  confirm?: string;
  skipSnapshot?: boolean;
}

export function useRestoreVolume(ref: VolumeRef) {
  return useMutation({
    mutationFn: (input: RestoreVolumeInput) =>
      api<{ job: string }>(`${one(ref)}/restore`, { method: "POST", body: { env: ref.env, ...input } }),
    meta: { skipGlobalErrorToast: true },
  });
}

// A volume can be far larger than a tab can hold, so this is a plain link the
// browser streams to disk.
export function volumeBackupDownloadURL(ref: VolumeRef, key: string): string {
  return `${appEnv.apiBase}${one(ref)}/object?env=${encodeURIComponent(ref.env)}&key=${encodeURIComponent(key)}&timeout=1h`;
}

export type VolumeBadge = StatusMeta;

// volumeBadge is the one wording of "is this volume backed up".
export function volumeBadge(v: Pick<VolumeBackupState, "scheduled" | "healthy" | "unprotected" | "pending">): VolumeBadge {
  if (!v.scheduled) return { label: "Not backed up", tone: "warning" };
  if (v.pending) return { label: "Being set up", tone: "neutral" };
  if (!v.healthy) return { label: "Backups failing", tone: "danger" };
  if (v.unprotected) return { label: "First backup pending", tone: "neutral" };
  return { label: "Backed up", tone: "success" };
}

// copyNote says how far a stored copy can be trusted.
export function copyNote(b: Pick<VolumeBackup, "consistency" | "stopped">): string | null {
  if (b.stopped) return "service stopped";
  if (b.consistency === "changed") return "files changed during the copy";
  return null;
}

const INTO_NAME = /^[a-z0-9](?:[a-z0-9-]{0,30}[a-z0-9])?$/;

// restoreIntoError checks the name of the volume a restore creates.
export function restoreIntoError(name: string, existing: readonly string[]): string | null {
  if (!INTO_NAME.test(name)) return "Lowercase letters, digits and dashes, up to 32 characters";
  if (existing.includes(name)) return "A volume with this name exists";
  return null;
}
