"use client";

import { NeverStartedState, useFirstRun } from "./firstRunContext";
import { hasPublicIngress } from "./stopCopy";
import { useEffect, useMemo, useState } from "react";
import type { ReactNode } from "react";
import { AlertTriangle, Info } from "lucide-react";
import type { KusoEnvironment } from "@/types/projects";
import { QueryErrorState } from "@/components/shared/QueryErrorState";
import { TimeSeriesChart, seriesShape } from "@/components/shared/s3-TimeSeriesChart";
import type { ChartMarker, ChartThreshold, Point, SeriesShape } from "@/components/shared/s3-TimeSeriesChart";
import { Callout } from "@/components/ui/callout";
import { TimeRangePicker } from "@/components/shared/TimeRangePicker";
import { openLogsAt } from "@/components/logs/logViewStore";
import { timeRangeMs, timeRangeSpan } from "@/lib/time-range";
import { MEMORY_WARN_RATIO, memoryPressure, parseMemoryQuantity, useBuilds, useService } from "@/features/services";
import { envRevisionName, useRevisions } from "@/features/revisions";
import { lastDeployedAt } from "@/features/projects/facts";
import { formatAbsoluteTime } from "@/lib/format-time";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover";
import {
  deployMarkers,
  fmtRequestCount,
  mergeSamples,
  parseCpuQuantity,
  requestScale,
  stepToMs,
  USAGE_HISTORY_MIN_VERSION,
  useEnvPodMetrics,
  useEnvTimeseries,
  useServiceUsageHistory,
} from "@/features/service-metrics";
import type { ResourceSample, TimeseriesResponse } from "@/features/service-metrics";
import { approx, formatCpu, plural } from "@/lib/format";
import { envGroupName } from "@/lib/env-group";
import { unavailableNotice } from "@/features/system-version";
import { cn } from "@/lib/utils";

const RANGES = ["1h", "6h", "24h", "7d", "30d"] as const;

interface Props {
  project: string;
  service: string;
  // The env CR the overlay's env-switcher resolved; undefined while envs
  // load or before the first deploy (queries stay disabled).
  env?: KusoEnvironment;
  // Per-pod memory limit (k8s quantity) from the service spec.
  memoryLimit?: string;
  // Switches the overlay to Logs; a chart click hands it the time window
  // first. Without it charts aren't clickable.
  onViewLogs?: () => void;
}

const rangeToMs = (r: string) => timeRangeMs(r) ?? 0;
const rangeLabel = timeRangeSpan;

// Shared across mounts so the range survives tab switches.
let lastRange: string = "1h";

