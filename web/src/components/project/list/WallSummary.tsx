"use client";

import Link from "next/link";
import { ArrowRight, ChartLine, SlidersHorizontal } from "lucide-react";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover";
import { formatCpuOf, relativeTime } from "@/lib/format";
import { TONE_CLASSES } from "@/lib/status";
import { cn } from "@/lib/utils";
import type { ProjectsPulse } from "@/features/projects";
import { latestFleetDeploy, type AttentionItem } from "./fleetModel";
import { formatBytes } from "./projectCardModel";
import { DEFAULT_PANELS, PANELS, prodVerdict, type FleetBackups, type FleetRead, type FleetUptime, type FleetVulns, type PanelKey } from "./fleetPanels";

const inlineLink =
  "rounded-sm text-[var(--text-primary)] underline decoration-[var(--border-strong)] underline-offset-[3px] outline-none hover:decoration-[var(--text-primary)] focus-visible:ring-2 focus-visible:ring-[var(--ring)]";

const MAX_PROBLEMS = 4;

type Point = readonly [number, number];

// Sparkline is a filled area for a small series; the path scales to
// whatever width the cell gives it.
function Sparkline({ points, className }: { points: ReadonlyArray<Point>; className?: string }) {
  if (points.length < 2) return null;
  const W = 120;
  const H = 28;
  const t0 = points[0][0];
  const span = points[points.length - 1][0] - t0 || 1;
  const max = Math.max(...points.map((p) => p[1])) || 1;
  const d = points
    .map(([t, v], i) => `${i ? "L" : "M"}${(((t - t0) / span) * W).toFixed(1)},${(H - (v / max) * (H - 3)).toFixed(1)}`)
    .join("");
  return (
    <svg aria-hidden viewBox={`0 0 ${W} ${H}`} preserveAspectRatio="none" className={className}>
      <path d={`${d}L${W},${H}L0,${H}Z`} className="fill-[var(--accent)] opacity-15" />
      <path d={d} className="fill-none stroke-[var(--accent)]" strokeWidth={1.4} vectorEffect="non-scaling-stroke" />
    </svg>
  );
}

// DeployTicks marks each deploy on a 24h line.
function DeployTicks({ times, since, className }: { times: ReadonlyArray<number>; since: number; className?: string }) {
  const W = 300;
  const H = 28;
  const span = 24 * 3600 * 1000;
  return (
    <svg aria-hidden viewBox={`0 0 ${W} ${H}`} preserveAspectRatio="none" className={className}>
      <line x1={0} x2={W} y1={H - 6} y2={H - 6} className="stroke-[var(--border-subtle)]" vectorEffect="non-scaling-stroke" />
      {times.map((t, i) => (
        <rect
          key={`${t}-${i}`}
          x={Math.min(W - 3, Math.max(0, ((t - since) / span) * W - 1.5))}
          y={6}
          width={3}
          height={H - 12}
          rx={1.5}
          className="fill-[var(--accent)]"
        />
      ))}
    </svg>
  );
}

// Cells wrap and grow to fill each row. Every cell draws its right and
// bottom edge; the row box overhangs its frame by 1px so the outer edges
// are clipped.
const cell = "flex min-w-0 flex-[1_1_9.5rem] items-center gap-3 border-b border-r sm:flex-[1_1_13rem] border-[var(--border-subtle)] px-4 py-3 sm:px-5";
// Cells that open Insights on their metric.
const cellLink =
  "outline-none transition-colors hover:bg-[var(--bg-tertiary)] focus-visible:bg-[var(--bg-tertiary)] focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-[var(--ring)]";
const big = "whitespace-nowrap font-display text-[17px] font-semibold leading-tight text-[var(--text-primary)] [font-stretch:108%] tabular-nums";
const unit = "ml-1 font-sans text-[13px] font-medium text-[var(--text-secondary)] [font-stretch:100%]";
const of = "ml-1 font-sans text-[13px] font-medium text-[var(--text-tertiary)] [font-stretch:100%]";
const small = "text-xs text-[var(--text-tertiary)] [overflow-wrap:anywhere]";

const note = "text-xs text-[var(--warning)]";

// The last refresh failed: the figure above is missing or from before it.
function StaleNote({ missing = false }: { missing?: boolean }) {
  return <div className={note}>{missing ? "couldn't be read" : "last refresh failed"}</div>;
}

function compact(n: number): string {
  if (n >= 10_000) return `${Math.round(n / 1000)}k`;
  if (n >= 1000) return `${(n / 1000).toFixed(1)}k`;
  return String(Math.round(n));
}

