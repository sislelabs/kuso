// blast-radius.ts encodes docs/EDIT_SAFETY.md as structured data so
// the UI can warn — at commit time — what a service/addon spec edit
// will actually do to the running workload.
//
// EDIT_SAFETY.md itself says: "the rows above with ⚠️ or ❌ should
// produce confirmation dialogs in the dashboard." This module is that
// table; DiffConfirmDialog renders the warnings.

import { STOPS_FIRST_NOTE, stopsFirst } from "./rollout-gap";

export type BlastLevel = "info" | "warn" | "danger";

export interface BlastInfo {
  level: BlastLevel;
  // Short, user-facing sentence — what happens when this field saves.
  message: string;
}

// SERVICE_BLAST maps a PatchServiceBody field key to its blast radius.
// Keys match the field names ServiceSettingsPanel.onSave puts on the
// patch body (and the field labels config-as-code surfaces).
const SERVICE_BLAST: Record<string, BlastInfo> = {
  displayName: {
    level: "info",
    message: "Pure UI label — no redeploy, no reconcile.",
  },
  repo: {
    level: "info",
    message: "Only the next build uses the new repo; running pods are untouched.",
  },
  envVars: {
    level: "warn",
    message:
      "Re-renders the Deployment → rolling restart, ~10–30s of mixed-version traffic.",
  },
  envFromSecrets: {
    level: "warn",
    message: "Rolling restart of the pods as the env-from secret rev bumps.",
  },
  image: {
    level: "warn",
    message: "Image pull + rolling restart — the standard deploy path.",
  },
  replicaCount: {
    level: "info",
    message: "Pure scale change; no pod restart (ignored when autoscaling is on).",
  },
  scale: {
    level: "warn",
    message:
      "Re-renders the HPA — brief autoscaler gap. Setting min to 0 also enables sleep.",
  },
  sleep: {
    level: "info",
    message: "Affects idle behaviour only; pods wake on the next request.",
  },
  uptime: {
    level: "info",
    message: "Only changes what kuso pings — no redeploy, no pod restart.",
  },
  resources: {
    level: "warn",
    message:
      "Rewrites the pod spec → rolling restart of every environment. Pods may fail to schedule if no node has room for the new requests.",
  },
  securityContext: {
    level: "warn",
    message: "Rewrites the pod spec → rolling restart of every environment.",
  },
  healthcheck: {
    level: "warn",
    message:
      "Rewrites the probes → rolling restart of every environment. If the path doesn't answer, new pods never go ready and the old ones keep serving.",
  },
  port: {
    level: "warn",
    message:
      "Service targetPort changes — ~5s where new connections fail until Traefik picks up the new endpoint.",
  },
  internal: {
    level: "warn",
    message:
      "Toggles the public Ingress. Going internal removes the public URL; going public re-creates the Ingress (~30s gap).",
  },
  domains: {
    level: "danger",
    message:
      "Ingress rewrite + cert-manager re-issues TLS. Let's Encrypt prod limits: 5 failed validations/hour, 50 certs/week per root domain — don't churn this.",
  },
  placement: {
    level: "warn",
    message:
      "nodeSelector/affinity change — pods are evicted from non-matching nodes and restarted elsewhere. Brief downtime if no matching node has capacity.",
  },
  volumes: {
    level: "danger",
    message:
      "Adding a volume redeploys. REMOVING a volume detaches its PVC and orphans the data — the PVC is not auto-deleted, but no pod mounts it.",
  },
  runtime: {
    level: "danger",
    message:
      "Changing the runtime rewrites the Deployment, Service, Ingress and probes — equivalent to recreating the environment. Prefer delete + recreate.",
  },
  command: {
    level: "warn",
    message: "Rolling restart with the new container command in every environment.",
  },
  privateEgress: {
    level: "warn",
    message:
      "Changes the pod's network-policy label → rolling restart. Turning it on blocks calls to the public internet.",
  },
  platformApiEgress: {
    level: "warn",
    message: "Changes the pod's network-policy label → rolling restart. On lets the pods call the kuso API in-cluster.",
  },
  publicEnv: {
    level: "info",
    message: "Build-time only: changes which variables are inlined into the next build.",
  },
  static: {
    level: "info",
    message: "Only the next build uses it; running pods are untouched until that build deploys.",
  },
  buildpacks: {
    level: "info",
    message: "Only the next build uses it; running pods are untouched until that build deploys.",
  },
  snapshotBeforeDeploy: {
    level: "info",
    message: "Takes effect on the next deploy that runs a release hook.",
  },
  previews: {
    level: "info",
    message:
      "Affects only future PR opens; existing preview environments survive until their TTL.",
  },
  dockerfile: {
    level: "info",
    message: "Only the next build uses it; running pods are untouched until that build deploys.",
  },
  buildArgs: {
    level: "info",
    message: "Build-time only; no effect on running pods until you trigger a rebuild.",
  },
  watchPaths: {
    level: "info",
    message: "Only changes which future pushes trigger a build.",
  },
  release: {
    level: "info",
    message:
      "Runs on the next deploy. If the release Job fails, the new image is not promoted.",
  },
};