export function ServiceMetricsPanel({ project, service, env, memoryLimit, onViewLogs }: Props) {
  const [range, setRangeState] = useState<string>(lastRange);
  const setRange = (r: string) => {
    lastRange = r;
    setRangeState(r);
  };
  const envName = env?.metadata.name ?? "";
  const pods = useEnvPodMetrics(envName);
  const traffic = useEnvTimeseries(envName, range);
  const history = useServiceUsageHistory(project, service, envName, range);
  // null (404: older server) or an error both fall back to the tab's own polls.
  const serverHist = history.isError ? null : (history.data ?? null);
  const historyMissing = history.isSuccess && history.data === null;
  const svc = useService(project, service);
  const builds = useBuilds(project, service);
  const { firstRun } = useFirstRun();

  // Re-render the clock-based domain every 30s so the window slides.
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const id = setInterval(() => setNow(Date.now()), 30_000);
    return () => clearInterval(id);
  }, []);
  useEffect(() => setNow(Date.now()), [traffic.dataUpdatedAt, pods.dataUpdatedAt]);

  const rangeMs = rangeToMs(range);
  const domain: [number, number] = [now - rangeMs, now];
  const stepMs = stepToMs(traffic.data?.step ?? "") || rangeMs / 120;

  const serviceRevs = useRevisions(project, "service", service);
  const envRevs = useRevisions(project, "environment", envName ? envRevisionName(project, envName) : undefined);
  const lastDeployAt = lastDeployedAt(env);
  const envBranch = env?.spec?.branch;
  const markers: ChartMarker[] = useMemo(
    () =>
      deployMarkers({
        builds: builds.data ?? [],
        revisions: [...(serviceRevs.data ?? []), ...(envRevs.data ?? [])],
        envBranch,
        lastDeployAt,
      }),
    [builds.data, serviceRevs.data, envRevs.data, envBranch, lastDeployAt],
  );

  const series = traffic.data?.series;
  const reqPerSec: Point[] = useMemo(() => (series?.requests ?? []).map(([t, v]) => [t * 1000, v]), [series]);
  const reqScale = requestScale(stats(reqPerSec).max, stepMs);
  const req: Point[] = useMemo(
    () => (reqScale.perBucket ? reqPerSec.map(([t, v]) => [t, v === null ? null : v * reqScale.bucketSec]) : reqPerSec),
    [reqPerSec, reqScale.perBucket, reqScale.bucketSec],
  );
  // Error rate is undefined where there was no traffic; a 0 there would
  // draw a reassuring flat line over a dead service.
  const err: Point[] = useMemo(() => {
    const reqAt = new Map((series?.requests ?? []).map(([t, v]) => [t, v]));
    return (series?.errors ?? []).map(([t, v]) => [t * 1000, (reqAt.get(t) ?? 0) > 0 ? v * 100 : null]);
  }, [series]);
  const p95: Point[] = useMemo(() => (series?.p95ms ?? []).map(([t, v]) => [t * 1000, v]), [series]);

  const reqStats = stats(req);
  // Older servers send no totals: each sample's rate over its own step.
  const totals = traffic.data?.totals;
  const reqTotal = totals?.requests ?? reqPerSec.reduce((n, [, v]) => n + (v ?? 0) * (stepMs / 1000), 0);
  const errOverall = useMemo(() => {
    const reqAt = new Map((series?.requests ?? []).map(([t, v]) => [t, v]));
    let num = 0;
    let den = 0;
    for (const [t, v] of series?.errors ?? []) {
      const r = reqAt.get(t) ?? 0;
      num += v * r;
      den += r;
    }
    if (totals) return totals.requests > 0 ? (totals.errors5xx / totals.requests) * 100 : null;
    return den > 0 ? (num / den) * 100 : null;
  }, [series, totals]);
  const p95Floor = traffic.data?.p95FloorMs ?? 0;
  const fmtP95 = (v: number) => (p95Floor > 0 && v <= p95Floor ? `<${fmtMs(p95Floor)}` : fmtMs(v));
  const p95Stats = stats(p95);
  const trafficGapMs = stepMs * 2.5;
  const errShape = seriesShape(err, trafficGapMs, domain);
  const p95Shape = seriesShape(p95, trafficGapMs, domain);
  const hasTraffic = reqStats.max !== null && reqStats.max > 0;
  const trafficState = traffic.data?.traffic;
  const unmeasured = trafficState === "unscraped" || trafficState === "unavailable" ? trafficState : undefined;

  const limits = svc.data?.spec.resources;
  const memLimit = parseMemoryQuantity(limits?.limits?.memory ?? memoryLimit);
  const cpuLimit = parseCpuQuantity(limits?.limits?.cpu);
  const cpuRequest = parseCpuQuantity(limits?.requests?.cpu);
  const current = pods.data?.pods ?? [];
  const podCount = current.length;
  const pressure = memoryPressure(current.map((p) => p.memBytes), memLimit);
  const memWarn = pressure !== undefined && pressure > MEMORY_WARN_RATIO;

  const resSamples = useMemo(
    () => (serverHist ? mergeSamples(serverHist.samples, pods.samples) : pods.samples),
    [serverHist, pods.samples],
  );
  const resGapMs = serverHist ? Math.max(60_000, serverHist.stepSeconds * 1000 * 2.5) : 60_000;
  const noMetrics = pods.data?.metricsAvailable === false;
  const replicas = noMetrics ? "replicas unknown" : `${podCount} replica${podCount === 1 ? "" : "s"}`;
  const resNote = serverHist
    ? `last ${rangeLabel(range)} · ${replicas} · server-sampled every 30s`
    : `live · ${replicas} · sampled every 15s while this tab is open`;

  // One crosshair time for every chart on the tab.
  const [hoverT, setHoverT] = useState<number | null>(null);
  const deploysInRange = markers.filter((m) => m.t >= domain[0] && m.t <= domain[1]);

  // Logs around the picked moment: one sample step either side, at
  // least a minute, so the spike's own lines are in view.
  const pick = onViewLogs
    ? (t: number, step: number) => {
        const half = Math.max(60_000, step);
        openLogsAt(project, service, {
          q: "",
          range: { kind: "abs", from: new Date(t - half).toISOString(), to: new Date(Math.min(Date.now(), t + half)).toISOString() },
          levels: [],
          pod: "",
          focus: null,
        });
        onViewLogs();
      }
    : undefined;
  const pickTraffic = pick ? (t: number) => pick(t, stepMs) : undefined;
  const pickHint = pick ? "Click to open logs from this moment" : undefined;
  const ingress = hasPublicIngress(env, !!svc.data?.spec?.internal, svc.data?.spec?.runtime);

  if (firstRun.kind === "never") {
    return (
      <div className="rounded-lg border border-dashed border-[var(--border-subtle)]">
        <NeverStartedState title="No metrics yet: this service has never started." />
      </div>
    );
  }

  if (!envName) {
    return (
      <EmptyPanel>
        No environment is deployed yet. Metrics appear after the first successful deploy — push to the connected branch or
        hit Redeploy.
      </EmptyPanel>
    );
  }

  const trafficDim = traffic.isPlaceholderData || (traffic.isFetching && !traffic.isPending);

  return (
    <div className="@container space-y-6">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h2 className="min-w-0 text-sm font-semibold text-[var(--text-primary)]">
          Metrics <span className="font-normal text-[var(--text-secondary)]">· {envGroupName(env)}</span>
        </h2>
        <div className="flex flex-wrap items-center gap-2">
          <DeployLegend markers={deploysInRange} />
          <TimeRangePicker presets={RANGES} value={range} onChange={setRange} ariaLabel="Metrics time range" />
        </div>
      </div>

      {!ingress ? (
        <p className="rounded-md border border-[var(--border-subtle)] bg-[var(--bg-secondary)] px-3 py-2 text-xs text-[var(--text-secondary)]">
          {svc.data?.spec?.runtime === "worker" ? "Background worker" : "Internal service"} · no public endpoint, so
          there&apos;s no HTTP traffic to chart. CPU and memory are below.
        </p>
      ) : (
      <section aria-labelledby="m-traffic" className="space-y-3">
        <SectionHeading
          id="m-traffic"
          title="Traffic"
          note={`last ${rangeLabel(range)} · from the ingress${pick ? " · click a chart to see logs from that moment" : ""}`}
        />
        {traffic.isError ? (
          <QueryErrorState what="traffic metrics" error={traffic.error} onRetry={() => void traffic.refetch()} />
        ) : (
          <div className="grid gap-3 @2xl:grid-cols-3">
            <ChartCard
              title="Requests"
              titleNote={reqScale.perBucket ? reqScale.unit : undefined}
              value={reqStats.avg === null ? "—" : reqScale.perBucket ? requestTotalText(reqTotal) : fmtRate(reqStats.avg)}
              valueNote={reqScale.perBucket ? `${reqTotal >= 0.95 && reqTotal < 1.05 ? "request" : "requests"} in ${rangeLabel(range)}` : "avg / s"}
              foot={
                reqStats.max === null
                  ? undefined
                  : reqScale.perBucket
                    ? `peak ${fmtRequestCount(reqStats.max)} ${reqScale.unit} · under 1 request/s`
                    : `peak ${fmtRate(reqStats.max)}/s · ≈${plural(Math.round(reqTotal), "request")}`
              }
              loading={traffic.isPending}
              empty={!traffic.isPending && (req.length === 0 || unmeasured) ? <NoTraffic state={trafficState} /> : undefined}
            >
              <TimeSeriesChart
                points={req}
                domain={domain}
                format={reqScale.perBucket ? fmtRequestCount : (v) => `${fmtRate(v)}/s`}
                ariaLabel={
                  reqScale.perBucket
                    ? `Requests ${reqScale.unit}, last ${rangeLabel(range)}. About ${fmtRequestCount(reqTotal)} in total, peak ${fmtRequestCount(reqStats.max ?? 0)} ${reqScale.unit}.`
                    : `Requests per second, last ${rangeLabel(range)}. Average ${fmtRate(reqStats.avg ?? 0)}, peak ${fmtRate(reqStats.max ?? 0)}.`
                }
                gapMs={trafficGapMs}
                markers={markers}
                minYMax={reqScale.perBucket ? 1 : 0.1}
                hoverT={hoverT}
                onHoverT={setHoverT}
                onPick={pickTraffic}
                pickHint={pickHint}
                dim={trafficDim}
              />
            </ChartCard>

            <ChartCard
              title="5xx responses"
              titleNote="share of requests"
              hint="HTTP 5xx responses from the router in front of the service, including the ones it sent itself because nothing was running. Errors your app logs are on the Errors tab, and can happen without any 5xx."
              value={errOverall === null ? "—" : fmtPct(errOverall)}
              valueNote={errOverall === null ? "no requests" : "of requests"}
              foot={errShape.sparse ? "Drawn only where there was traffic" : undefined}
              badge={
                errOverall !== null && errOverall >= 1 ? (
                  <span className="inline-flex items-center gap-1 rounded border border-[var(--error)]/40 bg-[var(--error-subtle)] px-1.5 py-0.5 text-[11px] font-medium text-[var(--error)]">
                    <AlertTriangle className="h-3 w-3" /> Elevated
                  </span>
                ) : undefined
              }
              loading={traffic.isPending}
              empty={!traffic.isPending && (!hasTraffic || unmeasured) ? <NoTraffic state={trafficState} /> : undefined}
            >
              <TimeSeriesChart
                points={err}
                domain={domain}
                format={fmtPct}
                ariaLabel={`Share of requests answered with 5xx, last ${rangeLabel(range)}. Overall ${errOverall === null ? "no data" : fmtPct(errOverall)}.`}
                gapMs={trafficGapMs}
                markers={markers}
                minYMax={1}
                hoverT={hoverT}
                onHoverT={setHoverT}
                onPick={pickTraffic}
                pickHint={pickHint}
                dim={trafficDim}
              />
            </ChartCard>

            <ChartCard
              title="Response time"
              titleNote="p95, estimate"
              hint="Estimated from the ingress's latency buckets, so it names a range rather than an exact time."
              value={p95Stats.last === null ? "—" : fmtP95(p95Stats.last)}
              valueNote="latest"
              foot={
                p95Stats.max !== null
                  ? [`peak ${fmtP95(p95Stats.max)}`, `avg ${fmtP95(p95Stats.avg ?? 0)}`, p95Shape.sparse ? "only where there was traffic" : null]
                      .filter(Boolean)
                      .join(" · ")
                  : undefined
              }
              loading={traffic.isPending}
              empty={!traffic.isPending && (p95.length === 0 || unmeasured) ? <NoTraffic state={trafficState} /> : undefined}
            >
              <TimeSeriesChart
                points={p95}
                domain={domain}
                format={fmtP95}
                formatTick={fmtMs}
                fill={false}
                ariaLabel={`95th percentile response time, last ${rangeLabel(range)}. Peak ${fmtP95(p95Stats.max ?? 0)}.`}
                gapMs={trafficGapMs}
                markers={markers}
                minYMax={10}
                hoverT={hoverT}
                onHoverT={setHoverT}
                onPick={pickTraffic}
                pickHint={pickHint}
                dim={trafficDim}
              />
            </ChartCard>
          </div>
        )}
        {unmeasured && !traffic.isError && (
          <p role="status" className="rounded-md border border-[var(--warning)]/40 bg-[var(--bg-secondary)] px-3 py-2 text-xs text-[var(--text-secondary)]">
            <span className="font-medium text-[var(--text-primary)]">
              {unmeasured === "unavailable" ? "Traffic metrics unavailable" : "Ingress isn't measured"}
            </span>{" "}
            ·{" "}
            {unmeasured === "unavailable"
              ? "kuso couldn't reach its Prometheus, so requests, 5xx responses and response times can't be shown. CPU and memory below come from the cluster and still work."
              : "Prometheus is running but holds no request metrics from the router in front of your services, so there's nothing to chart. This is a monitoring gap, not a sign the service gets no traffic."}
          </p>
        )}
      </section>
      )}

      <section aria-labelledby="m-res" className="space-y-3">
        <SectionHeading id="m-res" title="Resources" note={resNote} />
        {!serverHist && !pods.isError && (historyMissing || history.isError) && (podCount > 0 || resSamples.length > 0) && (
          <Callout tone="neutral" className="py-2.5 text-xs">
            {historyMissing
              ? `${unavailableNotice("CPU and memory history", { since: USAGE_HISTORY_MIN_VERSION })} Showing live samples taken since you opened this tab.`
              : "Couldn't load CPU and memory history. Showing live samples taken since you opened this tab."}
          </Callout>
        )}
        {pods.isError ? (
          <QueryErrorState what="CPU and memory" error={pods.error} onRetry={() => void pods.refetch()} />
        ) : noMetrics && resSamples.length === 0 ? (
          <EmptyPanel>
            CPU and memory aren&apos;t available: the cluster&apos;s metrics-server didn&apos;t answer. Check that it is
            installed and running. This says nothing about whether the service is up.
          </EmptyPanel>
        ) : (
          <ResourceCharts
            samples={resSamples}
            now={now}
            rangeMs={rangeMs}
            gapMs={resGapMs}
            live={!serverHist}
            loading={pods.isPending || history.isPending}
            podCount={podCount}
            cpuLimit={cpuLimit}
            cpuRequest={cpuRequest}
            memLimit={memLimit}
            memWarn={memWarn}
            pressure={pressure}
            markers={markers}
            hoverT={hoverT}
            onHoverT={setHoverT}
            onPick={pick ? (t) => pick(t, resGapMs / 2.5) : undefined}
            pickHint={pickHint}
            perPod={current.map((p) => ({ pod: p.pod, cpu: p.cpuMillicores, mem: p.memBytes }))}
          />
        )}
      </section>
    </div>
  );
}