function PendingCell({ label }: { label: string }) {
  return (
    <div className={cell}>
      <div className="min-w-0">
        <div className={big}>—</div>
        <div className={small}>{label}</div>
      </div>
    </div>
  );
}

export interface FleetStripCapacity {
  label: string;
  memUsed: number;
  memTotal?: number;
  cpuUsedMilli: number;
  cpuTotalMilli?: number;
}

// FleetStrip is the home page's one-row summary: what runs, the last
// day's traffic, errors, capacity in use and deploys, each with a small
// picture where there is a series to draw.
export function FleetStrip({
  panels,
  onPanels,
  isAdmin,
  live,
  rest,
  errors,
  errorsFailed,
  errorsStale,
  topErrorProject,
  pulse,
  loading,
  capacity,
  fallbackLastDeploy,
  vulns,
  uptime: uptimeRead,
  backups,
}: {
  panels: readonly PanelKey[];
  onPanels: (next: PanelKey[]) => void;
  isAdmin: boolean;
  live: number;
  // The projects that aren't live, by status.
  rest: string;
  errors: number | undefined;
  errorsFailed: readonly string[];
  errorsStale: boolean;
  topErrorProject: { name: string; count: number } | undefined;
  pulse: ProjectsPulse | undefined;
  // Reads that can add a cell are still running: hold their places so the
  // strip doesn't re-wrap and push the grid down when they land.
  loading: boolean;
  capacity: FleetStripCapacity | undefined;
  fallbackLastDeploy: { name: string; at: string } | undefined;
  vulns: FleetRead<FleetVulns>;
  uptime: FleetRead<FleetUptime>;
  backups: FleetBackups | undefined;
}) {
  const uptime = uptimeRead.data;
  const errorsPartial = errorsStale || errorsFailed.length > 0;
  const requests = pulse?.requestsAvailable ? pulse.requests : undefined;
  const requestTotal = requests ? requests.reduce((n, [, v]) => n + v, 0) * ((pulse?.stepSeconds ?? 600) / 60) : undefined;
  const deploys = pulse?.deploys ?? [];
  const last = latestFleetDeploy(pulse, fallbackLastDeploy);
  const since = pulse ? Date.parse(pulse.since) : Date.now() - 24 * 3600 * 1000;
  // The server answers from its last sweep; say so once that isn't recent.
  const backupsAge =
    backups?.checkedAt && Date.now() - Date.parse(backups.checkedAt) > 3 * 60_000 ? relativeTime(backups.checkedAt) : undefined;
  const show = (k: PanelKey) => panels.includes(k) && (k !== "backups" || isAdmin);

  return (
    <div className="mb-8 flex overflow-hidden rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-secondary)]">
      <div className="-mb-px -mr-px flex min-w-0 flex-1 flex-wrap">
      {show("running") && (
        <div className={cell}>
          <span
            aria-hidden
            className={cn(
              "size-2 shrink-0 rounded-full",
              live > 0 ? "bg-[var(--success)] shadow-[0_0_0_4px_var(--success-subtle)]" : "bg-[var(--text-tertiary)]",
            )}
          />
          <div className="min-w-0">
            <div className={big}>
              {live}
              <span className={unit}>{live === 1 ? "project live" : "projects live"}</span>
            </div>
            {rest && <div className={small}>{rest}</div>}
          </div>
        </div>
      )}

      {show("requests") && loading && !pulse && <PendingCell label="requests, last 24h" />}
      {show("requests") && requests && requestTotal !== undefined && (
        <Link href="/insights?v=compare&m=requests" className={cn(cell, cellLink)}>
          <div className="min-w-0">
            <div className={big}>
              {compact(requestTotal)}
              <span className={unit}>{Math.round(requestTotal) === 1 ? "request" : "requests"}</span>
            </div>
            <div className={small}>last 24h</div>
          </div>
          <Sparkline points={requests} className="hidden h-7 w-24 shrink-0 sm:block" />
        </Link>
      )}

      {show("errors") && (
        <div className={cell}>
          <div className="min-w-0">
            <div
              className={cn(
                big,
                errors === 0 && !errorsPartial && "text-[var(--success)]",
                errors !== undefined && errors > 0 && "text-[var(--danger)]",
              )}
            >
              {errors === undefined ? "—" : errors.toLocaleString()}
              <span className={unit}>{errors === 1 ? "error" : "errors"}</span>
            </div>
            <div className={small}>
              {errors && topErrorProject ? (
                <>
                  last 24h, {topErrorProject.count === errors ? "all" : "most"} from{" "}
                  <Link href={`/projects/${topErrorProject.name}`} className={inlineLink}>
                    {topErrorProject.name}
                  </Link>
                </>
              ) : (
                "last 24h"
              )}
            </div>
            {errorsFailed.length > 0 ? (
              <div className={note} title={errorsFailed.join(", ")}>
                {errorsFailed.length} {errorsFailed.length === 1 ? "project" : "projects"} not counted
              </div>
            ) : (
              errorsStale && <StaleNote />
            )}
          </div>
        </div>
      )}

      {show("cves") && <CvesCell vulns={vulns} />}

      {show("uptime") && (
        <div className={cell}>
          <span
            aria-hidden
            className={cn(
              "size-2 shrink-0 rounded-full",
              !uptime || !uptime.enabled || uptime.checked === 0
                ? "bg-[var(--text-tertiary)]"
                : uptime.bad.length > 0
                  ? "bg-[var(--danger)]"
                  : uptimeRead.failed
                    ? "bg-[var(--text-tertiary)]"
                    : "bg-[var(--success)]",
            )}
          />
          <div className="min-w-0">
            <div className={big}>
              {uptime && uptime.enabled && uptime.checked > 0 ? (
                <>
                  {uptime.up}
                  <span className={of}>/ {uptime.checked}</span>
                  <span className={unit}>up</span>
                </>
              ) : (
                "—"
              )}
            </div>
            <div className={small}>
              {!uptime ? (
                "uptime checks"
              ) : !uptime.enabled ? (
                "uptime checks are off"
              ) : uptime.checked === 0 ? (
                "no uptime checks yet"
              ) : uptime.bad.length > 0 ? (
                <>
                  down:{" "}
                  <Link href={`/projects/${encodeURIComponent(uptime.bad[0].project)}?service=${encodeURIComponent(uptime.bad[0].service)}`} className={inlineLink}>
                    {uptime.bad[0].project === uptime.bad[0].service ? uptime.bad[0].project : `${uptime.bad[0].project} / ${uptime.bad[0].service}`}
                  </Link>
                  {uptime.bad.length > 1 ? ` +${uptime.bad.length - 1}` : ""}
                </>
              ) : (
                "every check passing"
              )}
            </div>
            {uptimeRead.failed && <StaleNote missing={!uptime} />}
          </div>
        </div>
      )}

      {show("backups") && (
        <Link href="/settings/backups#addon-backups" className={cn(cell, cellLink)}>
          <div className="min-w-0">
            <div className={cn(big, backups && (backups.failing > 0 || backups.volumesFailing > 0 || !backups.controlPlaneHealthy) && "text-[var(--danger)]")}>
              {backups ? (
                <>
                  {backups.covered - backups.failing}
                  <span className={of}>/ {backups.total}</span>
                  <span className={unit}>backed up</span>
                </>
              ) : (
                "—"
              )}
            </div>
            <div className={small}>
              {!backups
                ? "addon backups"
                : !backups.controlPlaneHealthy
                  ? "control-plane backup failing"
                  : backups.failing > 0
                    ? `addons backed up, ${backups.failing} failing`
                    : backups.volumesFailing > 0
                      ? `${backups.volumesFailing} volume ${backups.volumesFailing === 1 ? "backup" : "backups"} failing`
                    : backups.uncovered > 0
                      ? `addons backed up, ${backups.uncovered} unscheduled`
                      : "addons backed up"}
            </div>
            {backups?.partial ? (
              <div className={note} title="Some addons could not be checked, so this count is a lower bound.">
                partly checked
              </div>
            ) : (
              backupsAge && <div className={note}>checked {backupsAge}</div>
            )}
          </div>
        </Link>
      )}

      {show("capacity") && loading && !capacity && <PendingCell label="memory in use" />}
      {show("capacity") && capacity && capacity.memUsed > 0 && (
        <Link href="/insights?v=compare&m=memory" className={cn(cell, cellLink)}>
          <div className="min-w-0">
            <div className={big}>
              {formatBytes(capacity.memUsed)}
              {capacity.memTotal ? <span className={of}>/ {formatBytes(capacity.memTotal)}</span> : null}
            </div>
            <div className={small}>
              {capacity.label}, CPU {formatCpuOf(capacity.cpuUsedMilli, capacity.cpuTotalMilli ?? 0)}
            </div>
          </div>
        </Link>
      )}

      {show("deploys") && (
        <div className={cn(cell, "flex-[2_1_19rem] sm:flex-[2_1_26rem]")}>
          <div className="min-w-0 shrink-0">
            <div className={big}>
              {pulse ? deploys.length : last ? relativeTime(last.at) : "—"}
              {pulse && <span className={unit}>{deploys.length === 1 ? "deploy" : "deploys"}</span>}
            </div>
            <div className={small}>
              {pulse ? "last 24h" : "since the last deploy"}
              {last && (
                <>
                  {" "}
                  · {pulse ? "latest " : ""}
                  <Link href={`/projects/${last.name}`} className={inlineLink}>
                    {last.name}
                  </Link>
                  {pulse ? ` ${relativeTime(last.at)}` : ""}
                </>
              )}
            </div>
          </div>
          {deploys.length > 0 && (
            <DeployTicks
              times={deploys.map((d) => Date.parse(d.at))}
              since={since}
              className="hidden h-7 min-w-16 flex-1 sm:block"
            />
          )}
        </div>
      )}

      {show("insights") && (
        <Link href="/insights" className={cn(cell, cellLink, "text-[var(--text-primary)]")}>
          <ChartLine className="size-4 shrink-0 text-[var(--accent)]" aria-hidden />
          <div className="min-w-0">
            <div className="text-[13px] font-medium">Insights</div>
            <div className={small}>cluster overview</div>
          </div>
          <ArrowRight className="ml-auto size-3.5 shrink-0 text-[var(--text-tertiary)]" aria-hidden />
        </Link>
      )}

      </div>
      <PanelPicker panels={panels} onPanels={onPanels} isAdmin={isAdmin} />
    </div>
  );
}

