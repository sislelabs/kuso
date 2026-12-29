import { relativeTime } from "@/lib/format";

export type CoverageBadge = "on-schedule" | "overdue" | "first-pending" | "unprotected" | "unsupported" | "via-instance" | "not-covered";

export interface AddonCoverageLike {
  covered: boolean;
  healthy: boolean;
  instanceShared?: boolean;
  unprotected?: boolean;
  unsupported?: boolean;
}

export interface VolumeCoverageLike {
  scheduled: boolean;
  healthy: boolean;
  unprotected: boolean;
}

// The server marks a row unprotected both when a database has no schedule
// and when its schedule hasn't produced a first dump yet; `covered` tells
// the two apart.
export function addonBadge(row: AddonCoverageLike): CoverageBadge {
  if (row.healthy && row.unprotected) return row.covered ? "first-pending" : "unprotected";
  if (row.healthy && row.unsupported) return "unsupported";
  if (!row.covered) return row.instanceShared ? "via-instance" : "not-covered";
  return row.healthy ? "on-schedule" : "overdue";
}

export function volumeBadge(v: VolumeCoverageLike): CoverageBadge {
  if (!v.scheduled) return "unprotected";
  if (!v.healthy) return "overdue";
  return v.unprotected ? "first-pending" : "on-schedule";
}

// Server details lead with a machine tag ("UNPROTECTED: ...") meant for
// logs and the CLI; the page shows the sentence.
export function coverageDetail(detail: string | undefined): string | undefined {
  if (!detail) return undefined;
  const text = detail.replace(/^[A-Z][A-Z ]+:\s*/, "").trim();
  return text ? text.charAt(0).toUpperCase() + text.slice(1) : undefined;
}

// restoreTestDetail says how the last nightly restore test of an addon's
// backup went.
export function restoreTestDetail(t: { at: string; status: "passed" | "failed" | "error"; detail?: string } | undefined): string | undefined {
  if (!t) return undefined;
  if (t.status === "passed") return `Test restore passed ${relativeTime(t.at)}.`;
  const what = t.status === "failed" ? "Test restore failed" : "Test restore couldn't run";
  return `${what} ${relativeTime(t.at)}${t.detail ? `: ${t.detail}` : "."}`;
}