// ADDON_BLAST maps an addon patch field to its blast radius. Most
// addon fields are immutable post-creation (StatefulSet PVC templates
// can't change in place) — those are marked danger so the UI can
// steer the user to backup → recreate → restore.
const ADDON_BLAST: Record<string, BlastInfo> = {
  placement: {
    level: "warn",
    message: "Addon pod is evicted and rescheduled — brief data-plane gap; clients reconnect.",
  },
  resources: {
    level: "warn",
    message: "Rolling restart of the addon pod.",
  },
  pooler: {
    level: "info",
    message: "Adds/removes the PgBouncer pooler Deployment; the database itself is untouched.",
  },
  backup: {
    level: "info",
    message: "Changes the backup schedule only; no effect on the running database.",
  },
  version: {
    level: "danger",
    message:
      "The version is set when the addon is created. Postgres moves to a newer major by copying into a new addon (below).",
  },
  size: {
    level: "warn",
    message: "Restarts the addon. With no storage size set, a bigger tier also needs a bigger disk.",
  },
  ha: {
    level: "danger",
    message: "High availability is set when the addon is created. Recreate the addon to change it.",
  },
  storageSize: {
    level: "warn",
    message: "Can only grow, and only where the storage supports it; otherwise it is refused with the reason.",
  },
  database: {
    level: "danger",
    message: "Changing the database name orphans the existing data.",
  },
};

// Fields whose change replaces the pods now.
const ROLLS_PODS = new Set([
  "envVars", "envFromSecrets", "image", "resources", "securityContext", "healthcheck", "port", "placement", "runtime",
  "command", "privateEgress", "platformApiEgress",
]);

// rank orders levels so a set of changes can report its worst case.
const rank: Record<BlastLevel, number> = { info: 0, warn: 1, danger: 2 };

// serviceBlast returns the blast info for one service field, or null
// when the field has no notable blast radius. gap: the service's disk makes
// every rollout stop the old pod first.
export function serviceBlast(field: string, gap = false): BlastInfo | null {
  const info = SERVICE_BLAST[field] ?? null;
  if (!info || !gap || !ROLLS_PODS.has(field)) return info;
  const message =
    field === "healthcheck"
      ? "Rewrites the probes and replaces the pods of every environment. If the path doesn't answer, the service stays down until you change it back."
      : info.message;
  return { level: info.level, message: `${message} ${STOPS_FIRST_NOTE}` };
}

// volumesBlast says what this volume edit does: only a removal is dangerous.
export function volumesBlast(
  before: readonly { name: string; accessMode?: string }[],
  after: readonly { name: string; accessMode?: string }[],
): BlastInfo {
  const gone = before.filter((b) => !after.some((a) => a.name === b.name)).map((b) => b.name);
  if (gone.length > 0) {
    return {
      level: "danger",
      message: `Redeploys without ${gone.join(", ")}. The disk and its data are kept, but nothing mounts ${gone.length === 1 ? "it" : "them"} any more.`,
    };
  }
  const note = stopsFirst(after) ? ` ${STOPS_FIRST_NOTE}` : "";
  return { level: "warn", message: `Redeploys every environment with the changed volumes. No data is removed.${note}` };
}

// addonBlast returns the blast info for one addon field.
export function addonBlast(field: string): BlastInfo | null {
  return ADDON_BLAST[field] ?? null;
}

// worstLevel reduces a set of blast infos to the highest severity
// present — drives the summary banner colour/wording.
export function worstLevel(infos: (BlastInfo | null)[]): BlastLevel {
  let worst: BlastLevel = "info";
  for (const i of infos) {
    if (i && rank[i.level] > rank[worst]) worst = i.level;
  }
  return worst;
}

// summaryFor returns a one-line headline for the confirm dialog given
// the worst blast level among the pending changes.
export function summaryFor(level: BlastLevel, gap = false): string {
  switch (level) {
    case "danger":
      return "One or more changes are destructive or hit a rate limit — review carefully.";
    case "warn":
      if (gap) return `Saving will roll the pods. ${STOPS_FIRST_NOTE}`;
      return "Saving will roll the pods. The current pod stays up until the new one is Ready.";
    default:
      return "These changes apply without restarting the workload.";
  }
}