function ResourceCharts({
  samples,
  now,
  rangeMs,
  gapMs,
  live,
  loading,
  podCount,
  cpuLimit,
  cpuRequest,
  memLimit,
  memWarn,
  pressure,
  markers,
  hoverT,
  onHoverT,
  onPick,
  pickHint,
  perPod,
}: {
  onPick?: (t: number) => void;
  pickHint?: string;
  samples: ResourceSample[];
  now: number;
  rangeMs: number;
  gapMs: number;
  // Samples are this tab's own polls, not server history.
  live: boolean;
  loading: boolean;
  podCount: number;
  cpuLimit?: number;
  cpuRequest?: number;
  memLimit?: number;
  memWarn: boolean;
  pressure?: number;
  markers: ChartMarker[];
  hoverT: number | null;
  onHoverT: (t: number | null) => void;
  perPod: { pod: string; cpu: number; mem: number }[];
}) {
  const last = samples[samples.length - 1];
  // The same window as the traffic charts above, so deploy markers and the
  // shared crosshair line up.
  const domain: [number, number] = [now - rangeMs, now];
  const cpu: Point[] = samples.map((s) => [s.t, s.cpuMillicores]);
  const mem: Point[] = samples.map((s) => [s.t, s.memBytes]);
  const shape = seriesShape(cpu, gapMs, domain);
  const n = Math.max(1, podCount);

  const cpuTh: ChartThreshold[] = [];
  if (cpuLimit) cpuTh.push({ value: cpuLimit * n, label: `limit ${formatCpu(cpuLimit * n)}` });
  else if (cpuRequest) cpuTh.push({ value: cpuRequest * n, label: `request ${formatCpu(cpuRequest * n)}` });
  const memTh: ChartThreshold[] = memLimit ? [{ value: memLimit * n, label: `limit ${fmtBytes(memLimit * n)}` }] : [];

  const collectingNote = samplingNote(shape, domain, gapMs, live);

  if (!loading && podCount === 0 && samples.length === 0) {
    return (
      <EmptyPanel>
        No replicas are running in this environment (stopped, sleeping or not yet deployed), so there&apos;s no CPU or memory
        to show.
      </EmptyPanel>
    );
  }

  return (
    <div className="grid gap-3 @lg:grid-cols-2">
      <ChartCard
        title="CPU"
        value={last ? formatCpu(last.cpuMillicores) : "—"}
        valueNote={cpuLimit ? `of ${formatCpu(cpuLimit * n)} limit` : "now"}
        foot={collectingNote ?? (cpuLimit || cpuRequest ? undefined : "No CPU limit set")}
        loading={loading}
        pods={perPod.length > 1 ? perPod.map((p) => ({ pod: p.pod, value: formatCpu(p.cpu) })) : undefined}
      >
        <TimeSeriesChart
          points={cpu}
          domain={domain}
          format={formatCpu}
          ariaLabel={`CPU usage across ${podCount} replicas, current ${last ? formatCpu(last.cpuMillicores) : "unknown"}.`}
          gapMs={gapMs}
          thresholds={cpuTh}
          markers={markers}
          minYMax={10}
          hoverT={hoverT}
          onHoverT={onHoverT}
          onPick={onPick}
          pickHint={pickHint}
        />
      </ChartCard>
      <ChartCard
        title="Memory"
        value={last ? fmtBytes(last.memBytes) : "—"}
        valueNote={memLimit ? `of ${fmtBytes(memLimit * n)} limit` : "now"}
        warn={memWarn}
        badge={
          memWarn && pressure !== undefined ? (
            <span className="inline-flex items-center gap-1 rounded border border-[var(--warning)]/40 bg-[var(--warning-subtle)] px-1.5 py-0.5 text-[11px] font-medium text-[var(--warning)]">
              <AlertTriangle className="h-3 w-3" /> {Math.round(pressure * 100)}% of limit
            </span>
          ) : undefined
        }
        foot={collectingNote ?? (memLimit ? `peak replica at ${Math.round((pressure ?? 0) * 100)}% of its limit` : "No memory limit set")}
        loading={loading}
        pods={perPod.length > 1 ? perPod.map((p) => ({ pod: p.pod, value: fmtBytes(p.mem) })) : undefined}
      >
        <TimeSeriesChart
          points={mem}
          domain={domain}
          format={fmtBytes}
          ariaLabel={`Memory usage across ${podCount} replicas, current ${last ? fmtBytes(last.memBytes) : "unknown"}.`}
          gapMs={gapMs}
          thresholds={memTh}
          markers={markers}
          minYMax={64 * 1024 * 1024}
          tickUnit={memTickUnit(Math.max(memLimit ? memLimit * n : 0, ...samples.map((s) => s.memBytes)))}
          hoverT={hoverT}
          onHoverT={onHoverT}
          onPick={onPick}
          pickHint={pickHint}
        />
      </ChartCard>
    </div>
  );
}

