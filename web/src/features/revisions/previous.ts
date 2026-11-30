import type { Revision } from "./api";
import { changedNames } from "./describe";

// What a revision changed: the top-level keys of a PATCH snapshot
// ({patch:{healthcheck:…}}), or the op of a whole-list snapshot
// ({op:"service.envVars", envVars:[…]}). null = not replayable.
export function changedKeys(rev: Revision): string[] | null {
  const s = rev.snapshot;
  if (!s || typeof s !== "object") return null;
  const o = s as Record<string, unknown>;
  if (o.informational === true) return null;
  if (o.patch && typeof o.patch === "object") {
    const keys = Object.keys(o.patch as Record<string, unknown>).sort();
    return keys.length > 0 ? keys : null;
  }
  if (typeof o.op === "string" && o.op) return [`op:${o.op}`];
  return null;
}

const VAR_OPS = new Set(["service.envVars", "service.envSecret", "environment.overrides"]);

function snapshotField(rev: Revision, field: "op" | "undo" | "revertOf"): string {
  const s = rev.snapshot;
  if (!s || typeof s !== "object") return "";
  const v = (s as Record<string, unknown>)[field];
  return typeof v === "string" ? v : "";
}

// isVarChange: the revision set or removed variables, secret-backed or not.
export function isVarChange(rev: Revision): boolean {
  return VAR_OPS.has(snapshotField(rev, "op"));
}

// isConfigChange: the revision changed config, including secret writes,
// which carry no replayable snapshot.
export function isConfigChange(rev: Revision): boolean {
  return isVarChange(rev) || changedKeys(rev) !== null;
}

export const revertedId = (rev: Revision): string => snapshotField(rev, "revertOf");

// mergeVarSets folds the revisions of one deployed set of variables, which
// are stored one per kind of storage and undone together, into one row.
export function mergeVarSets(revs: readonly Revision[]): Revision[] {
  const out: Revision[] = [];
  const at = new Map<string, number>();
  for (const r of revs) {
    const undo = isVarChange(r) ? snapshotField(r, "undo") : "";
    const key = undo ? `${r.kind}/${r.name}/${undo}` : "";
    const i = key ? at.get(key) : undefined;
    if (i === undefined) {
      if (key) at.set(key, out.length);
      out.push(r);
      continue;
    }
    const names = [...new Set([...changedNames(out[i]), ...changedNames(r)])].sort();
    out[i] = { ...out[i], changedKeys: names, undoable: out[i].undoable && r.undoable };
  }
  return out;
}

// Service fields whose change replaces the pods. A field missing here never
// counts as the start of a rollout and is never reverted.
const ROLLING_FIELDS = new Set([
  "command",
  "healthcheck",
  "image",
  "placement",
  "platformApiEgress",
  "port",
  "privateEgress",
  "publicEnv",
  "release",
  "resources",
  "runtime",
  "securityContext",
  "tcpLiveness",
  "volumes",
]);
const ROLLING_OPS = new Set(["op:service.sharedEnvKeys", "op:service.subscribedAddons"]);

function rollsPods(rev: Revision): boolean {
  if (isVarChange(rev)) return true;
  return changedKeys(rev)?.some((k) => ROLLING_FIELDS.has(k) || ROLLING_OPS.has(k)) ?? false;
}

// Fields a service starts without, and the PATCH that puts each back.
const DEFAULTS: Record<string, { patch: Record<string, unknown>; label: string }> = {
  healthcheck: { patch: { healthcheck: { path: "" } }, label: "the default TCP port check" },
  command: { patch: { command: [] }, label: "the image's own start command" },
  release: { patch: { release: { clear: true } }, label: "no release command" },
};

export type RevertStep =
  // Restore the variables to their state before `change`.
  | { kind: "undo-vars"; change: Revision }
  // Re-apply the config `target` left.
  | { kind: "replay"; change: Revision; target: Revision }
  | { kind: "default"; change: Revision; patch: Record<string, unknown>; label: string };

export interface RevertPlan {
  // The newest change that replaced the pods: what started the rollout.
  change: Revision;
  steps: RevertStep[];
  // Every variable change of the rollout.
  variables: Revision[];
  // Changes of the same rollout that stay: kuso has no earlier value.
  kept: Revision[];
}

const at = (r: Revision) => Date.parse(r.createdAt);

// stepFor puts one settings change back, or null when no revision holds
// exactly the fields it set.
function stepFor(rev: Revision, older: readonly Revision[]): RevertStep | null {
  const keys = changedKeys(rev);
  if (!keys) return null;
  for (const r of older) {
    if (r.kind !== rev.kind || r.name !== rev.name) continue;
    const k = changedKeys(r);
    if (!k || !k.some((x) => keys.includes(x))) continue;
    // A revision that set these fields along with others holds the value
    // to go back to, but replaying it would drag the others along.
    if (k.length !== keys.length || k.some((x, i) => x !== keys[i])) return null;
    return { kind: "replay", change: rev, target: r };
  }
  if (keys.some((k) => !DEFAULTS[k])) return null;
  return {
    kind: "default",
    change: rev,
    patch: Object.assign({}, ...keys.map((k) => DEFAULTS[k].patch)) as Record<string, unknown>,
    label: keys.map((k) => DEFAULTS[k].label).join(" and "),
  };
}

// planRevert works out how to get back to the config the version still
// serving runs with: every pod-rolling change since it started, taken back
// together. A change already reverted since cancels out, so a revert never
// brings an older broken config back.
export function planRevert(revisions: readonly Revision[], servingSince: string | undefined): RevertPlan | null {
  const sorted = revisions.filter((r) => Number.isFinite(at(r))).sort((a, b) => at(b) - at(a));
  const rolling = sorted.filter(rollsPods);
  const change = rolling[0];
  if (!change) return null;
  const since = Date.parse(servingSince ?? "");
  // A serving pod replaced mid-rollout is younger than the change itself;
  // the newest change is then the only one known not to have served.
  const run = Number.isFinite(since) && at(change) > since ? rolling.filter((r) => at(r) > since) : [change];

  const scope = (r: Revision) => `${r.kind}/${r.name}/${isVarChange(r) ? "vars" : changedKeys(r)?.join()}`;
  const live: Revision[] = [];
  const cancelled = new Set<Revision>();
  run.forEach((r, i) => {
    if (cancelled.has(r)) return;
    const undone = revertedId(r);
    const j = undone ? run.findIndex((x, n) => n > i && x.id === undone) : -1;
    if (j < 0) {
      live.push(r);
      return;
    }
    for (const x of run.slice(i, j + 1)) if (scope(x) === scope(r)) cancelled.add(x);
  });

  const steps: RevertStep[] = [];
  const kept: Revision[] = [];
  const oldestFirst = [...live].reverse();
  const seen = new Set<string>();
  for (const r of oldestFirst) {
    if (seen.has(scope(r))) continue;
    seen.add(scope(r));
    const same = oldestFirst.filter((x) => scope(x) === scope(r));
    const step: RevertStep | null = !isVarChange(r)
      ? stepFor(r, sorted.slice(sorted.indexOf(r) + 1))
      : same.every((x) => x.undoable)
        ? { kind: "undo-vars", change: r }
        : null;
    if (step) steps.push(step);
    else kept.push(...same);
  }
  return { change, steps, variables: live.filter(isVarChange), kept };
}
