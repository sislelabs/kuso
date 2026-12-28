import type { NodeSummary } from "./nodes";

export interface NodeLabel {
  key: string;
  value: string;
}

export type LabelMap = Record<string, string>;

export function labelRows(labels: LabelMap): NodeLabel[] {
  return Object.entries(labels).map(([key, value]) => ({ key, value }));
}

export function labelMap(rows: readonly NodeLabel[]): LabelMap {
  return Object.fromEntries(rows.filter((r) => r.key.trim()).map((r) => [r.key.trim(), r.value]));
}

export function sameLabels(a: LabelMap, b: LabelMap): boolean {
  const keys = Object.keys(a);
  return keys.length === Object.keys(b).length && keys.every((k) => Object.hasOwn(b, k) && a[k] === b[k]);
}

// rebaseLabels carries edited rows over from the labels the edit started
// from (`was`) to the node's labels as they are now: rows added, changed or
// removed here stay so, and the rest follow the node.
export function rebaseLabels(rows: readonly NodeLabel[], was: LabelMap, now: LabelMap): NodeLabel[] {
  const out: NodeLabel[] = [];
  const edited = labelMap(rows);
  for (const r of rows) {
    const key = r.key.trim();
    const untouched = key !== "" && Object.hasOwn(was, key) && was[key] === r.value;
    if (!untouched) out.push(r);
    else if (Object.hasOwn(now, key)) out.push({ key: r.key, value: now[key] });
  }
  for (const [key, value] of Object.entries(now)) {
    if (!Object.hasOwn(was, key) && !Object.hasOwn(edited, key)) out.push({ key, value });
  }
  return out;
}

export interface PlacementOption {
  value: string;
  // On no node right now, only in the stored rule.
  missing: boolean;
}

// withStored lists what the cluster has plus what a rule already names, so a
// rule for a node or label that went away can still be seen and removed.
export function withStored(live: Iterable<string>, stored: readonly string[]): PlacementOption[] {
  const known = new Set(live);
  return [...new Set([...known, ...stored.filter(Boolean)])]
    .sort()
    .map((value) => ({ value, missing: !known.has(value) }));
}

// nodeLabelValues maps each label key on the nodes to the values it has.
export function nodeLabelValues(nodes: readonly NodeSummary[]): Map<string, Set<string>> {
  const out = new Map<string, Set<string>>();
  for (const n of nodes) {
    for (const [k, v] of Object.entries(n.kusoLabels ?? {})) {
      out.set(k, (out.get(k) ?? new Set()).add(v));
    }
  }
  return out;
}