const LEGEND_TEXT = "Each ◆ and dashed line on the charts marks a deploy: a build, an image deploy, a rollback or a config change that rolled the pods.";

// The deploy-marker key: what ◆ on the charts means and which deploys fall
// in the range. A button, so keyboard and screen-reader users get the list
// the charts only show on hover.
function DeployLegend({ markers }: { markers: ChartMarker[] }) {
  const count = markers.length;
  const shown = count === 0 ? "No deploys in range" : `${count} ${count === 1 ? "deploy" : "deploys"}`;
  return (
    <Popover>
      <PopoverTrigger
        className="inline-flex h-7 items-center gap-1.5 rounded-md border border-[var(--border-subtle)] px-2 text-xs text-[var(--text-secondary)] hover:bg-[var(--bg-tertiary)] hover:text-[var(--text-primary)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--ring)]/40"
        aria-label={`${shown}. ${LEGEND_TEXT} Show the list.`}
      >
        <svg aria-hidden width="10" height="10" viewBox="0 0 10 10" className="shrink-0">
          <path d="M5,0 L10,5 L5,10 L0,5 Z" fill="var(--text-primary)" />
        </svg>
        {shown}
      </PopoverTrigger>
      <PopoverContent align="end" className="w-72 gap-2 p-3 text-xs">
        <p className="text-[var(--text-secondary)]">{LEGEND_TEXT}</p>
        {count > 0 && (
          <ul className="max-h-60 space-y-1 overflow-y-auto border-t border-[var(--border-subtle)] pt-2">
            {[...markers].reverse().map((m) => (
              <li key={`${m.t}-${m.label}`} className="flex gap-2">
                <span className="w-24 shrink-0 tabular-nums text-[var(--text-tertiary)]">{formatAbsoluteTime(m.t, { zone: false })}</span>
                <span className="min-w-0">
                  <span className="block truncate text-[var(--text-primary)]">{m.label}</span>
                  {m.detail && <span className="block truncate text-[var(--text-tertiary)]">{m.detail}</span>}
                </span>
              </li>
            ))}
          </ul>
        )}
      </PopoverContent>
    </Popover>
  );
}

