import { POSTGRES_VERSIONS } from "./version";
import { api, ApiError } from "@/lib/api-client";
import type { KusoAddonSpec } from "@/types/projects";

// Copying a Postgres addon into a new one (server: addons_upgrade.go).

export type UpgradePhase =
  | "starting"
  | "copying"
  | "copied"
  | "failed"
  | "freezing"
  | "final-copying"
  | "switching"
  | "switched"
  | "switch-failed"
  | "rolling-back"
  | "rolled-back";

export type AddonUpgrade = {
  phase: UpgradePhase;
  sourceAddon: string;
  targetAddon: string;
  sourceVersion: string;
  targetVersion: string;
  targetHA?: boolean;
  busy: boolean;
  message?: string;
  tables?: number;
  rows?: number;
  // The old database changed while it was copied; the switch copies again.
  drift?: boolean;
  services?: string[];
  warnings?: string[];
  blockers: string[];
  // Services wrote to the new addon after a switch; another copy erases that.
  // The source takes no writes now.
  sourceReadOnly?: boolean;
  holdsData?: boolean;
  // The backup Job the next step waits for.
  snapshot?: string;
};

// Allows a copy into an addon that holds data of its own.
export type UpgradeReplace = {
  confirmReplace?: string;
  skipSnapshot?: boolean;
};

export type StartUpgradeBody = {
  into: string;
  to?: string;
  variant?: string;
  storageSize?: string;
  ha?: boolean;
} & UpgradeReplace;

const base = (project: string, addon: string) =>
  `/api/projects/${encodeURIComponent(project)}/addons/${encodeURIComponent(addon)}/upgrade`;

export const upgradeQueryKey = (project: string, addon: string) => ["addons", project, addon, "upgrade"] as const;

// null: this addon takes part in no upgrade.
export async function getUpgrade(project: string, addon: string): Promise<AddonUpgrade | null> {
  try {
    return await api<AddonUpgrade>(base(project, addon));
  } catch (e) {
    if (e instanceof ApiError && e.status === 404) return null;
    throw e;
  }
}

export const startUpgrade = (project: string, addon: string, body: StartUpgradeBody) =>
  api<AddonUpgrade>(base(project, addon), { method: "POST", body });

export const switchUpgrade = (project: string, addon: string, replace: UpgradeReplace = {}) =>
  api<AddonUpgrade>(`${base(project, addon)}/switch`, { method: "POST", body: { confirm: addon, ...replace } });

export const rollbackUpgrade = (project: string, addon: string) =>
  api<AddonUpgrade>(`${base(project, addon)}/rollback`, { method: "POST", body: { confirm: addon } });

// upgradeSupported mirrors addons.UpgradeUnsupported.
export function upgradeSupported(spec: KusoAddonSpec, envScope: string | undefined): boolean {
  return (
    spec.kind.toLowerCase() === "postgres" && !spec.ha && !spec.external?.secretName && !spec.useInstanceAddon && !envScope
  );
}

// upgradeTargets are the majors a copy can run: its own (a bigger disk or
// another variant) and newer ones.
export function upgradeTargets(version: string | undefined): string[] {
  const major = Number.parseInt(version || "16", 10);
  return [...POSTGRES_VERSIONS].reverse().filter((v) => Number(v) >= major);
}

export const canSwitch = (u: AddonUpgrade) =>
  (u.phase === "copied" || u.phase === "switch-failed" || u.phase === "rolled-back") && u.blockers.length === 0;

export const canRollBack = (u: AddonUpgrade) => u.phase === "switched" || u.phase === "switching";

export function upgradePhaseText(u: AddonUpgrade): { tone: "info" | "success" | "warning" | "danger"; title: string } {
  switch (u.phase) {
    case "starting":
      return { tone: "info", title: `Starting ${u.targetAddon}` };
    case "copying":
      return { tone: "info", title: `Copying into ${u.targetAddon}. ${u.sourceAddon} keeps serving.` };
    case "copied":
      return { tone: u.blockers.length > 0 ? "warning" : "success", title: `Copied into ${u.targetAddon}. Nothing uses it yet.` };
    case "failed":
      return { tone: "danger", title: "The copy failed. Nothing changed." };
    case "freezing":
      return { tone: "warning", title: `Making ${u.sourceAddon} read-only` };
    case "final-copying":
      return { tone: "warning", title: `${u.sourceAddon} is read-only. Copying once more.` };
    case "switching":
      return { tone: "warning", title: `Moving services to ${u.targetAddon}` };
    case "switched":
      return { tone: "success", title: `Services use ${u.targetAddon}. ${u.sourceAddon} is kept, read-only.` };
    case "switch-failed":
      return {
        tone: "danger",
        title: u.sourceReadOnly
          ? `The switch failed. Nothing moved; ${u.sourceAddon} is being made writable again.`
          : `The switch failed. Nothing moved and ${u.sourceAddon} is writable.`,
      };
    case "rolling-back":
      return { tone: "warning", title: `Moving services back to ${u.sourceAddon}` };
    case "rolled-back":
      return { tone: "info", title: `Services are back on ${u.sourceAddon}` };
    default: {
      const _exhaustive: never = u.phase;
      return { tone: "info", title: _exhaustive };
    }
  }
}
