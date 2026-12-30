import { api } from "@/lib/api-client";

const PATH = "/api/admin/registry-backup";

export interface RegistryRun {
  state: "running" | "succeeded" | "failed";
  startedAt: string;
  finishedAt?: string;
  snapshot?: string;
  error?: string;
  warning?: string;
  images: number;
  imagesTotal: number;
  uploaded: number;
  uploadedBytes: number;
  reused: number;
}

export interface RegistryBackup {
  enabled: boolean;
  schedule: string;
  retentionDays: number;
  lastSuccess?: string;
  nextRun?: string;
  storageConfigured: boolean;
  backup?: RegistryRun;
  restore?: RegistryRun;
  request?: { kind: "backup" | "restore" };
  health: { healthy: boolean; detail: string };
}

export interface RegistryBackupSettings {
  enabled?: boolean;
  schedule?: string;
  retentionDays?: number;
}

// What the form holds that isn't saved yet.
export interface RegistryBackupDraft {
  schedule?: string;
  retentionDays?: string;
}

// draftAfterSave drops the fields a save sent and keeps the rest: the
// on/off switch saves on its own and must not discard a typed schedule.
export function draftAfterSave(draft: RegistryBackupDraft, sent: RegistryBackupSettings): RegistryBackupDraft {
  return {
    ...(sent.schedule === undefined && draft.schedule !== undefined ? { schedule: draft.schedule } : {}),
    ...(sent.retentionDays === undefined && draft.retentionDays !== undefined ? { retentionDays: draft.retentionDays } : {}),
  };
}

export interface RegistryRestorePlan {
  snapshot: string;
  push: { repo: string; tag: string }[];
  present: string[];
}

export const registryBackupKey = ["admin", "registry-backup"] as const;

export const getRegistryBackup = () => api<RegistryBackup>(PATH);

export const saveRegistryBackup = (body: RegistryBackupSettings) => api<RegistryBackup>(PATH, { method: "PUT", body });

export const runRegistryBackup = () => api<RegistryBackup>(`${PATH}/run`, { method: "POST" });

export const planRegistryRestore = () => api<RegistryRestorePlan>(`${PATH}/restore`, { method: "POST", body: { dryRun: true } });

export const restoreRegistryBackup = (snapshot: string) =>
  api<RegistryBackup>(`${PATH}/restore`, { method: "POST", body: { snapshot } });

// busy: a run is going or waiting for the server to take it up.
export function isBusy(b: RegistryBackup | undefined): boolean {
  return !!b && (!!b.request || b.backup?.state === "running" || b.restore?.state === "running");
}

// runLine says how a run went, in one line.
export function runLine(kind: "backup" | "restore", r: RegistryRun, size: (bytes: number) => string): string {
  if (r.state === "running") return `${kind === "backup" ? "Backing up" : "Restoring"}: ${r.images} of ${r.imagesTotal} images`;
  if (r.state === "failed") return r.error ?? "It failed without saying why.";
  const layers = r.uploaded === 1 ? "layer" : "layers";
  const moved =
    r.uploaded === 0 ? "nothing new to copy" : `${r.uploaded} ${layers} ${kind === "backup" ? "uploaded" : "pushed"} (${size(r.uploadedBytes)})`;
  return `${r.images} ${r.images === 1 ? "image" : "images"}, ${moved}`;
}