function SectionHeading({ id, title, note }: { id: string; title: string; note: string }) {
  return (
    <div className="flex flex-wrap items-baseline gap-x-2">
      <h3 id={id} className="text-[13px] font-medium text-[var(--text-primary)]">
        {title}
      </h3>
      <span className="text-xs text-[var(--text-tertiary)]">{note}</span>
    </div>
  );
}

function ChartCard({
  title,
  titleNote,
  hint,
  value,
  valueNote,
  badge,
  foot,
  loading,
  empty,
  warn,
  pods,
  children,
}: {
  title: string;
  titleNote?: string;
  // What the number counts, as a tooltip on the title.
  hint?: string;
  value: string;
  valueNote?: string;
  badge?: ReactNode;
  foot?: string;
  loading?: boolean;
  empty?: ReactNode;
  warn?: boolean;
  pods?: { pod: string; value: string }[];
  children: ReactNode;
}) {
  return (
    <figure
      className={cn(
        "min-w-0 rounded-lg border bg-[var(--bg-secondary)] p-4",
        warn ? "border-[var(--warning)]/50" : "border-[var(--border-subtle)]",
      )}
    >
      <figcaption className="mb-2">
        <div className="flex items-center justify-between gap-2">
          <span className={cn("text-[13px] font-medium text-[var(--text-secondary)]", hint && "cursor-help")} title={hint}>
            {title}
            {titleNote && <span className="ml-1 font-normal text-[var(--text-tertiary)]">{titleNote}</span>}
          </span>
          {badge}
        </div>
        <div className="mt-1 flex items-baseline gap-1.5">
          <span className="text-2xl font-semibold tracking-tight text-[var(--text-primary)]">{loading ? "…" : value}</span>
          {valueNote && !loading && <span className="text-xs text-[var(--text-tertiary)]">{valueNote}</span>}
        </div>
      </figcaption>
      {loading ? (
        <div key="loading" className="h-[128px] animate-pulse rounded bg-[var(--bg-tertiary)]/50 motion-reduce:animate-none" />
      ) : empty ? (
        // Its own key: Chrome counts the pulsing box turning into this one as
        // a layout shift.
        <div key="empty" className="flex h-[128px] items-center justify-center rounded-xl border border-dashed border-[var(--border-default)] bg-[var(--bg-secondary)]/60 px-4 text-center">
          {empty}
        </div>
      ) : (
        children
      )}
      {/* Always there, so the cards don't grow when a note arrives. */}
      <p className="mt-1.5 min-h-4 text-xs text-[var(--text-tertiary)]">{!loading && !empty && foot}</p>
      {pods && (
        <ul className="mt-2 space-y-0.5 border-t border-[var(--border-subtle)] pt-2">
          {pods.map((p) => (
            <li key={p.pod} className="flex items-center justify-between gap-2 text-xs">
              <span className="truncate font-mono text-[var(--text-tertiary)]" title={p.pod}>
                {p.pod.split("-").slice(-2).join("-")}
              </span>
              <span className="tabular-nums text-[var(--text-secondary)]">{p.value}</span>
            </li>
          ))}
        </ul>
      )}
    </figure>
  );
}

