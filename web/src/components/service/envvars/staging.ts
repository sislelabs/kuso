import type { StagedEnv } from "@/features/staged";
import { rid, type Row } from "@/components/service/envVarTransforms";
import { isSensitiveVar } from "./sensitivity";

interface Plan {
  valueWrites: { name: string; value: string }[];
  deletes: string[];
  // Staged names still waiting for their value.
  lost: string[];
}

// The deployed value as the editor knows it; undefined when it's held off
// the CR and wasn't revealed (secret-backed, blank on read).
export function knownValue(b: Row | undefined): string | undefined {
  if (!b) return undefined;
  if (b.addon && !b.value.startsWith("${{")) return `\${{ ${b.addon}.${b.name.trim()} }}`;
  if ((b.secretBacked || b.fromSecret) && b.value === "") return undefined;
  return b.value;
}

// toStagedEnv turns the editor's plan into the staged form, keeping each
// variable's deployed value for the review. An edit already in `prev` keeps
// the value it was made against, so a change someone else deployed since
// still shows as one.
export function toStagedEnv(plan: Plan, baseline: readonly Row[], rows: readonly Row[], prev?: StagedEnv): StagedEnv | undefined {
  const prevSet = new Map((prev?.set ?? []).map((e) => [e.name, e]));
  const prevUnset = new Map((prev?.unset ?? []).map((u) => [u.name, u]));
  const byName = new Map(baseline.map((b) => [b.name.trim(), b]));
  const rowByName = new Map(rows.map((r) => [r.name.trim(), r]));
  const set: StagedEnv["set"] = plan.valueWrites.map((w) => {
    const b = byName.get(w.name);
    const r = rowByName.get(w.name);
    const p = prevSet.get(w.name);
    return {
      name: w.name,
      value: w.value,
      before: p?.value === w.value && !p.lost && p.before !== undefined ? p.before : b ? knownValue(b) : null,
      // Same rule the editor uses to mask a value; secret-backed storage
      // alone isn't it, since every plain value is stored that way.
      sensitive: isSensitiveVar(w.name, w.value) || (!!b && isSensitiveVar(b.name, b.value)) || !!r?.fromSecret,
    };
  });
  for (const name of plan.lost) {
    set.push({ name, value: "", before: byName.has(name) ? undefined : null, sensitive: true, lost: true });
  }
  const unset = plan.deletes.map((name) => {
    const b = byName.get(name);
    return { name, before: prevUnset.get(name)?.before ?? knownValue(b), sensitive: !!b && (b.fromSecret || isSensitiveVar(name, b.value)) };
  });
  if (set.length === 0 && unset.length === 0) return undefined;
  return { set, unset };
}

export function sameStagedEnv(a: StagedEnv | undefined, b: StagedEnv | undefined): boolean {
  return JSON.stringify(a ?? null) === JSON.stringify(b ?? null);
}

// isRowStaged: the store holds this row's current value for the next deploy.
export function isRowStaged(row: Pick<Row, "name" | "value">, staged: StagedEnv | undefined): boolean {
  const name = row.name.trim();
  return !!staged?.set.some((e) => e.name === name && e.value === row.value);
}

// rowStageMarker is the per-row truth the table shows. A row the store
// holds is staged even while another row's error blocks restaging; an
// edit that the error kept out of the store is "not staged".
export function rowStageMarker(o: { changed: boolean; staged: boolean; blocked: boolean }): "staged" | "not-staged" | null {
  if (o.staged) return "staged";
  if (!o.changed) return null;
  return o.blocked ? "not-staged" : "staged";
}

// isEmptyDraft: a row added in this editor that never got a value and
// isn't in the store. It's a placeholder, so leaving it drops it.
export function isEmptyDraft(row: Row, staged: StagedEnv | undefined): boolean {
  return !row.origName && row.value === "" && !isRowStaged(row, staged);
}

// rebaseRows moves the editor onto a newer read of the variables: a row the
// user hasn't touched since `from` follows `to`, an edited or removed one stays
// as it was left, and a variable that is new in `to` is taken in. Without it
// the difference between the two reads counted as the user's own edits.
export function rebaseRows(from: readonly Row[], to: readonly Row[], rows: readonly Row[]): Row[] {
  const old = new Map(from.map((r) => [r.name.trim(), r]));
  const now = new Map(to.map((r) => [r.name.trim(), r]));
  const held = new Set(rows.map((r) => r.name.trim()));
  const out = rows.flatMap((r) => {
    const was = old.get(r.name.trim());
    if (!was || r.lost || r.value !== was.value || r.fromSecret !== was.fromSecret) return [r];
    const next = now.get(r.name.trim());
    return next ? [{ ...next, id: r.id }] : [];
  });
  return [...out, ...to.filter((r) => !old.has(r.name.trim()) && !held.has(r.name.trim()))];
}

// applyStagedEnv lays staged edits over the deployed rows, sorted like the
// editor's own load.
export function applyStagedEnv(baseline: readonly Row[], staged: StagedEnv | undefined): Row[] {
  if (!staged) return [...baseline];
  const removed = new Set(staged.unset.map((u) => u.name));
  const out = baseline.filter((r) => !removed.has(r.name.trim()));
  for (const s of staged.set) {
    const i = out.findIndex((r) => r.name.trim() === s.name);
    if (i >= 0) {
      out[i] = { ...out[i], value: s.value, fromSecret: false, origValueFrom: undefined, visible: true, ...(s.lost ? { lost: true } : {}) };
    } else {
      out.push({
        id: rid(),
        name: s.name,
        value: s.value,
        fromSecret: false,
        secretBacked: false,
        visible: true,
        ...(s.lost ? { lost: true } : {}),
      });
    }
  }
  return out.sort((a, b) => a.name.toLowerCase().localeCompare(b.name.toLowerCase()));
}
