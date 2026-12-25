"use client";

import { useEffect, useId, useMemo, useRef, useState } from "react";
import type { KeyboardEvent, PointerEvent } from "react";
import { cn } from "@/lib/utils";

// A small hand-rolled time-series chart (inline SVG, no chart lib):
// one series, hairline grid, y ticks on clean numbers, time ticks on
// clean intervals, hover/keyboard crosshair with a tooltip, optional
// threshold lines (limits) and event markers (deploys). A series with
// too few samples for a trend draws as dots (seriesShape). Several charts
// can share one crosshair through hoverT/onHoverT.

export type Point = [number, number | null]; // [epoch ms, value]

export interface ChartMarker {
  t: number;
  label: string;
  detail?: string;
}

export interface ChartThreshold {
  value: number;
  label: string;
}

export interface TimeSeriesChartProps {
  points: Point[];
  domain: [number, number];
  format: (v: number) => string;
  // Axis ticks, when a value's own text doesn't suit one.
  formatTick?: (v: number) => string;
  ariaLabel: string;
  height?: number;
  // Lines break across gaps wider than this (missing scrapes / no traffic).
  gapMs?: number;
  thresholds?: ChartThreshold[];
  markers?: ChartMarker[];
  // Minimum y-axis top so a flat-zero series doesn't fill the plot.
  minYMax?: number;
  hoverT?: number | null;
  onHoverT?: (t: number | null) => void;
  // Previous render held at reduced opacity while refetching.
  dim?: boolean;
  color?: string;
  // Shade under the line. Off for levels like latency, where the area
  // implies a quantity and its edges at every gap read as drops to zero.
  fill?: boolean;
  // Ticks land on round multiples of this unit (e.g. 1 MiB for bytes).
  tickUnit?: number;
  // Click / Enter on a time: the caller opens something scoped to it
  // (the metrics tab opens Logs around that moment).
  onPick?: (t: number) => void;
  pickHint?: string;
}

const M = { top: 10, right: 10, bottom: 22 };

// yAxisWidth sizes the left gutter to the widest tick label (12px text;
// unit letters like "mCPU" run ≈7.4px each) so "100 mCPU" never clips.
export function yAxisWidth(labels: string[]): number {
  const longest = labels.reduce((m, l) => Math.max(m, l.length), 0);
  return Math.min(96, Math.max(30, Math.ceil(longest * 7.4) + 12));
}

export function axisLabels(ticks: readonly number[], format: (v: number) => string): string[] {
  const all = ticks.map((v) => (v === 0 ? "0" : format(v)));
  return all.map((l, i) => (i > 0 && l === all[i - 1] ? "" : l));
}