// Older servers don't say why requests are empty, so their hint keeps
// both explanations.
const NO_TRAFFIC_HINT = {
  idle: "The ingress is measured and this service has had requests before, just none in this range.",
  never: "The ingress is measured, but no request has reached this service's domain since the ingress started counting.",
  unknown:
    "Request metrics come from the ingress through Prometheus. They stay empty until traffic reaches the service's domain, or if no Prometheus scrapes the ingress.",
} as const;

function NoTraffic({ state }: { state: TimeseriesResponse["traffic"] }) {
  if (state === "unscraped" || state === "unavailable") {
    return <p className="text-xs text-[var(--text-secondary)]">{state === "unavailable" ? "Unavailable" : "Not measured"}</p>;
  }
  const kind = state === "idle" || state === "never" ? state : "unknown";
  const hint = NO_TRAFFIC_HINT[kind];
  return (
    <p className="flex items-center gap-1.5 whitespace-nowrap text-xs text-[var(--text-secondary)]" title={hint}>
      {kind === "never" ? "No requests yet" : "No traffic in this range"}
      <Info aria-label={hint} className="h-3.5 w-3.5 shrink-0 cursor-help text-[var(--text-tertiary)]" />
    </p>
  );
}

// The total is a rate times a window: whole requests read as a count, and
// anything under one is only "<1".
function requestTotalText(n: number): string {
  if (n === 0) return "0";
  return n < 0.95 ? "<1" : approx(Math.round(n) < 1000 ? String(Math.round(n)) : fmtRequestCount(n));
}