// CVE totals for production, with staging and addons as a second line.
// The cell opens the worst production image's vulnerabilities.
function CvesCell({ vulns: read }: { vulns: FleetRead<FleetVulns> }) {
  const vulns = read.data;
  const prod = vulns?.production;
  const verdict = prod ? prodVerdict(prod) : undefined;
  const showCritical = !prod || prod.critical > 0;
  const n = !prod || verdict === "unscanned" ? undefined : showCritical ? prod.critical : prod.high;
  const clean = verdict === "clean";
  const otherN = vulns ? vulns.other.critical : 0;
  const unitText =
    verdict === "unscanned" ? "production not scanned" : clean ? "CVEs in production" : showCritical ? "critical in production" : "high in production";
  const sub = !vulns
    ? "CVEs in running images"
    : verdict === "unscanned"
      ? vulns.mode === "off"
        ? "Scanning is off"
        : "No production image scanned yet"
      : verdict === "partial"
        ? `${prod!.unscanned} of ${prod!.images + prod!.unscanned} images not scanned yet`
        : otherN > 0
          ? `+${otherN} in staging & addons`
          : clean
            ? `none critical or high in ${prod!.images} ${prod!.images === 1 ? "image" : "images"}`
            : "none in staging & addons";
  const body = (
    <div className="min-w-0">
      <div className={cn(big, "max-sm:whitespace-normal", prod && prod.critical > 0 && "text-[var(--danger)]", clean && !read.failed && "text-[var(--success)]")}>
        {n === undefined ? "—" : n}
        <span className={unit}>{unitText}</span>
      </div>
      <div className={small}>{sub}</div>
      {read.failed && <StaleNote missing={!vulns} />}
    </div>
  );
  if (!vulns?.worst) return <div className={cell}>{body}</div>;
  return (
    <Link
      href={vulns.worst.href}
      title={`Worst: ${vulns.worst.label} (${vulns.worst.critical} critical, ${vulns.worst.high} high)`}
      className={cn(cell, cellLink)}
    >
      {body}
    </Link>
  );
}