export function TimeSeriesChart({
  points,
  domain,
  format,
  formatTick = format,
  ariaLabel,
  height = 128,
  gapMs,
  thresholds = [],
  markers = [],
  minYMax = 0,
  hoverT,
  onHoverT,
  dim,
  color = "var(--chart-1)",
  fill = true,
  tickUnit = 1,
  onPick,
  pickHint,
}: TimeSeriesChartProps) {
  const wrapRef = useRef<HTMLDivElement>(null);
  const [width, setWidth] = useState(0);
  const [localHover, setLocalHover] = useState<number | null>(null);
  // This chart (not a synced sibling) has the pointer or focus.
  const [owner, setOwner] = useState(false);
  const clipId = useId();

  useEffect(() => {
    const el = wrapRef.current;
    if (!el) return;
    const ro = new ResizeObserver((entries) => setWidth(Math.floor(entries[0].contentRect.width)));
    ro.observe(el);
    setWidth(Math.floor(el.getBoundingClientRect().width));
    return () => ro.disconnect();
  }, []);

  const [t0, t1] = domain;
  const plotH = height - M.top - M.bottom;
  const valid = useMemo(() => points.filter((p): p is [number, number] => p[1] !== null && Number.isFinite(p[1])), [points]);

  const yMax = useMemo(() => {
    let mx = minYMax;
    for (const p of valid) mx = Math.max(mx, p[1]);
    for (const th of thresholds) mx = Math.max(mx, th.value);
    // Headroom so a peak (or limit line) doesn't sit on the top edge.
    return mx > 0 ? mx * 1.08 : 1;
  }, [valid, thresholds, minYMax]);
  const yTicks = useMemo(() => niceTicks(yMax / tickUnit, 4).map((v) => v * tickUnit), [yMax, tickUnit]);
  const yTop = yTicks[yTicks.length - 1];
  // The baseline is plain 0, and a tick that rounds to the same text as the
  // one below it stays blank rather than repeating it.
  const yLabels = useMemo(() => axisLabels(yTicks, formatTick), [yTicks, formatTick]);
  const left = useMemo(() => yAxisWidth(yLabels), [yLabels]);
  const plotW = Math.max(0, width - left - M.right);

  const x = (t: number) => left + ((t - t0) / Math.max(1, t1 - t0)) * plotW;
  const y = (v: number) => M.top + plotH - (v / yTop) * plotH;

  const shape = useMemo(() => seriesShape(points, gapMs, [t0, t1]), [points, gapMs, t0, t1]);

  const xTicks = useMemo(() => timeTicks(t0, t1, Math.max(3, Math.floor(plotW / 80))), [t0, t1, plotW]);

  const activeT = hoverT !== undefined && onHoverT ? hoverT : localHover;
  const setHover = (t: number | null) => (onHoverT ? onHoverT(t) : setLocalHover(t));
  const nearest = useMemo(() => {
    if (activeT === null || valid.length === 0) return null;
    let best = valid[0];
    for (const p of valid) if (Math.abs(p[0] - activeT) < Math.abs(best[0] - activeT)) best = p;
    // Don't snap to a point far from the pointer (e.g. across a gap).
    const tol = gapMs ?? (t1 - t0) / 20;
    return Math.abs(best[0] - activeT) <= tol ? best : null;
  }, [activeT, valid, gapMs, t0, t1]);
  const nearMarker = useMemo(() => {
    if (activeT === null || plotW === 0) return null;
    const pxPerMs = plotW / Math.max(1, t1 - t0);
    return markers.find((m) => Math.abs(m.t - activeT) * pxPerMs <= 6) ?? null;
  }, [activeT, markers, plotW, t0, t1]);

  const onMove = (e: PointerEvent<SVGSVGElement>) => {
    const rect = e.currentTarget.getBoundingClientRect();
    const px = e.clientX - rect.left;
    if (px < left || px > left + plotW) return setHover(null);
    setOwner(true);
    setHover(t0 + ((px - left) / plotW) * (t1 - t0));
  };

  const onKey = (e: KeyboardEvent<SVGSVGElement>) => {
    if (valid.length === 0) return;
    if (e.key === "Escape") return setHover(null);
    if (e.key === "Enter" && onPick && nearest) {
      e.preventDefault();
      return onPick(nearest[0]);
    }
    if (e.key !== "ArrowLeft" && e.key !== "ArrowRight") return;
    e.preventDefault();
    const idx = nearest ? valid.indexOf(nearest) : e.key === "ArrowLeft" ? valid.length : -1;
    const next = valid[Math.min(valid.length - 1, Math.max(0, idx + (e.key === "ArrowRight" ? 1 : -1)))];
    setHover(next[0]);
  };

  const line = (seg: [number, number][]) => seg.map((p, i) => `${i ? "L" : "M"}${x(p[0]).toFixed(1)},${y(p[1]).toFixed(1)}`).join("");
  const area = (seg: [number, number][]) =>
    `${line(seg)}L${x(seg[seg.length - 1][0]).toFixed(1)},${y(0)}L${x(seg[0][0]).toFixed(1)},${y(0)}Z`;

  const hairT = nearest ? nearest[0] : activeT !== null && activeT >= t0 && activeT <= t1 ? activeT : null;
  // The pointer's own chart always explains itself, even over a gap;
  // synced siblings only show a readout when they have a value there.
  const showTip = nearest !== null || nearMarker !== null || (owner && hairT !== null);
  const tipLeft = nearest ? x(nearest[0]) : nearMarker ? x(nearMarker.t) : hairT !== null ? x(hairT) : null;

  return (
    <div ref={wrapRef} className={cn("relative w-full select-none transition-opacity", dim && "opacity-60")} style={{ height }}>
      {width > 0 && (
        <svg
          width={width}
          height={height}
          {...(valid.length === 0
            ? { role: "img" }
            : {
                role: "slider",
                tabIndex: 0,
                "aria-roledescription": "chart",
                "aria-orientation": "horizontal",
                "aria-valuemin": 0,
                "aria-valuemax": valid.length - 1,
                "aria-valuenow": nearest ? valid.indexOf(nearest) : valid.length - 1,
                "aria-valuetext": nearest
                  ? `${format(nearest[1])}, ${fmtFull(nearest[0])}${onPick && pickHint ? `, ${pickHint.replace(/^Click/, "press Enter")}` : ""}`
                  : `latest ${format(valid[valid.length - 1][1])}`,
              })}
          aria-label={ariaLabel}
          onPointerMove={onMove}
          onPointerLeave={() => {
            setOwner(false);
            setHover(null);
          }}
          onClick={(e) => {
            if (!onPick) return;
            const rect = e.currentTarget.getBoundingClientRect();
            const px = e.clientX - rect.left;
            if (px < left || px > left + plotW) return;
            onPick(nearest ? nearest[0] : t0 + ((px - left) / plotW) * (t1 - t0));
          }}
          onKeyDown={onKey}
          onFocus={() => setOwner(true)}
          onBlur={() => {
            setOwner(false);
            setHover(null);
          }}
          className={cn(
            "block touch-pan-y outline-none focus-visible:rounded focus-visible:ring-2 focus-visible:ring-[var(--ring)]/40",
            onPick && "cursor-pointer",
          )}
        >
          <defs>
            <clipPath id={clipId}>
              <rect x={left} y={M.top - 2} width={plotW} height={plotH + 4} />
            </clipPath>
          </defs>
          {/* grid + y labels */}
          {yTicks.map((v, i) => (
            <g key={v}>
              <line x1={left} x2={left + plotW} y1={y(v)} y2={y(v)} stroke="var(--border-subtle)" strokeWidth={1} shapeRendering="crispEdges" />
              <text x={left - 8} y={y(v)} dy="0.32em" textAnchor="end" className="fill-[var(--text-tertiary)] text-xs tabular-nums">
                {yLabels[i]}
              </text>
            </g>
          ))}
          {/* x labels */}
          {xTicks.map((t) => (
            <text key={t} x={x(t)} y={height - 6} textAnchor="middle" className="fill-[var(--text-tertiary)] text-xs tabular-nums">
              {fmtTick(t, t1 - t0)}
            </text>
          ))}
          <g clipPath={`url(#${clipId})`}>
            {seriesMarks(shape, fill).map((m, i) =>
              m.kind === "area" ? (
                <path key={`a${i}`} d={area(m.points)} fill={color} opacity={0.1} />
              ) : m.kind === "line" ? (
                <path key={`l${i}`} d={line(m.points)} fill="none" stroke={color} strokeWidth={2} strokeLinejoin="round" strokeLinecap="round" />
              ) : (
                <circle key={`d${i}`} cx={x(m.points[0][0])} cy={y(m.points[0][1])} r={2.5} fill={color} />
              ),
            )}
            {thresholds.map((th) => (
              <g key={th.label}>
                <line
                  x1={left}
                  x2={left + plotW}
                  y1={y(th.value)}
                  y2={y(th.value)}
                  stroke="var(--text-tertiary)"
                  strokeWidth={1}
                  strokeDasharray="4 3"
                  shapeRendering="crispEdges"
                />
              </g>
            ))}
            {markers
              .filter((m) => m.t >= t0 && m.t <= t1)
              .map((m) => (
                <g key={`${m.t}-${m.label}`}>
                  <line x1={x(m.t)} x2={x(m.t)} y1={M.top + 4} y2={M.top + plotH} stroke="var(--text-tertiary)" strokeWidth={1} strokeDasharray="3 3" shapeRendering="crispEdges" />
                  <path d={`M${x(m.t)},${M.top - 2} l5,5 l-5,5 l-5,-5 z`} fill="var(--text-primary)" stroke="var(--bg-secondary)" strokeWidth={1.5} />
                </g>
              ))}
            {/* Over the markers, with a halo: a deploy line may run through one. */}
            {thresholds.map((th) => (
              <text
                key={th.label}
                x={left + plotW - 4}
                y={y(th.value) - 4}
                textAnchor="end"
                stroke="var(--bg-secondary)"
                strokeWidth={4}
                strokeLinejoin="round"
                paintOrder="stroke"
                className="fill-[var(--text-secondary)] text-xs"
              >
                {th.label}
              </text>
            ))}
          </g>
          {hairT !== null && (
            <g pointerEvents="none">
              <line
                x1={x(hairT)}
                x2={x(hairT)}
                y1={M.top}
                y2={M.top + plotH}
                stroke="var(--text-secondary)"
                strokeWidth={1}
                opacity={nearest ? 1 : 0.5}
                shapeRendering="crispEdges"
              />
              {nearest && <circle cx={x(nearest[0])} cy={y(nearest[1])} r={4} fill={color} stroke="var(--bg-secondary)" strokeWidth={2} />}
            </g>
          )}
        </svg>
      )}
      {tipLeft !== null && showTip && (
        <div
          aria-hidden
          // A strip over the card's headline row, never on the plot: while
          // the pointer is on the chart, the headline reads the hovered point.
          className="pointer-events-none absolute inset-x-0 bottom-full z-10 mb-1.5 flex h-8 min-w-0 items-center gap-2 overflow-hidden whitespace-nowrap rounded-md border border-[var(--border-default)] bg-[var(--bg-elevated)] px-2 text-xs shadow-[var(--shadow-md)]"
        >
          {nearest ? (
            <>
              <span className="shrink-0 font-semibold tabular-nums text-[var(--text-primary)]">{format(nearest[1])}</span>
              <span className="shrink-0 tabular-nums text-[var(--text-tertiary)]">{fmtFull(nearest[0])}</span>
            </>
          ) : (
            hairT !== null && (
              <>
                {!nearMarker && <span className="shrink-0 text-[var(--text-secondary)]">No data</span>}
                <span className="shrink-0 tabular-nums text-[var(--text-tertiary)]">{fmtFull(nearMarker ? nearMarker.t : hairT)}</span>
              </>
            )
          )}
          {nearMarker && (
            <span className="min-w-0 truncate text-[var(--text-secondary)]" title={nearMarker.detail}>
              <span className="font-medium text-[var(--text-primary)]">◆ {nearMarker.label}</span>
              {nearMarker.detail && <> {nearMarker.detail}</>}
            </span>
          )}
          {onPick && pickHint && owner && !nearMarker && (
            <span className="ml-auto min-w-0 truncate text-[var(--text-tertiary)]">{pickHint}</span>
          )}
        </div>
      )}
    </div>
  );
}

