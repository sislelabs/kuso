"use client";

import { plural } from "@/lib/format";
import { useLiveServiceUrl } from "@/features/projects/liveDomain";
import { lastDeployedAt } from "@/features/projects/facts";
import { useState } from "react";
import { AlertTriangle, Check, Copy, ExternalLink, Layers, MoreHorizontal, ScrollText, Undo2, XCircle } from "lucide-react";
import { StatusChip } from "@/components/ui/status-chip";
import { useAnnounceChange } from "@/components/shared/LiveAnnouncer";
import type { KusoEnvironment, KusoService } from "@/types/projects";
import {
  deriveServiceStatus,
  failedBuildNote,
  rolloutInFlight,
  serviceUrl,
  STATUS_TONE,
  type BuildSummary,
  type NodeStatus,
} from "@/features/services";
import { buildRefLabel } from "@/features/builds";
import { RuntimeIcon } from "@/components/service/RuntimeIcon";
import { cn, serviceShortName } from "@/lib/utils";
import { relativeTime } from "@/lib/format";
import { stuckFacts } from "@/lib/status";
import { serviceLabel } from "@/lib/env-target";
import { toast } from "sonner";
import { ErrorBadge, VulnBadge } from "./NodeBadges";
import { failureCause } from "./failureCause";
import type { ErrorSummary, VulnSummary } from "./badgeSummary";
import { NodeHandles } from "./NodeHandles";
import type { CanvasNodeA11y } from "./nodeA11y";
import { NodeActivator } from "./NodeActivator";
import { COMPACT_SERVICE_NODE_HEIGHT, COMPACT_SERVICE_NODE_WIDTH, serviceNodeWidth } from "./geometry";
import { nodeActionButtonClass, nodeBorderClass, nodeCardClass, nodeNameClass, nodeRailClass } from "./nodeStyle";
import { StagedDot } from "@/components/staged";
import { DomainWarning } from "@/components/shared/DomainWarning";
import type { UptimeServiceStatus } from "@/features/uptime";
import { copyTextOrThrow } from "@/lib/clipboard";

export interface ServiceNodeData extends CanvasNodeA11y {
  project: string;
  service: KusoService;
  env?: KusoEnvironment;
  // Latest build for this service in the selected env group. Polled at
  // the canvas level, faster than the describe payload refreshes.
  latestBuild?: BuildSummary;
  uptime?: UptimeServiceStatus;
  vulns?: VulnSummary;
  errors?: ErrorSummary;
  // New or spiking errors (errorChipHot): the chip goes red.
  errorsHot?: boolean;
  // Compact density: a one-size card without the URL row.
  compact?: boolean;
  // Injected by ProjectCanvas — fires the right-click context menu with
  // the URL this card shows, so "Open URL" goes to the same place.
  __onContext?: (e: React.MouseEvent, liveUrl?: string) => void;
  // Injected by ProjectCanvas — opens the service overlay on a tab.
  __onOpenTab?: (tab: string) => void;
}

interface Replicas {
  ready: number;
  desired: number;
  max: number;
}

function replicasFor(env?: KusoEnvironment): Replicas | null {
  const r = env?.status?.replicas as { ready?: number; desired?: number; max?: number } | undefined;
  if (!r || (r.desired === undefined && r.ready === undefined && r.max === undefined)) return null;
  const ceil = r.max ?? r.desired ?? 0;
  const desired = r.desired ?? ceil;
  // Mid-rollout the old pods count too; "2/1" isn't a thing to read.
  return { ready: Math.min(r.ready ?? 0, desired), desired, max: ceil };
}

export function serviceNodeStatus(data: Pick<ServiceNodeData, "service" | "env" | "latestBuild" | "uptime">): NodeStatus {
  return deriveServiceStatus({ stopped: !!data.service.spec?.stopped, env: data.env, latestBuild: data.latestBuild, uptime: data.uptime });
}

