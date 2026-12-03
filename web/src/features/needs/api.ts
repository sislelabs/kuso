import { api } from "@/lib/api-client";

// Mirrors server-go/internal/needs.
export type NeedSeverity = "critical" | "high" | "medium" | "low";

export type PlaybookId =
  | "restart"
  | "wake"
  | "rollback"
  | "revert-config"
  | "add-missing-var"
  | "reissue-cert"
  | "grow-disk"
  | "rerun-backup";

// fixPermission is the project permission a playbook's API calls need.
// Deploying and restarting stay open to editors on production; changing
// its config, its addons or their backups takes an admin there
// (auth/production.go), which useCanOnProject applies.
export function fixPermission(playbook: PlaybookId): string {
  switch (playbook) {
    case "revert-config":
    case "add-missing-var":
      return "services:write";
    case "grow-disk":
    case "rerun-backup":
      return "addons:write";
    default:
      return "services:deploy";
  }
}

export interface FixTarget {
  project: string;
  target: string;
  env?: string;
  host?: string;
  key?: string;
  size?: string;
}

export interface NeedFix {
  label: string;
  playbook?: PlaybookId;
  target?: FixTarget;
  safe?: boolean;
  cli?: string;
  mcp?: string;
  link?: string;
  note?: string;
}

export interface NeedItem {
  id: string;
  kind: string;
  severity: NeedSeverity;
  project?: string;
  service?: string;
  env?: string;
  addon?: string;
  node?: string;
  title: string;
  cause?: string;
  impact?: string;
  since?: string;
  fixes: NeedFix[];
  hidden?: { until?: string };
}

export interface NeedsView {
  items: NeedItem[];
  hidden: number;
  total: number;
  partial?: string[];
}

export async function getNeeds({ project, all }: { project?: string; all?: boolean }): Promise<NeedsView> {
  const q = new URLSearchParams();
  if (project) q.set("project", project);
  if (all) q.set("all", "true");
  const s = q.toString();
  return api<NeedsView>(`/api/needs${s ? `?${s}` : ""}`);
}

// dismissNeed hides an item until it starts over, or snoozes it for `for`
// ("1h", "1d", "7d").
export async function dismissNeed({ id, for: forDuration }: { id: string; for?: string }): Promise<void> {
  await api(`/api/needs/${encodeURIComponent(id)}/dismiss`, { method: "POST", body: forDuration ? { for: forDuration } : {} });
}

export async function restoreNeed(id: string): Promise<void> {
  await api(`/api/needs/${encodeURIComponent(id)}/dismiss`, { method: "DELETE" });
}

export interface FixRequest {
  playbook: PlaybookId;
  target: FixTarget;
  value?: string;
  dryRun: boolean;
  planId?: string;
}

export interface FixResult {
  playbook: PlaybookId;
  title: string;
  what: string;
  safe: boolean;
  dryRun: boolean;
  plan: string;
  planId: string;
  call: { method: string; path: string };
  status?: number;
  cli: string;
  mcp: string;
}

export async function runFix({ playbook, target, value, dryRun, planId }: FixRequest): Promise<FixResult> {
  const { project, ...rest } = target;
  return api<FixResult>(`/api/projects/${encodeURIComponent(project)}/fixes/${encodeURIComponent(playbook)}`, {
    method: "POST",
    body: { ...rest, value, dryRun, planId },
  });
}

// Mirrors server-go/internal/cost.Estimate.
export interface CostEstimate {
  cpuMilli: number;
  memBytes: number;
  diskBytes: number;
  monthly?: number;
  currency?: string;
  text: string;
}

export interface CostRates {
  cpuPerMonth: number;
  memGBPerMonth: number;
  diskGBPerMonth: number;
  currency: string;
}

export interface ProjectCost {
  project: string;
  rates: CostRates;
  priced: boolean;
  total: CostEstimate;
  services: Array<CostEstimate & { service: string; envs: Array<CostEstimate & { env: string }> }>;
  addons: Array<CostEstimate & { addon: string }>;
  note: string;
}

export interface FleetCost {
  rates: CostRates;
  priced: boolean;
  projects: Array<CostEstimate & { project: string }>;
  note: string;
}

export async function getProjectCost(project: string): Promise<ProjectCost> {
  return api<ProjectCost>(`/api/projects/${encodeURIComponent(project)}/cost`);
}

export async function getFleetCost(): Promise<FleetCost> {
  return api<FleetCost>("/api/cost");
}

export interface ForecastResult {
  used: number;
  capacity: number;
  perDay: number;
  fullAt?: string;
  days: number;
  enough: boolean;
}

export interface Capacity {
  volumes: Array<ForecastResult & { namespace: string; pvc: string; project?: string; addon?: string; text: string }>;
  nodes: Array<{ node: string; disk: ForecastResult; memory: ForecastResult }>;
  note: string;
}

export async function getCapacity(project?: string): Promise<Capacity> {
  return api<Capacity>(`/api/capacity${project ? `?project=${encodeURIComponent(project)}` : ""}`);
}

// forecastText says when a forecast fills, or why it can't say.
export function forecastText(r: ForecastResult): string {
  if (!r.enough) return "Not enough readings yet to forecast.";
  if (!r.fullAt) return "Not filling up.";
  if (r.days <= 0) return "Full within a day at this rate.";
  return `Full in ~${r.days} day${r.days === 1 ? "" : "s"} at this rate.`;
}