// A run shorter than this draws as a sliver (a two-point line with its
// area under it reads as a spike to zero), so it doesn't count as "line".
export const DENSE_RUN = 3;

export interface SeriesShape {
  // Runs of finite points; a null value or a gap wider than gapMs
  // between neighbours ends a run, so missing data is never drawn as 0.
  segments: [number, number][][];
  samples: number;
  // Too few samples, most of them isolated, or covering under half the
  // window (a few short plateaus look like bars): draw dots, not a line.
  sparse: boolean;
}

export function seriesShape(points: Point[], gapMs?: number, domain?: [number, number]): SeriesShape {
  const segments: [number, number][][] = [];
  let cur: [number, number][] = [];
  let prevT: number | null = null;
  for (const [t, v] of points) {
    const ok = v !== null && Number.isFinite(v);
    if (!ok || (gapMs && prevT !== null && t - prevT > gapMs)) {
      if (cur.length) segments.push(cur);
      cur = [];
    }
    if (ok) {
      cur.push([t, v]);
      prevT = t;
    } else prevT = null;
  }
  if (cur.length) segments.push(cur);
  const samples = segments.reduce((n, s) => n + s.length, 0);
  const inRuns = segments.reduce((n, s) => n + (s.length >= DENSE_RUN ? s.length : 0), 0);
  let sparse = samples > 0 && (samples < 4 || inRuns / samples < 0.6);
  if (!sparse && domain && domain[1] > domain[0]) {
    // Each sample stands for one sampling interval (the median spacing).
    const diffs = segments.flatMap((seg) => seg.slice(1).map((p, i) => p[0] - seg[i][0])).sort((a, b) => a - b);
    const interval = diffs[Math.floor(diffs.length / 2)] ?? 0;
    sparse = (samples * interval) / (domain[1] - domain[0]) < 0.5;
  }
  return { segments, samples, sparse };
}