function EmptyPanel({ children }: { children: ReactNode }) {
  return (
    <div className="rounded-xl border border-dashed border-[var(--border-default)] bg-[var(--bg-secondary)]/60 px-6 py-10 text-center text-sm text-[var(--text-secondary)]">
      {children}
    </div>
  );
}

// samplingNote says where data is missing instead of counting samples
// (a bare "8 samples" reads as contradicting "sampled every 30s").
function samplingNote(shape: SeriesShape, domain: [number, number], gapMs: number, live: boolean): string | undefined {
  const segs = shape.segments;
  if (segs.length === 0) return undefined;
  const lastStart = segs[segs.length - 1][0][0];
  const firstStart = segs[0][0][0];
  // 24h like the chart axes.
  const clock = (t: number) => formatAbsoluteTime(t, { date: false, zone: false });
  if (segs.length > 1) return `Gap in sampling · resumed at ${clock(lastStart)}`;
  if (firstStart - domain[0] > gapMs) {
    return live ? `Collecting since ${clock(firstStart)} · every 15s` : `No samples before ${clock(firstStart)}`;
  }
  return undefined;
}

function stats(points: Point[]): { avg: number | null; max: number | null; last: number | null } {
  const vs = points.map((p) => p[1]).filter((v): v is number => v !== null && Number.isFinite(v));
  if (vs.length === 0) return { avg: null, max: null, last: null };
  return { avg: vs.reduce((a, b) => a + b, 0) / vs.length, max: Math.max(...vs), last: vs[vs.length - 1] };
}