function PanelPicker({ panels, onPanels, isAdmin }: { panels: readonly PanelKey[]; onPanels: (next: PanelKey[]) => void; isAdmin: boolean }) {
  const options = PANELS.filter((p) => !p.adminOnly || isAdmin);
  return (
    <Popover>
      <PopoverTrigger
        aria-label="Choose panels"
        title="Choose panels"
        className="flex w-11 shrink-0 items-center justify-center border-l border-[var(--border-subtle)] text-[var(--text-tertiary)] outline-none transition-colors hover:bg-[var(--bg-tertiary)] hover:text-[var(--text-primary)] focus-visible:bg-[var(--bg-tertiary)] focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-[var(--ring)] data-[popup-open]:bg-[var(--bg-tertiary)] data-[popup-open]:text-[var(--text-primary)]"
      >
        <SlidersHorizontal className="size-4" aria-hidden />
      </PopoverTrigger>
      <PopoverContent align="end" className="w-72 p-0">
        <div className="flex items-center justify-between border-b border-[var(--border-subtle)] px-3 py-2">
          <p className="text-sm font-semibold tracking-tight">Panels</p>
          <button
            type="button"
            onClick={() => onPanels([...DEFAULT_PANELS])}
            className="inline-flex h-7 items-center rounded-md px-2 text-xs text-[var(--link)] outline-none hover:bg-[var(--bg-tertiary)] focus-visible:ring-2 focus-visible:ring-[var(--ring)]"
          >
            Reset
          </button>
        </div>
        <ul className="p-1">
          {options.map((p) => {
            const on = panels.includes(p.key);
            return (
              <li key={p.key}>
                <label className="flex cursor-pointer items-start gap-2.5 rounded-md px-2 py-1.5 hover:bg-[var(--bg-tertiary)] has-[:focus-visible]:ring-2 has-[:focus-visible]:ring-[var(--ring)]">
                  <input
                    type="checkbox"
                    checked={on}
                    onChange={() => onPanels(on ? panels.filter((k) => k !== p.key) : [...panels, p.key])}
                    className="mt-0.5 accent-[var(--accent)]"
                  />
                  <span className="min-w-0">
                    <span className="block text-[13px] text-[var(--text-primary)]">{p.label}</span>
                    <span className="block text-xs text-[var(--text-tertiary)]">{p.hint}</span>
                  </span>
                </label>
              </li>
            );
          })}
        </ul>
      </PopoverContent>
    </Popover>
  );
}