export interface SeriesMark {
  kind: "area" | "line" | "dot";
  points: [number, number][];
}

// seriesMarks: what to draw for a series, in paint order. Each run is a
// line, broken where data is missing; nothing is ever drawn down to the
// baseline except the light area under a dense run, so a level (memory,
// latency) never shows a missing sample as a drop to zero. A sparse
// series also marks every sample with a dot so a short run still reads
// as measurements.
export function seriesMarks(shape: SeriesShape, fill: boolean): SeriesMark[] {
  const areas: SeriesMark[] = [];
  const lines: SeriesMark[] = [];
  const dots: SeriesMark[] = [];
  for (const seg of shape.segments) {
    if (fill && !shape.sparse && seg.length >= DENSE_RUN) areas.push({ kind: "area", points: seg });
    if (seg.length > 1) lines.push({ kind: "line", points: seg });
    if (seg.length === 1 || shape.sparse) for (const p of seg) dots.push({ kind: "dot", points: [p] });
  }
  return [...areas, ...lines, ...dots];
}

// niceTicks returns 0..top on a 1/2/2.5/5×10^n step, about `count` ticks.
export function niceTicks(max: number, count: number): number[] {
  if (!(max > 0)) return [0, 1];
  const raw = max / count;
  const mag = Math.pow(10, Math.floor(Math.log10(raw)));
  const step = [1, 2, 5, 10].map((m) => m * mag).find((s) => s >= raw) ?? 10 * mag;
  const out: number[] = [];
  for (let v = 0; v < max + step * 0.999; v += step) out.push(Number(v.toPrecision(12)));
  if (out.length < 2) out.push(step);
  return out;
}

