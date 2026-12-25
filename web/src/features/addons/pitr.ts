import { api } from "@/lib/api-client";

// Point-in-time recovery of a Postgres addon (server: backups_pitr.go).

export type PitrState = "off" | "starting" | "archiving" | "behind" | "failed" | "gap";

export type PitrWindow = { generation: string; start: string; end: string };

export type PitrRestore = {
  phase: "running" | "failed" | "done";
  sourceAddon: string;
  targetTime: string;
  recoveredTo?: string;
  replayedToEnd?: boolean;
  message?: string;
};

export type PitrStatus = {
  enabled: boolean;
  supported: boolean;
  reason?: string;
  state: PitrState;
  detail?: string;
  lastArchivedAt?: string;
  lastBaseBackupAt?: string;
  window?: PitrWindow;
  windows: PitrWindow[];
  restore?: PitrRestore;
};

const base = (project: string, addon: string) =>
  `/api/projects/${encodeURIComponent(project)}/addons/${encodeURIComponent(addon)}/pitr`;

export const pitrQueryKey = (project: string, addon: string) => ["addons", project, addon, "pitr"] as const;

export const getPitr = (project: string, addon: string) => api<PitrStatus>(base(project, addon));

export const setPitr = (project: string, addon: string, enabled: boolean) =>
  api<PitrStatus>(base(project, addon), { method: "PUT", body: { enabled } });

export const restorePitr = (project: string, addon: string, targetTime: string, into: string) =>
  api<{ addon: string; targetTime: string; phase: string }>(`${base(project, addon)}/restore`, {
    method: "POST",
    body: { targetTime, into },
  });

export const purgePitr = (project: string, addon: string) =>
  api<{ objects: number; bytes: number }>(`${base(project, addon)}/archive?confirm=${encodeURIComponent(addon)}`, {
    method: "DELETE",
  });

const pad = (n: number) => String(n).padStart(2, "0");

// toLocalInput renders a date for <input type="datetime-local" step="1">.
export function toLocalInput(d: Date): string {
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`;
}

// fromLocalInput parses that input in the browser's zone; null when empty
// or incomplete.
export function fromLocalInput(v: string): Date | null {
  if (!v) return null;
  const d = new Date(v);
  return Number.isNaN(d.getTime()) ? null : d;
}

// localInstants is every instant that shows as v in the browser's zone:
// none when empty or incomplete, two in the hour repeated when clocks go
// back (new Date picks only one of them), else one, earliest first.
export function localInstants(v: string): Date[] {
  const guess = fromLocalInput(v);
  if (!guess) return [];
  const day = 86_400_000;
  // The wall time read as UTC, minus each offset in force around it.
  const wall = guess.getTime() - guess.getTimezoneOffset() * 60_000;
  const offsets = new Set([new Date(wall - day).getTimezoneOffset(), new Date(wall + day).getTimezoneOffset()]);
  const out = [...offsets]
    .map((o) => new Date(wall + o * 60_000))
    .filter((d) => toLocalInput(d) === toLocalInput(guess))
    .sort((a, b) => a.getTime() - b.getTime());
  return out.length ? out : [guess];
}

// windowBounds are the whole seconds inside a window: the input has
// one-second resolution and the window usually doesn't start on one.
export function windowBounds(w: PitrWindow): { min: Date; max: Date } {
  return {
    min: new Date(Math.ceil(Date.parse(w.start) / 1000) * 1000),
    max: new Date(Math.floor(Date.parse(w.end) / 1000) * 1000),
  };
}

export function inWindows(d: Date, windows: PitrWindow[]): boolean {
  return windows.some((w) => {
    const b = windowBounds(w);
    return d >= b.min && d <= b.max;
  });
}

export function utcText(d: Date): string {
  return `${d.toISOString().slice(0, 19).replace("T", " ")} UTC`;
}