// Only shown when something is broken or rolling out, as redline notes on
// the drawing: each line opens that service. Work in progress gets its own
// box, so a deploy never reads as a failure.
export function ProblemList({ items }: { items: ReadonlyArray<AttentionItem> }) {
  const builds = items.filter((a) => a.kind === "build");
  const broken = items.filter((a) => a.kind !== "build" && (a.tone === "danger" || a.tone === "warning"));
  const moving = items.filter((a) => a.tone !== "danger" && a.tone !== "warning");
  return (
    <>
      <ProblemBox items={broken} label="Services, addons and domains that need attention" className="border-[var(--danger)]/35 bg-[var(--danger-subtle)]" />
      <ProblemBox items={builds} label="Failed builds" more="more" className="border-[var(--warning)]/35 bg-[var(--warning-subtle)]" />
      <ProblemBox items={moving} label="Deploys in progress" className="border-[var(--building)]/35 bg-[var(--building-subtle)]" />
    </>
  );
}

function ProblemBox({ items, label, className, more = "more, marked on the sheets below" }: { items: ReadonlyArray<AttentionItem>; label: string; className: string; more?: string }) {
  if (items.length === 0) return null;
  const shown = items.slice(0, MAX_PROBLEMS);
  return (
    <div className={cn("mb-4 overflow-hidden rounded-lg border last:mb-8", className)}>
      <ul className="divide-y divide-[var(--border-subtle)]" aria-label={label}>
        {shown.map((a) => {
          return (
            <li key={`${a.project}/${a.kind}/${a.name}`}>
              <Link
                href={a.href}
                className="flex min-w-0 items-center gap-x-3 gap-y-0.5 bg-[var(--bg-elevated)]/70 px-4 py-2.5 text-[13px] max-sm:flex-wrap outline-none hover:bg-[var(--bg-elevated)] focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-[var(--ring)]"
              >
                <span aria-hidden className={cn("size-2 shrink-0 rounded-full", TONE_CLASSES[a.tone].dot, a.pulse && "motion-safe:animate-pulse")} />
                <span data-identity className="min-w-0 font-medium text-[var(--text-primary)] [overflow-wrap:anywhere] sm:shrink-0">
                  {a.project}
                  <span className="px-1 text-[var(--text-tertiary)]">/</span>
                  {a.name}
                </span>
                <span className={cn("shrink-0 font-medium", TONE_CLASSES[a.tone].text)}>{a.label}</span>
                {a.detail && <span className="min-w-0 text-[var(--text-secondary)] max-sm:order-last max-sm:basis-full max-sm:pl-5 sm:truncate" title={a.detail}>{a.detail}</span>}
                <span aria-hidden className="ml-auto shrink-0 text-xs text-[var(--text-tertiary)]">
                  Open
                </span>
              </Link>
            </li>
          );
        })}
      </ul>
      {items.length > shown.length && (
        <p className="border-t border-[var(--border-subtle)] px-4 py-2 text-xs text-[var(--text-secondary)]">
          {items.length - shown.length} {more}
        </p>
      )}
    </div>
  );
}