const MIN = 60_000;
const HOUR = 60 * MIN;
const DAY = 24 * HOUR;
const STEPS = [MIN, 2 * MIN, 5 * MIN, 10 * MIN, 15 * MIN, 30 * MIN, HOUR, 2 * HOUR, 3 * HOUR, 6 * HOUR, 12 * HOUR, DAY, 2 * DAY, 7 * DAY];

// timeTicks picks a clean interval and aligns ticks to it in local time.
export function timeTicks(t0: number, t1: number, maxTicks: number): number[] {
  const span = t1 - t0;
  if (span <= 0) return [];
  const step = STEPS.find((s) => span / s <= maxTicks) ?? 7 * DAY;
  const out: number[] = [];
  if (step < HOUR) {
    const tz = new Date(t0).getTimezoneOffset() * MIN;
    for (let t = Math.ceil((t0 - tz) / step) * step + tz; t <= t1; t += step) out.push(t);
    return out;
  }
  // Hours and days step by the wall clock: a day of a clock change isn't 24h.
  const days = Math.max(1, step / DAY);
  const day = new Date(t0);
  const epochDay = Date.UTC(day.getFullYear(), day.getMonth(), day.getDate()) / DAY;
  day.setHours(0, 0, 0, 0);
  day.setDate(day.getDate() - (epochDay % days));
  for (; day.getTime() <= t1; day.setDate(day.getDate() + days)) {
    for (let h = 0; h < 24; h += step / HOUR) {
      const t = new Date(day.getFullYear(), day.getMonth(), day.getDate(), h).getTime();
      if (t >= t0 && t <= t1 && t > (out.at(-1) ?? -Infinity)) out.push(t);
    }
  }
  return out;
}

const MONTHS = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];
function pad(n: number) {
  return String(n).padStart(2, "0");
}
function fmtTick(t: number, span: number): string {
  const d = new Date(t);
  if (span > 2 * DAY) return `${MONTHS[d.getMonth()]} ${d.getDate()}`;
  if (d.getHours() === 0 && d.getMinutes() === 0 && span > 12 * HOUR) return `${MONTHS[d.getMonth()]} ${d.getDate()}`;
  return `${pad(d.getHours())}:${pad(d.getMinutes())}`;
}
export function fmtFull(t: number): string {
  const d = new Date(t);
  return `${MONTHS[d.getMonth()]} ${d.getDate()}, ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`;
}