export function ServiceNode({ id, data }: { id: string; data: ServiceNodeData }) {
  const status = serviceNodeStatus(data);
  const tone = STATUS_TONE[status.tone];
  const internal = !!data.service.spec?.internal;
  const replicas = replicasFor(data.env);
  const shortName = serviceShortName(data.project, data.service.metadata.name);
  const live = useLiveServiceUrl(data.project, shortName, data.env, serviceUrl(data.service, data.env));
  const { url, href } = live;
  const displayName = serviceLabel(data.project, data.service);
  const deployedAt = lastDeployedAt(data.env);
  const dimmed = status.kind === "sleeping" || status.kind === "stopped";
  const liveBuild = liveBuildOf(data.latestBuild);
  const hasBadges = (data.errors?.occurrences ?? 0) > 0 || (data.vulns?.fixableCritical ?? 0) > 0;
  const compact = !!data.compact;
  const cause = failureCause(status, data.env?.status, data.latestBuild);
  // Nothing has ever gone live here: the URL is where it WILL answer, so
  // it reads as an address, not a working link.
  const neverServed = !data.env || (!data.env.status?.imageTag && !data.env.status?.ready);
  const buildFailed = status.kind === "build_failed";
  const olderServes = failedBuildNote(status, data.env, data.latestBuild);
  // Building → Deploying → Live (or Failing) is spoken, not only redrawn.
  useAnnounceChange(cause ? `${status.label}: ${cause}` : status.label, (s) => `${displayName}: ${s}`);
  // Severity reads from the icon shape too, not only the dot's hue.
  const ToneIcon = status.tone === "error" ? XCircle : status.tone === "warning" ? AlertTriangle : null;
  const toneMark = ToneIcon ? (
    <ToneIcon aria-hidden className={cn("h-3.5 w-3.5 shrink-0", tone.text)} />
  ) : (
    <span aria-hidden className={cn("h-2 w-2 shrink-0 rounded-full", tone.dot)} />
  );
  const errorBadge = (
    <ErrorBadge compact countOnly={compact} tabIndex={-1} summary={data.errors} hot={data.errorsHot} onOpen={() => data.__onOpenTab?.("errors")} />
  );

  return (
    <div
      data-node-context
      onContextMenu={(e) => data.__onContext?.(e, neverServed ? undefined : href)}
      style={
        compact
          ? { width: COMPACT_SERVICE_NODE_WIDTH, height: COMPACT_SERVICE_NODE_HEIGHT }
          : { width: serviceNodeWidth(displayName) }
      }
      title={[status.detail, url ? buildRefText(data.latestBuild)?.title : ""].filter(Boolean).join("\n") || undefined}
      className={cn(
        nodeCardClass,
        compact ? "flex flex-col justify-center px-3 py-2" : "flex min-h-[120px] flex-col p-3 pt-3.5",
        nodeBorderClass(status.tone, tone.border),
        // Never deployed: a dashed outline, like the pending edges into it.
        status.kind === "not_deployed" && "border-dashed",
        dimmed && "opacity-70",
        "isolate",
      )}
    >
      <NodeActivator
        id={id}
        focusKey={`service:${shortName}`}
        tabIndex={data.__tabIndex}
        roleDescription="service"
        label={[displayName, status.label, cause ?? "", olderServes?.text ?? "", live.warning?.text ?? "", data.errors?.occurrences ? `${plural(data.errors.occurrences, "error")} in 24h` : ""]
          .filter(Boolean)
          .join(", ")}
      />
      <NodeHandles />
      <span aria-hidden className={cn(nodeRailClass, tone.dot)} />

      <button
        tabIndex={-1}
        type="button"
        aria-label={`Actions for ${displayName}`}
        onClick={(e) => {
          e.preventDefault();
          e.stopPropagation();
          data.__onContext?.(e, neverServed ? undefined : href);
        }}
        className={nodeActionButtonClass}
      >
        <MoreHorizontal className="h-3.5 w-3.5" />
      </button>

      {/* The name owns its row (the card widens for it); badges sit on
          their own row so they never squeeze it. */}
      <div className="flex min-w-0 items-center gap-2 pr-6">
        <RuntimeIcon runtime={data.service.spec.runtime} />
        <span className={nodeNameClass} title={displayName}>
          {displayName}
        </span>
        <StagedDot project={data.project} service={shortName} className="shrink-0" />
      </div>
      {compact ? (
        <div className="mt-1 flex min-w-0 items-center gap-1.5 text-xs">
          <span className="flex min-w-0 flex-1 items-center gap-1.5">
          {ToneIcon ? <ToneIcon aria-hidden className={cn("h-3 w-3 shrink-0", tone.text)} /> : <span aria-hidden className={cn("h-1.5 w-1.5 shrink-0 rounded-full", tone.dot)} />}
          <span className={cn("shrink-0 font-medium", tone.text)}>{status.label}</span>
          {cause && <span className="min-w-0 truncate text-[var(--text-secondary)]" title={cause}>· {cause}</span>}
          {olderServes && (
            <span className="min-w-0 truncate text-[var(--error)]" title={olderServes.text}>
              · build failed
            </span>
          )}
          {replicas && !dimmed && !olderServes && (
            <span className="min-w-0 truncate tabular-nums text-[var(--text-tertiary)]" title={`${replicas.ready} of ${replicas.desired} replicas ready`}>
              · {replicas.ready}/{replicas.desired}
            </span>
          )}
          </span>
          <span className="flex shrink-0 items-center gap-1">
            {errorBadge}
            <VulnBadge countOnly tabIndex={-1} summary={data.vulns} onOpen={() => data.__onOpenTab?.("vulnerabilities")} />
          </span>
        </div>
      ) : null}
      {!compact && hasBadges && (
        <div className="-ml-1 mt-1 flex flex-wrap items-center gap-1">
          {errorBadge}
          <VulnBadge tabIndex={-1} summary={data.vulns} onOpen={() => data.__onOpenTab?.("vulnerabilities")} />
        </div>
      )}
      {!compact && (
        <>

      {/* The URL gets the whole row; the commit moves to the tooltip
          then, and only takes this row when there's no URL to show. */}
      <div className="mt-2 flex min-w-0 items-center gap-2">
        {url && neverServed ? (
          <span
            className="min-w-0 truncate rounded-md border border-dashed border-[var(--border-default)] px-2 py-0.5 font-mono text-xs text-[var(--text-tertiary)]"
            title={`${url}\nNot serving yet: nothing has been deployed here.`}
          >
            {url.replace(/^https?:\/\//, "")}
          </span>
        ) : url ? (
          <UrlPill url={url} href={href ?? url} />
        ) : (
          <>
            <span className="shrink-0 text-xs text-[var(--text-tertiary)]">{data.service.spec.runtime === "worker" ? "Background worker" : internal ? "Internal only" : "No public URL"}</span>
            <BuildRef build={data.latestBuild} />
          </>
        )}
      </div>

      {live.warning && url && !neverServed && (
        <DomainWarning host={url.replace(/^https?:\/\//, "")} warning={live.warning} tabIndex={-1} className="nodrag relative z-10 mt-1.5 self-start" />
      )}

      {olderServes && (
        <button
          type="button"
          tabIndex={-1}
          onClick={(e) => {
            e.stopPropagation();
            data.__onOpenTab?.("deployments");
          }}
          className="nodrag relative z-10 mt-2 w-full text-left text-xs text-[var(--error)] hover:underline"
        >
          {olderServes.text}
        </button>
      )}

      {cause && (
        <div className="mt-2 flex min-w-0 items-center gap-2 text-xs">
          <p className="min-w-0 truncate text-[var(--text-secondary)]" title={status.detail || cause}>
            {cause}
          </p>
          {buildFailed && data.__onOpenTab && (
            <button
              type="button"
              tabIndex={-1}
              onClick={(e) => {
                e.stopPropagation();
                data.__onOpenTab?.("deployments");
              }}
              className="nodrag ml-auto inline-flex shrink-0 items-center gap-1 rounded-md px-1.5 py-0.5 font-medium text-[var(--error)] hover:bg-[var(--error-subtle)]"
            >
              <ScrollText aria-hidden className="h-3 w-3" />
              View build log
            </button>
          )}
        </div>
      )}

      <div className="min-h-3 flex-1" />

      <div className="flex items-center justify-between gap-2 border-t border-[var(--border-subtle)] pt-2 text-xs">
        <span className="flex min-w-0 items-center gap-1.5">
          {toneMark}
          <span className={cn("shrink-0 font-medium", tone.text)}>{status.label}</span>
          {liveBuild?.rolledBack && (
            <StatusChip size="sm" icon={Undo2} title="Rolled back to an older build. The next deploy replaces it.">
              Rolled back
            </StatusChip>
          )}
          {/* A stuck or in-flight rollout isn't "rolled out 1m ago"; its reason takes the slot. */}
          {cause ? null : status.kind === "stuck" ? (
            <span className="truncate text-[var(--text-secondary)]" title={status.detail}>
              · {status.detail || stuckFacts(data.env?.status)?.summary || "Can't start"}
            </span>
          ) : status.kind === "deploying" && status.detail && rolloutInFlight(data.env) ? (
            <span className="truncate text-[var(--text-secondary)]" title={status.detail}>
              · {status.detail}
            </span>
          ) : deployedAt && (
            <span
              className="truncate text-[var(--text-tertiary)]"
              title={`Last rollout finished ${new Date(deployedAt).toLocaleString()} (a new build or image, a config change or a rollback)`}
            >
              · {liveBuild?.rolledBack ? "" : "rolled out "}
              {relativeTime(deployedAt)}
            </span>
          )}
        </span>
        {replicas && !dimmed && (
          <span
            className="inline-flex shrink-0 items-center gap-1 tabular-nums text-[var(--text-secondary)]"
            title={`${replicas.ready} of ${replicas.desired} replicas ready${replicas.max > replicas.desired ? `, autoscales up to ${replicas.max}` : ""}`}
          >
            <Layers className="h-3 w-3 text-[var(--text-tertiary)]" aria-hidden />
            {replicas.ready}/{replicas.desired}
            <span className="sr-only"> replicas ready</span>
          </span>
        )}
      </div>
        </>
      )}
    </div>
  );
}

// LiveBuildRef is the build the env actually runs when it isn't the
// latest one (after a rollback, or when the newest build failed). The
// server adds it to the latest-builds response; older servers omit it.
interface LiveBuildRef {
  id: string;
  branch?: string;
  commitSha?: string;
  ref?: string;
  rolledBack?: boolean;
}

function liveBuildOf(build?: BuildSummary): LiveBuildRef | undefined {
  const v: unknown = (build as { live?: unknown } | undefined)?.live;
  if (!v || typeof v !== "object") return undefined;
  const o = v as Record<string, unknown>;
  if (typeof o.id !== "string") return undefined;
  const str = (k: string) => (typeof o[k] === "string" ? (o[k] as string) : undefined);
  return { id: o.id, branch: str("branch"), commitSha: str("commitSha"), ref: str("ref"), rolledBack: o.rolledBack === true };
}

// The commit that's serving: the live build when the server reports one,
// else the latest build. Shown inline only on cards without a URL (a
// failed latest build turns it red); otherwise it's in the card tooltip.
function buildRefText(build?: BuildSummary) {
  if (!build) return undefined;
  const live = liveBuildOf(build);
  const latestSha = buildRefLabel(build, 7);
  const st = (build.status ?? "").toLowerCase();
  const failed = st === "failed" || st === "error" || st === "release-failed";
  const sha = live ? buildRefLabel(live, 7) : latestSha;
  const label = `${(live ? live.branch : build.branch) || build.branch || "main"}${sha ? `@${sha}` : ""}`;
  const latestLabel = `${build.branch || "main"}${latestSha ? `@${latestSha}` : ""}`;
  const title = live
    ? `Running ${label}. Latest build: ${latestLabel} (${st || "unknown"})`
    : `Latest build: ${label} (${st || "unknown"})`;
  return { label, title, failed, live };
}

// Same tokens as the Deployments panel's build badges.
function buildDotClass(status: string): string {
  switch (status.toLowerCase()) {
    case "succeeded":
    case "completed":
      return "bg-[var(--success)]";
    case "failed":
    case "error":
      return "bg-[var(--error)]";
    case "release-failed":
      return "bg-[var(--warning)]";
    case "running":
    case "pending":
      return "bg-[var(--building)] animate-pulse";
    default:
      return "bg-[var(--text-tertiary)]";
  }
}

function BuildRef({ build }: { build?: BuildSummary }) {
  const t = buildRefText(build);
  if (!build || !t) return null;
  return (
    <span
      className={cn(
        "ml-auto inline-flex min-w-[3.5rem] shrink-[4] items-center gap-1.5 font-mono text-xs",
        t.failed && !t.live ? "text-[var(--error)]" : "text-[var(--text-tertiary)]",
      )}
      title={t.title}
    >
      <span aria-hidden className={cn("h-1.5 w-1.5 shrink-0 rounded-full", buildDotClass(build.status ?? ""))} />
      <span className="truncate">
        {t.failed && !t.live && <span className="sr-only">Latest build failed: </span>}
        {t.live && <span className="sr-only">Running </span>}
        {t.label}
      </span>
    </span>
  );
}

function UrlPill({ url, href }: { url: string; href: string }) {
  const [copied, setCopied] = useState(false);
  const display = url.replace(/^https?:\/\//, "");

  const onCopy = async (e: React.MouseEvent) => {
    e.preventDefault();
    e.stopPropagation();
    try {
      await copyTextOrThrow(url);
      setCopied(true);
      toast.success("URL copied");
      window.setTimeout(() => setCopied(false), 1200);
    } catch {
      toast.error("Couldn't copy");
    }
  };

  // The host is a real link to the site; the copy button sits beside it.
  return (
    <span className="inline-flex min-w-0 max-w-full items-center gap-0.5 rounded-md border border-[var(--border-subtle)] bg-[var(--bg-tertiary)] py-0.5 pl-0.5 pr-0.5 font-mono text-xs text-[var(--text-secondary)]">
      <a
        tabIndex={-1}
        href={href}
        target="_blank"
        rel="noreferrer"
        onClick={(e) => e.stopPropagation()}
        title={`Open ${href} in a new tab`}
        aria-label={`Open ${display} in a new tab`}
        className="nodrag group/url inline-flex min-w-0 items-center gap-1 rounded px-1.5 py-px hover:bg-[var(--bg-primary)] hover:text-[var(--accent)]"
      >
        <span className="truncate group-hover/url:underline">{display}</span>
        <ExternalLink className="h-3 w-3 shrink-0 text-[var(--text-tertiary)] group-hover/url:text-[var(--accent)]" aria-hidden />
      </a>
      <button
        tabIndex={-1}
        type="button"
        onClick={onCopy}
        aria-label={`Copy ${display}`}
        className="nodrag relative inline-flex h-5 w-5 shrink-0 items-center justify-center rounded text-[var(--text-tertiary)] after:absolute after:-inset-0.5 after:content-[''] hover:bg-[var(--bg-primary)] hover:text-[var(--text-primary)]"
      >
        {copied ? <Check className="h-3 w-3 text-[var(--success)]" /> : <Copy className="h-3 w-3" />}
      </button>
    </span>
  );
}

