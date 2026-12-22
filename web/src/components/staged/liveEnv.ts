import type { SeenVar, StagedEnv } from "@/features/staged";
import { serviceRowVars, toRow } from "@/components/service/envVarTransforms";
import { knownValue } from "@/components/service/envvars/staging";
import type { KusoEnvVar } from "@/types/projects";

export interface LiveVar {
  // As the editor writes it (${{ addon.KEY }} for a ref); undefined when
  // this role can't read it.
  value: string | undefined;
  seen: SeenVar;
}

// What the server shows instead of a value the role may not read.
const MASK = "••••••••";

export function liveEnv(
  vars: readonly KusoEnvVar[],
  project: string,
  addonByConn: Map<string, string>,
  knownScopes: string[],
): Map<string, LiveVar> {
  return new Map(
    vars.map((v) => {
      const value = v.value === MASK ? undefined : knownValue(toRow(v, project, addonByConn, knownScopes));
      const { name, value: raw, valueFrom, source, addon } = v;
      return [name ?? "", { value, seen: { name, value: raw, valueFrom, source, addon } }];
    }),
  );
}

// envConflicts names the staged variables someone else added, changed or
// removed since they were staged. A value nobody could compare isn't one.
export function envConflicts(staged: StagedEnv | undefined, live: ReadonlyMap<string, LiveVar>): string[] {
  const moved = ({ name, before }: { name: string; before: string | null | undefined }) => {
    const now = live.get(name);
    if (before === undefined) return false;
    if (before === null) return !!now;
    return !now || (now.value !== undefined && now.value !== before);
  };
  const set = (staged?.set ?? []).filter((e) => live.get(e.name)?.value !== e.value && moved(e));
  const unset = (staged?.unset ?? []).filter((u) => live.has(u.name) && moved(u));
  return [...set, ...unset].map((e) => e.name);
}

// currentOf is a variable's value now: null when it isn't set, undefined
// when it can't be read.
export function currentOf(
  live: ReadonlyMap<string, LiveVar> | undefined,
  { name, before }: { name: string; before: string | null | undefined },
): string | null | undefined {
  if (!live) return before;
  const now = live.get(name);
  return now ? now.value : null;
}

export function envSeenOf(staged: StagedEnv | undefined, live: ReadonlyMap<string, LiveVar>): Record<string, SeenVar | null> {
  const names = [...(staged?.set ?? []).filter((e) => !e.lost), ...(staged?.unset ?? [])].map((e) => e.name);
  return Object.fromEntries(names.map((n) => [n, live.get(n)?.seen ?? null]));
}

export interface MassRemoval {
  removed: number;
  // How many variables the service has now; undefined when they can't be read.
  total: number | undefined;
}

// massRemoval: does the staged set take away all or most of a service's own
// variables? Rarely meant, and it can't be undone from the review.
export function massRemoval(staged: StagedEnv | undefined, vars: readonly KusoEnvVar[] | undefined): MassRemoval | null {
  const unset = staged?.unset ?? [];
  if (!vars) return unset.length >= 3 ? { removed: unset.length, total: undefined } : null;
  const own = new Set(serviceRowVars(vars).filter((v) => v.source !== "addon-secret").map((v) => v.name));
  const removed = unset.filter((u) => own.has(u.name)).length;
  const most = removed >= 3 && removed * 2 > own.size;
  return removed > 0 && (removed === own.size || most) ? { removed, total: own.size } : null;
}

export function massRemovalText({ removed, total }: MassRemoval): string {
  const vars = (n: number) => `${n} ${n === 1 ? "variable" : "variables"}`;
  if (total === undefined) return vars(removed);
  if (removed < total) return `${removed} of ${vars(total)}`;
  return total === 1 ? "the only variable" : `all ${vars(total)}`;
}
