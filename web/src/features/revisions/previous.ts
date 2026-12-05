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

// revertedChange names the change this revision took back (it was a revert
// or an undo): "the command change", or "revision 1a2b3c4d" once that one is
// no longer listed. undefined for a direct edit. Undoing such a row puts
// that change back.
export function revertedChange(rev: Revision, history: readonly Revision[]): { what: string; at?: string } | undefined {
  const id = snapshotField(rev, "revertOf");
  if (!id) return undefined;
  const of = history.find((r) => r.id === id);
  if (!of) return { what: `revision ${id.slice(0, 8)}` };
  const keys = changedKeys(of)?.filter((k) => !k.startsWith("op:"));
  if (keys && keys.length > 0) return { what: `the ${keys.join(", ")} change`, at: of.createdAt };
  const names = changedNames(of);
  return { what: names.length > 0 ? `the change to ${names.join(", ")}` : "an earlier change", at: of.createdAt };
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

// holdsEarlierValue: the change stored what it replaced, so it can be taken back.
export function holdsEarlierValue(rev: Revision): boolean {
  const s = rev.snapshot;
  return !!s && typeof s === "object" && (s as Record<string, unknown>).before != null;
}

// isCurrentValue: no newer change touched what this one set, so replaying it
// would change nothing.
export function isCurrentValue(rev: Revision, history: readonly Revision[]): boolean {
  const keys = changedKeys(rev);
  if (!keys) return false;
  const at = Date.parse(rev.createdAt);
  return !history.some(
    (r) =>
      r.id !== rev.id &&
      r.kind === rev.kind &&
      r.name === rev.name &&
      Date.parse(r.createdAt) > at &&
      (changedKeys(r)?.some((k) => keys.includes(k)) ?? false),
  );
}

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

export interface SettingMove {
  field: string;
  from?: string;
  to: string;
}

// A list entry by what names it (a file's path, a domain's host), so a
// file's contents never land in the dialog.
function entryName(v: unknown): string {
  if (typeof v === "string" || typeof v === "number" || typeof v === "boolean") return String(v);
  if (v && typeof v === "object") {
    for (const k of ["path", "host", "name", "key"]) {
      const n: unknown = (v as Record<string, unknown>)[k];
      if (typeof n === "string" && n) return n;
    }
  }
  return "";
}

function plainValue(v: unknown): string {
  if (Array.isArray(v)) {
    if (v.length === 0) return "none";
    const names = v.map(entryName);
    return names.every(Boolean) ? names.join(v.every((x) => typeof x === "string") ? " " : ", ") : `${v.length} entries`;
  }
  if (v && typeof v === "object") {
    return Object.entries(v)
      .map(([k, x]) => `${k}: ${plainValue(x)}`)
      .join(", ");
  }
  return String(v);
}

function showValue(v: unknown): string {
  if (v === undefined || v === null || v === "") return "unset";
  const text = plainValue(v);
  return text.length > 60 ? `${text.slice(0, 59)}…` : text;
}

// settingMoves lists what a settings revert or undo writes: field by field,
// the value it leaves and the one it puts back (undo), or the value it puts
// back (revert). The image has its own line.
export function settingMoves(snapshot: unknown, undo: boolean): SettingMove[] {
  if (!snapshot || typeof snapshot !== "object") return [];
  const o = snapshot as Record<string, unknown>;
  const rec = (v: unknown): Record<string, unknown> => (v && typeof v === "object" && !Array.isArray(v) ? (v as Record<string, unknown>) : {});
  const patch = rec(o.patch);
  const before = rec(o.before);
  return Object.keys(patch)
    .filter((f) => f !== "image")
    .sort()
    .map((field) => (undo ? { field, from: showValue(patch[field]), to: showValue(before[field]) } : { field, to: showValue(patch[field]) }));
}