function fmtRate(v: number): string {
  if (v === 0) return "0";
  if (v < 0.01) return "<0.01";
  if (v < 10) return v.toFixed(2).replace(/\.?0+$/, "");
  if (v < 1000) return v.toFixed(0);
  return `${(v / 1000).toFixed(1)}K`;
}


function fmtPct(v: number): string {
  if (v === 0) return "0%";
  if (v < 0.1) return "<0.1%";
  return `${v < 10 ? v.toFixed(1).replace(/\.0$/, "") : v.toFixed(0)}%`;
}

function fmtMs(v: number): string {
  if (v >= 1000) return `${(v / 1000).toFixed(v >= 10_000 ? 0 : 1)}s`;
  return `${Math.round(v)}ms`;
}

function fmtBytes(b: number): string {
  if (!b) return "0";
  const units = ["B", "KiB", "MiB", "GiB", "TiB"];
  let i = 0;
  let n = b;
  while (n >= 1024 && i < units.length - 1) {
    n /= 1024;
    i++;
  }
  return `${n.toFixed(n >= 100 || i === 0 ? 0 : 1).replace(/\.0$/, "")} ${units[i]}`;
}

function memTickUnit(maxBytes: number): number {
  return maxBytes >= 1024 ** 3 ? 1024 ** 3 : 1024 ** 2;
}
