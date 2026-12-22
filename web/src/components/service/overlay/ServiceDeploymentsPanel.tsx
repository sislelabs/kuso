"use client";

import { smoothScroll } from "@/lib/reduced-motion";
import { lastDeployedAt, promotedIfLive } from "@/features/projects/facts";
import { useEffect, useMemo, useState } from "react";
import { QueryErrorState } from "@/components/shared/QueryErrorState";
import { Button } from "@/components/ui/button";
import { Callout } from "@/components/ui/callout";
import { Segmented } from "@/components/ui/segmented";
import { Skeleton } from "@/components/ui/skeleton";
import { deriveServiceStatus, podServingSplit, rolloutInFlight, useBuilds, useService, useCanChangeService, type BuildBlock } from "@/features/services";
import { useProject } from "@/features/projects";
import { useSetupStatus } from "@/features/github";
import { isCurrentPod, listServicePods, useServicePods } from "@/features/pods";
import { imageRolloutState, ROLLOUT_STEPS, type RolloutPod, type RolloutState } from "@/features/services/imageRollout";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useSearchParams } from "next/navigation";
import { CopyButton } from "@/components/ui/copy-button";
import { relativeTime } from "@/lib/format";
import { IDLE_POLL_MS } from "@/lib/polling";
import { cn } from "@/lib/utils";
import { useCan, useCanOnProject, Perms } from "@/features/auth";
import {
  buildNeverReady,
  buildRepository,
  buildRefLabel,
  buildTrigger,
  classifyBuild,
  hasLiveInfo,
  liveBuildId,
  newerReleaseFailure,
  previousSucceeded,
  rollForwardTarget,
  servingBuildId,
  useSetAutoDeployPaused,
  type DeployBuild,
} from "@/features/builds";
import {
  configRolloutOutcome,
  envRevisionName,
  groupRevisionRuns,
  imageRef,
  collapseFlipFlops,
  imageReleases,
  interleaveTimeline,
  liveImagesOf,
  neverRan,
  OWN_IMAGE_ANNOTATION,
  releaseRevisionsFor,
  shortDigest,
  useRevertRevision,
  useReverting,
  useRevisions,
  type ImageRelease,
  mergeVarSets,
} from "@/features/revisions";
import { ConfirmDialog } from "@/components/shared/ConfirmDialog";
import type { KusoEnvironment } from "@/types/projects";
import { toast } from "sonner";
import { toastError } from "@/lib/errors";
import Link from "next/link";
import { AlertTriangle, Check, ExternalLink, Loader2, Pin, Rocket, Undo2, X } from "lucide-react";
import { StatusChip } from "@/components/ui/status-chip";
import { imageTag, pullProblem, rolloutFacts, notListening } from "@/lib/status";
import { envGroupName } from "@/lib/env-group";
import { BuildRow } from "./BuildRow";
import { buildDurationLabel } from "./deployParts";
import { LiveDeploymentCard, type LiveHealth } from "./LiveDeploymentCard";
import { AutoDeployBanner, isPushDeployLine, pushDeployState, usePushRepoAccess } from "./AutoDeployBanner";
import { buildMissingBranch } from "../workspace/fixFirst";
import { RevisionGroup, RevisionRow } from "./RevisionRow";
import { ServicePodsSection } from "./ServicePodsSection";
import { InfraDetails } from "@/components/shared/InfraDetails";
import { ServiceEventsSection } from "./ServiceEventsSection";
import { ServiceAuditSection } from "./ServiceAuditSection";
import { servicePageHref } from "../workspace/hrefs";
import { useRedeploy } from "./ServiceHeaderActions";
import { classifyError } from "@/lib/error-kind";
import { useRolloutRevert } from "./rolloutRevert";
import { stopsFirst } from "@/lib/rollout-gap";
import { stagePort } from "./settings/stagePort";
import { CrashDiagnosis } from "./CrashDiagnosis";
import { FirstDeployProgress, FirstLiveCard } from "./FirstDeployProgress";
import { UptimeBadge } from "@/components/uptime/UptimeBadge";
import { settledUptime, uptimeCheckOf, useProjectUptime } from "@/features/uptime";

interface Props {
  project: string;
  service: string;
  env?: KusoEnvironment;
  // Public URL resolved by the overlay (custom domain → env host → …).
  url?: string;
  openUrl?: string;
  // Jumps to another overlay tab (and optionally a section in it).
  onNavigate?: (tab: string, anchor?: string) => void;
}

const HISTORY_PAGE = 20;

type HistoryFilter = "builds" | "all";
const FILTER_KEY = "kuso.deploy-history.filter";
const FILTER_OPTIONS = [
  { value: "builds", label: "Builds" },
  { value: "all", label: "All changes", title: "Builds plus config changes (variables, scale, settings)" },
] as const;

// useHistoryFilter remembers the Builds / All changes choice per browser.
function useHistoryFilter(): [HistoryFilter, (f: HistoryFilter) => void] {
  const [filter, setFilter] = useState<HistoryFilter>("all");
  useEffect(() => {
    try {
      if (window.localStorage.getItem(FILTER_KEY) === "builds") setFilter("builds");
    } catch {
      /* storage blocked: keep the default */
    }
  }, []);
  const set = (f: HistoryFilter) => {
    setFilter(f);
    try {
      window.localStorage.setItem(FILTER_KEY, f);
    } catch {
      /* storage blocked: the choice lasts for this view only */
    }
  };
  return [filter, set];
}

export function ServiceDeploymentsPanel({ project, service, env, url, openUrl = url, onNavigate }: Props) {
  const builds = useBuilds(project, service);
  const linkedBuild = useSearchParams()?.get("build");
  // Not from a cached list: a new build may be missing there.
  const linkGone =
    !!linkedBuild && !!builds.data && (builds.isFetchedAfterMount || !builds.isFetching) && !builds.data.some((b) => b.id === linkedBuild);
  const redeploy = useRedeploy(project, service, env);
  const svc = useService(project, service);
  const proj = useProject(project);
  const gh = useSetupStatus();
  const isImage = svc.data?.spec.runtime === "image";
  const group = envGroupName(env);
  const canDeploy = useCanOnProject(project, Perms.Deploy, group);
  const canSeeClusterEvents = useCan(Perms.SettingsAdmin);
  const repoUrl = svc.data?.spec.repo?.url || proj.data?.project.spec.defaultRepo?.url;

  const uptime = useProjectUptime(project);
  const check = uptimeCheckOf(uptime.data, service, env);
  const derived = deriveServiceStatus({ stopped: !!svc.data?.spec?.stopped, env, uptime: check });
  // An uptime "OK" next to a failing service reads as a contradiction (the
  // ping can still reach a draining pod); the status card carries the truth.
  const uptimeStatus =
    derived.tone !== "error" || derived.kind === "not_responding" ? settledUptime(check, env?.status?.rolloutCompletedAt) : undefined;

  const setPaused = useSetAutoDeployPaused(project, service);
  const resumeAutoDeploy = () =>
    setPaused.mutate(false, {
      onSuccess: () => toast.success("Auto-deploy resumed"),
      onError: (e) => toastError(e, "Couldn't resume auto-deploy"),
    });

  const projectRepoUrl = proj.data?.project.spec.defaultRepo?.url;
  const githubConfigured = gh.isSuccess ? gh.data.configured : undefined;
  const repoAccess = usePushRepoAccess(svc.data?.spec, projectRepoUrl, githubConfigured);
  const pushDeploy = pushDeployState({
    spec: svc.data?.spec,
    projectRepoUrl,
    envBranch: env?.spec?.branch,
    githubConfigured,
    repoAccess,
  });

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="min-w-0 space-y-1">
          <h2 className="text-sm font-semibold text-[var(--text-primary)]">
            Deployments <span className="font-normal text-[var(--text-secondary)]">· {group}</span>
          </h2>
          {pushDeploy && isPushDeployLine(pushDeploy) && <AutoDeployBanner state={pushDeploy} />}
        </div>
        <div className="flex items-center gap-2">
          {/* A passing check is in the header line. */}
          {uptimeStatus && uptimeStatus.state !== "up" && <UptimeBadge status={uptimeStatus} />}
          {!isImage && !canDeploy && (
            <span className="text-xs text-[var(--text-tertiary)]" title="Deploying needs editor access on this project">
              View only
            </span>
          )}
        </div>
      </div>

      {/* A worker's card says whose deploys it follows. */}
      {pushDeploy && !isPushDeployLine(pushDeploy) && redeploy.blocked?.kind !== "worker" && (
        <AutoDeployBanner
          state={pushDeploy}
          onNavigate={onNavigate}
          onResume={canDeploy ? resumeAutoDeploy : undefined}
          resuming={setPaused.isPending}
        />
      )}

      {env?.status?.state === "rollout_failing" && (
        <RolloutFailingCard project={project} service={service} env={env} canDeploy={canDeploy} isImage={isImage} onNavigate={onNavigate} />
      )}
      {/* An image service's rollout card carries the crash itself. */}
      {env?.status?.state === "crashlooping" && !isImage && (
        <CrashDiagnosis project={project} service={service} envName={env.metadata?.name} onNavigate={onNavigate} framed />
      )}

      {linkGone && (
        <Callout tone="neutral">
          The build this link points to isn&apos;t in the list any more. kuso keeps only the most recent builds of a service.
        </Callout>
      )}

      {isImage ? (
        <ImageDeploymentCard
          project={project}
          service={service}
          env={env}
          url={url}
          openUrl={openUrl}
          image={svc.data?.spec.image}
          canDeploy={canDeploy}
          onNavigate={onNavigate}
        />
      ) : builds.isPending ? (
        <div className="space-y-2">
          <Skeleton className="h-36 w-full rounded-lg" />
          <Skeleton className="h-16 w-full rounded-lg" />
          <Skeleton className="h-16 w-full rounded-lg" />
        </div>
      ) : builds.isError ? (
        <QueryErrorState what="builds" error={builds.error} onRetry={() => void builds.refetch()} />
      ) : (
        <DeployList
          project={project}
          service={service}
          builds={builds.data ?? []}
          env={env}
          url={url}
          openUrl={openUrl}
          repoUrl={repoUrl}
          canDeploy={canDeploy}
          failing={derived.tone === "error" ? { label: derived.label, detail: derived.detail } : undefined}
          uptimeDown={derived.kind === "not_responding"}
          onDeploy={canDeploy && !redeploy.blocked ? redeploy.request : undefined}
          blocked={redeploy.blocked}
          deploying={redeploy.pending}
          deployVerb={redeploy.verb}
          autoDeploy={!!pushDeploy?.on}
          onNavigate={onNavigate}
        />
      )}

      {/* Below the fold, and the build list above decides where they sit:
          drawn first they would be pushed off screen when it lands. */}
      {isImage || builds.isFetched ? (
        <>
          {/* The platform's own view (instances, cluster events, raw
              reasons) stays one click away; the cards above say it plainly. */}
          <InfraDetails>
            <ServicePodsSection project={project} service={service} envName={env?.metadata?.name} env={env} />
            {env ? (
              <ServiceEventsSection project={project} service={service} envName={env?.metadata?.name} canSeeClusterEvents={canSeeClusterEvents} />
            ) : null}
          </InfraDetails>
          <ServiceAuditSection project={project} service={service} />
        </>
      ) : null}

      {redeploy.dialog}
    </div>
  );
}

// RolloutFailingCard: the newest change rolled out pods that fail while
// the previous version keeps serving. The server names the cause; the
// fix offered is going back to exactly what that version runs.
function RolloutFailingCard({
  project,
  service,
  env,
  canDeploy,
  isImage,
  onNavigate,
}: {
  project: string;
  service: string;
  env: KusoEnvironment;
  canDeploy: boolean;
  isImage: boolean;
  onNavigate?: (tab: string, anchor?: string) => void;
}) {
  const facts = rolloutFacts(env.status);
  const revert = useRolloutRevert(project, service, env);
  const canAll = useCanOnProject(project, Perms.Deploy);
  const cause = facts?.cause ?? env.status?.stateDetail ?? "the new version isn't becoming ready";
  const sentence = cause.charAt(0).toUpperCase() + cause.slice(1);
  const group = envGroupName(env);
  // The header's "Last deploy" reads the same stamp: the version still serving.
  const servingSince = lastDeployedAt(env);
  const rollbackHint = isImage ? "roll back to an earlier image below" : "roll back to an earlier build below";
  // A pull that never got an image is stuck, not failing; the registry's
  // answer picks the fix (a 404 is the tag, a 401/403 the credentials).
  const pull = facts?.kind === "image_pull" ? pullProblem(facts.pullCause, imageTag(facts.newImage)) : undefined;
  if (revert.reverting) {
    return (
      <section
        role="status"
        aria-label="Reverting"
        className="flex items-start gap-3 rounded-lg border border-[var(--info)]/40 bg-[var(--info-subtle)] p-4"
      >
        <Loader2 aria-hidden className="mt-0.5 h-4 w-4 shrink-0 text-[var(--info)] motion-safe:animate-spin" />
        <div className="min-w-0 space-y-1">
          <p className="text-sm font-semibold text-[var(--text-primary)]">Reverting {revert.changeLabel || "the change"}…</p>
          <p className="text-xs text-[var(--text-secondary)]">
            The previous version keeps serving while the failing instances are removed. This says done once every instance runs its config again.
          </p>
        </div>
      </section>
    );
  }
  return (
    <section
      role="status"
      aria-label={pull ? "Rollout stuck" : "Rollout failing"}
      className="rounded-lg border border-[var(--warning)]/45 bg-[var(--warning-subtle)] p-4"
    >
      <div className="flex items-start gap-3">
        <AlertTriangle aria-hidden className="mt-0.5 h-4 w-4 shrink-0 text-[var(--warning)]" />
        <div className="min-w-0 flex-1 space-y-1">
          <p className="text-sm font-semibold text-[var(--text-primary)]">
            {pull ? "Rollout stuck" : "Rollout failing"} in {group}
          </p>
          <p className="break-words text-sm text-[var(--text-primary)]">{sentence.endsWith(".") ? sentence : `${sentence}.`}</p>
          {pull && <p className="text-sm text-[var(--text-primary)]">{pull.hint}</p>}
          <p className="text-xs text-[var(--text-secondary)]">
            {facts?.previousServing === false ? (
              "Nothing else is serving."
            ) : (
              <>
                The previous version
                {imageTag(facts?.previousImage) ? (
                  <>
                    {" "}
                    <span className="font-mono">{imageTag(facts?.previousImage)}</span>
                  </>
                ) : null}
                {servingSince ? (
                  <>
                    {" "}
                    (rolled out{" "}
                    <time dateTime={servingSince} title={new Date(servingSince).toLocaleString()}>
                      {relativeTime(servingSince)}
                    </time>
                    )
                  </>
                ) : null}{" "}
                is still serving traffic; kuso keeps retrying the new one until you fix or revert the change.
              </>
            )}
            {revert.available && (
              <>
                {" "}
                What differs from it: <span className="text-[var(--text-primary)]">{revert.changeLabel}</span>.
              </>
            )}
          </p>
          <div className="flex flex-wrap items-center gap-2 pt-2">
            {revert.available && canDeploy && (!revert.serviceWide || canAll) && (
              <Button size="sm" onClick={revert.request} disabled={revert.pending}>
                <Undo2 className="h-3.5 w-3.5" />
                Revert to what is serving
              </Button>
            )}
            {facts?.kind === "healthcheck" && onNavigate && (
              <Button size="sm" variant="secondary" onClick={() => onNavigate("settings", "healthcheck")}>
                Health check settings
              </Button>
            )}
            {facts?.kind === "not_listening" && onNavigate && (
              <Button size="sm" variant="secondary" onClick={() => onNavigate("settings", "net-port")}>
                Port settings
              </Button>
            )}
            {onNavigate && facts?.kind !== "crash" && (
              <Button size="sm" variant="ghost" onClick={() => onNavigate("logs")}>
                Logs
              </Button>
            )}
          </div>
          {!revert.available && revert.reason && (
            <p className="pt-1 text-xs text-[var(--text-tertiary)]">
              No revert on offer: {revert.reason}. Fix the cause in Settings, or {rollbackHint}.
            </p>
          )}
          {facts?.kind === "crash" && (
            <CrashDiagnosis project={project} service={service} envName={env.metadata?.name} onNavigate={onNavigate} className="pt-3" />
          )}
        </div>
      </div>
      {revert.dialog}
    </section>
  );
}

function useLiveHealth(project: string, service: string, env?: KusoEnvironment, uptimeDown?: boolean): LiveHealth | undefined {
  const pods = useServicePods(project, service, env?.metadata?.name);
  const state = env?.status?.state;
  const inFlight = rolloutInFlight(env);
  if (inFlight && pods.data?.pods) {
    const desired = (env?.status?.replicas as { desired?: number } | undefined)?.desired;
    return { label: podServingSplit(pods.data.pods, desired), tone: inFlight.failing ? "warn" : "ok" };
  }
  if (state === "crashlooping") return { label: "Crashing", tone: "bad" };
  if (state === "stuck") return { label: "Stuck", tone: "bad" };
  if (state === "rollout_failing") return { label: "New version failing · previous version serving", tone: "warn" };
  if (state === "sleeping") return { label: "Sleeping", tone: "idle" };
  if (state === "stopped") return { label: "Stopped", tone: "idle" };
  if (uptimeDown) return { label: "Not responding", tone: "bad" };
  const all = pods.data?.pods;
  if (!all) return undefined;
  const list = all.filter(isCurrentPod);
  if (list.length === 0) return { label: "Not running", tone: "idle" };
  const ready = list.filter((p) => p.ready).length;
  const label = `${ready}/${list.length} ${list.length === 1 ? "instance" : "instances"} ready`;
  return { label, tone: ready === list.length ? "ok" : ready === 0 ? "bad" : "warn" };
}

// DeployList renders the live deployment, then this env's history (builds on
// its branch interleaved with config revisions), newest first.
function DeployList({
  project,
  service,
  builds,
  env,
  url,
  openUrl,
  repoUrl,
  canDeploy,
  failing,
  uptimeDown,
  onDeploy,
  blocked,
  deploying,
  deployVerb = "Redeploy",
  autoDeploy,
  onNavigate,
}: {
  project: string;
  service: string;
  builds: DeployBuild[];
  env?: KusoEnvironment;
  url?: string;
  openUrl?: string;
  repoUrl?: string;
  canDeploy: boolean;
  failing?: { label: string; detail?: string };
  uptimeDown?: boolean;
  // Starts a build; shown as the empty state's action when nothing was ever built.
  onDeploy?: () => void;
  // The server builds nothing for this service, and why.
  blocked?: BuildBlock;
  deploying?: boolean;
  deployVerb?: string;
  autoDeploy?: boolean;
  onNavigate?: (tab: string, anchor?: string) => void;
}) {
  const group = envGroupName(env);
  const envCRName = env?.metadata?.name;
  const serviceRevs = useRevisions(project, "service", service);
  const envRevs = useRevisions(project, "environment", envCRName ? envRevisionName(project, envCRName) : undefined);
  const health = useLiveHealth(project, service, env, uptimeDown);
  const canAll = useCanChangeService(project, service) && canDeploy;

  const envImage = (env?.spec as { image?: { tag?: string } } | undefined)?.image;
  // Only builds of this env's branch belong in its history; a PR build
  // would otherwise show up under production.
  const envBranch = env?.spec?.branch;
  const visible = useMemo(
    () => (envBranch ? builds.filter((b) => (b.branch ?? "") === envBranch) : builds),
    [builds, envBranch],
  );
  // liveEnvs is authoritative across branches (a forced rollback can leave
  // the env on another branch's image); old servers fall back to a guess.
  const promotedId = liveBuildId(hasLiveInfo(builds) ? builds : visible, group, envImage?.tag);
  // Promoted isn't live: until the new pods are ready the previous build serves.
  const inFlight = rolloutInFlight(env);
  const liveId = servingBuildId(builds, promotedId, imageTag(inFlight?.previousImage));
  const live = builds.find((b) => b.id === liveId);
  const incoming = liveId !== promotedId ? builds.find((b) => b.id === promotedId) : undefined;
  // A newer build rolling in over `live` isn't a rollback to undo.
  const rolledBackFrom = live && !incoming ? rollForwardTarget(builds, live) : undefined;
  const releaseFailed = live ? newerReleaseFailure(builds, live) : undefined;
  const [filter, setFilter] = useHistoryFilter();
  // Builds of other branches (an old branch the env moved off, PR
  // previews) stay reachable under their own disclosure, so a failure
  // doesn't vanish from the record when the branch changes.
  const otherBuilds = useMemo(
    () => (envBranch ? builds.filter((b) => (b.branch ?? "") !== envBranch && b.id !== liveId) : []),
    [builds, envBranch, liveId],
  );

  // A failed or in-progress newest build is the thing to look at: open it
  // (once per build, so collapsing it sticks).
  const newest = visible[0];
  const newestFailed =
    !!newest && ["failed", "release-failed", "running"].includes((newest.status ?? "").toLowerCase());
  const [expanded, setExpanded] = useState<string | null>(null);
  const showBuild = (id: string) => {
    setExpanded(id);
    requestAnimationFrame(() =>
      document.getElementById(`build-row-${id}`)?.scrollIntoView({ block: "start", behavior: smoothScroll() }),
    );
  };
  const [autoOpened, setAutoOpened] = useState<string | null>(null);
  useEffect(() => {
    if (newestFailed && newest && autoOpened !== newest.id) {
      setExpanded(newest.id);
      setAutoOpened(newest.id);
    }
  }, [newestFailed, newest, autoOpened]);

  const [limit, setLimit] = useState(HISTORY_PAGE);

  // ?build=<id>: a link to one build opens it, on whatever branch it is.
  const linkedBuild = useSearchParams()?.get("build") ?? undefined;
  const linkedReady = builds.some((b) => b.id === linkedBuild) && !serviceRevs.isLoading && !envRevs.isLoading;
  useEffect(() => {
    if (linkedBuild && linkedReady) showBuild(linkedBuild);
  }, [linkedBuild, linkedReady]);

  // First deploy: nothing on any branch has ever succeeded and the newest
  // build is on its way, or the first success is still starting its pods.
  const succeededCount = builds.filter((b) => (b.status ?? "").toLowerCase() === "succeeded").length;
  // An env on an image no build here made (promoted by an older server
  // that doesn't list the copy's build) has been deployed already.
  const runsNewest = !envImage?.tag || envImage.tag === newest?.imageTag;
  const newestStatus = (newest?.status ?? "").toLowerCase();
  const firstDeploy: "queued" | "pending" | "running" | "start" | null =
    !newest
      ? null
      : succeededCount === 0 && ["queued", "pending", "running"].includes(newestStatus)
        ? (newestStatus as "queued" | "pending" | "running")
        : succeededCount === 1 && newestStatus === "succeeded" && (live ? podsComingUp(health) : runsNewest)
          ? "start"
          : null;
  const firstLive =
    !firstDeploy && succeededCount === 1 && live && live.id === newest?.id && health?.tone === "ok" && !!url && recentlyFinished(live, 30);

  const history = visible.filter((b) => b.id !== liveId && !(firstDeploy && b.id === newest?.id));
  const revisions = mergeVarSets([...(serviceRevs.data ?? []), ...(envRevs.data ?? [])]);
  const outcome = configRolloutOutcome(revisions, env);
  const timeline = groupRevisionRuns(interleaveTimeline(history, filter === "builds" ? [] : revisions));
  const liveIdx = live ? builds.indexOf(live) : -1;
  const shown = Math.max(limit, 1 + timeline.findIndex((item) => item.type === "build" && item.build.id === linkedBuild));
  const shownTimeline = timeline.slice(0, shown);
  // Newest older build that can still go live again: its Rollback stays
  // visible. Builds newer than live are roll-forwards, not rollbacks.
  const liveImages = liveImagesOf(env?.metadata?.annotations);
  const envRepo = (env?.spec as { image?: { repository?: string } } | undefined)?.image?.repository;
  const neverReady = (b: DeployBuild) => buildNeverReady(b, liveImages, buildRepository(b, envRepo, project, service), liveId);
  const rollbackTargetId = history.find(
    (b) =>
      classifyBuild(b, liveId) === "superseded" &&
      !!b.imageTag &&
      (liveIdx < 0 || builds.indexOf(b) > liveIdx) &&
      !neverReady(b),
  )?.id;
  // Peek at the stored log of every failed build on screen for the step it
  // failed in and its first error line (paged, so at most HISTORY_PAGE).
  const peekIds = new Set(
    shownTimeline.flatMap((item) =>
      item.type === "build" && (item.build.status ?? "").toLowerCase() === "failed" ? [item.build.id] : [],
    ),
  );
  const firstDeployCard =
    firstDeploy && newest ? (
      <FirstDeployProgress
        project={project}
        service={service}
        build={newest}
        status={firstDeploy}
        starting={health && / ready$/.test(health.label) ? `Starting · ${health.label}` : undefined}
        repoUrl={repoUrl}
      />
    ) : null;

  const liveCard = firstDeployCard ? (
    firstDeployCard
  ) : live ? (
    <>
      {firstLive && url && <FirstLiveCard project={project} service={service} url={openUrl ?? url} build={live} autoDeploy={autoDeploy} onNavigate={onNavigate} />}
      <LiveDeploymentCard
      project={project}
      service={service}
      envGroup={group}
      build={live}
      previous={previousSucceeded(builds, live)}
      rolledBackFrom={rolledBackFrom}
      rolledBackNeverReady={!!rolledBackFrom && neverReady(rolledBackFrom)}
      repoUrl={repoUrl}
      url={url}
      openUrl={openUrl}
      // A rolled-back card and its history marker name one moment: the
      // rollback's promotion, not a later config rollout.
      deployedAt={rolledBackFrom && env ? (promotedIfLive(env) ?? lastDeployedAt(env)) : lastDeployedAt(env)}
      health={health}
      serving={!["stopped", "sleeping"].includes(env?.status?.state ?? "")}
      failing={failing}
      canDeploy={canDeploy}
      releaseFailed={releaseFailed}
      incoming={incoming ? { build: incoming, failing: !!inFlight?.failing } : undefined}
      onShowBuild={showBuild}
      trigger={buildTrigger(live, builds)}
    />
    </>
  ) : visible.length > 0 ? (
    <div className="rounded-lg border border-dashed border-[var(--border-default)] px-4 py-3 text-sm text-[var(--text-secondary)]">
      Nothing is live in <strong className="text-[var(--text-primary)]">{group}</strong> yet.{" "}
      {/* The failed build's card below carries the cause and the fix. */}
      {newestStatus === "failed" && buildMissingBranch(newest)
        ? "The next build after the branch change can go live."
        : newestStatus === "failed"
        ? autoDeploy
          ? `Its latest build failed: push a fix, or press ${deployVerb} to try the same commit again.`
          : `Its latest build failed. Auto-deploy is off, so after fixing it press ${deployVerb}.`
        : autoDeploy
          ? "The first successful build below goes live automatically."
          : "The first successful build goes live. Auto-deploy is off, so press Deploy to start one."}
    </div>
  ) : null;

  const otherBranchList = otherBuilds.length > 0 ? (
    <OtherBranchBuilds
      builds={otherBuilds}
      defaultOpen={visible.length === 0}
      linkedBuild={linkedBuild}
      renderRow={(b) => {
        const st = classifyBuild(b, liveId);
        return (
          <BuildRow
            key={b.id}
            project={project}
            service={service}
            env={group}
            build={b}
            previous={previousSucceeded(builds, b)}
            repoUrl={repoUrl}
            status={st}
            duration={st === "running" ? "" : buildDurationLabel(b)}
            runningSince={st === "running" ? b.startedAt : undefined}
            isOpen={expanded === b.id}
            // A record of another branch: its log, not actions on this env.
            canDeploy={false}
            trigger={buildTrigger(b, builds)}
            onToggle={() => setExpanded(expanded === b.id ? null : b.id)}
            onNavigate={onNavigate}
          />
        );
      }}
    />
  ) : null;

  if (visible.length === 0 && blocked?.kind === "worker") {
    return <SharedImageCard project={project} env={env} source={blocked.source} health={health} />;
  }
  if (visible.length === 0) {
    const otherBranches = Array.from(new Set(builds.map((b) => b.branch ?? "—"))).filter((b) => b !== envBranch);
    // A staging copy starts on the image production runs: it is deployed
    // with no build of its own.
    const copiedTag = !liveCard && builds.length === 0 ? envImage?.tag : undefined;
    return (
      <div className="space-y-3">
        {liveCard}
        {copiedTag && <CopiedImageCard env={env} tag={copiedTag} health={health} />}
        <div className="rounded-xl border border-dashed border-[var(--border-default)] bg-[var(--bg-secondary)]/60 px-6 py-8 text-center">
          <p className="text-sm font-medium text-[var(--text-primary)]">
            {envBranch && builds.length > 0 ? (
              <>
                No builds on <span className="font-mono">{envBranch}</span> yet
              </>
            ) : copiedTag ? (
              "No builds of its own yet"
            ) : (
              "No deployments yet"
            )}
          </p>
          <p className="mx-auto mt-1 max-w-sm text-xs leading-relaxed text-[var(--text-secondary)]">
            {envBranch && builds.length > 0
              ? `This service has ${builds.length} build${builds.length === 1 ? "" : "s"} on ${otherBranches.slice(0, 3).join(", ")}${otherBranches.length > 3 ? ` and ${otherBranches.length - 3} more` : ""}, listed below. Push to ${envBranch} or click ${deployVerb}.`
              : copiedTag
                ? `It runs the image it was created with. Push${envBranch ? ` to ${envBranch}` : ""} or click ${deployVerb} to build its own version.`
                : "Nothing has been built yet. Add any variables the app needs, then deploy to build and ship the first version."}
          </p>
          {onDeploy && builds.length === 0 && (
            <Button size="sm" className="mt-4" onClick={onDeploy} disabled={deploying}>
              <Rocket className="h-3.5 w-3.5" />
              {deploying ? "Starting…" : deployVerb}
            </Button>
          )}
        </div>
        {otherBranchList}
      </div>
    );
  }

  return (
    <div className="space-y-4">
      {liveCard}
      {(history.length > 0 || revisions.length > 0) && (
        <section aria-labelledby="deploy-history-h" className="space-y-2">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <h3 id="deploy-history-h" className="text-xs font-medium text-[var(--text-secondary)]">
              History
              <span className="ml-1.5 font-normal text-[var(--text-tertiary)]">
                {/* The live build is the card above; "0 builds" beside it read as none. */}
                {[
                  history.length > 0 ? `${history.length}${live ? " other" : ""} build${history.length === 1 ? "" : "s"}` : "",
                  filter === "all" && revisions.length > 0
                    ? `${revisions.length} config change${revisions.length === 1 ? "" : "s"}`
                    : "",
                ]
                  .filter(Boolean)
                  .join(" · ")}
              </span>
            </h3>
            {revisions.length > 0 && (
              <Segmented size="sm" label="Show in history" options={FILTER_OPTIONS} value={filter} onChange={setFilter} />
            )}
          </div>
          {/* overflow-hidden trims the config-change rail where the list ends */}
          <ul className="space-y-2 overflow-hidden">
            {live && rolledBackFrom && (
              <RollbackMarker live={live} from={rolledBackFrom} at={env ? promotedIfLive(env) : undefined} onShowBuild={showBuild} />
            )}
            {shownTimeline.map((item) => {
              if (item.type === "revisions") {
                return (
                  <RevisionGroup
                    key={`revs-${item.revisions[0].id}`}
                    project={project}
                    revisions={item.revisions}
                    canRevert={canAll}
                    history={revisions}
                    outcome={outcome}
                  />
                );
              }
              if (item.type === "revision") {
                return (
                  <RevisionRow
                    key={`rev-${item.revision.id}`}
                    project={project}
                    revision={item.revision}
                    canRevert={canAll}
                    history={revisions}
                    outcome={outcome?.id === item.revision.id ? outcome.outcome : undefined}
                  />
                );
              }
              const b = item.build;
              const s = classifyBuild(b, liveId);
              return (
                <BuildRow
                  key={b.id}
                  project={project}
                  service={service}
                  env={group}
                  build={b}
                  previous={previousSucceeded(builds, b)}
                  newerThanLive={liveIdx >= 0 && builds.indexOf(b) < liveIdx}
                  liveBuild={live}
                  peekLog={peekIds.has(b.id)}
                  repoUrl={repoUrl}
                  status={s}
                  duration={s === "running" ? "" : buildDurationLabel(b)}
                  runningSince={s === "running" ? b.startedAt : undefined}
                  isOpen={expanded === b.id}
                  canDeploy={canDeploy}
                  pinActions={b.id === rollbackTargetId}
                  neverReady={neverReady(b)}
                  trigger={buildTrigger(b, builds)}
                  onToggle={() => setExpanded(expanded === b.id ? null : b.id)}
                  onNavigate={onNavigate}
                />
              );
            })}
          </ul>
          {timeline.length > shown && (
            <button
              type="button"
              onClick={() => setLimit(shown + HISTORY_PAGE)}
              className="w-full rounded-lg border border-[var(--border-subtle)] py-2 text-xs text-[var(--text-secondary)] hover:bg-[var(--bg-secondary)] hover:text-[var(--text-primary)]"
            >
              Show {Math.min(HISTORY_PAGE, timeline.length - shown)} more of {timeline.length - shown}
            </button>
          )}
        </section>
      )}
      {otherBranchList}
      {live && !firstDeploy && !rolledBackFrom && history.length === 0 && (
        <p className="text-xs text-[var(--text-tertiary)]">
          {buildRefLabel(live, 7)} is the only deployment so far.
        </p>
      )}
    </div>
  );
}

// SharedImageCard stands in for the build list of a worker: the image it
// runs and the service whose deploys change it.
function SharedImageCard({
  project,
  env,
  source,
  health,
}: {
  project: string;
  env?: KusoEnvironment;
  source?: string;
  health?: LiveHealth;
}) {
  const group = envGroupName(env);
  const tag = env?.spec?.image?.tag;
  const deployedAt = lastDeployedAt(env);
  const of = source ?? "another service";
  return (
    <section aria-label={`Deployment in ${group}`} className="rounded-lg border border-[var(--border-default)] bg-[var(--bg-secondary)] p-4">
      <p className="text-base font-semibold text-[var(--text-primary)]">
        {tag ? (
          <>
            Runs {of}&apos;s image <span className="font-mono font-normal">{tag.slice(0, 12)}</span>
          </>
        ) : (
          `Waiting for ${of}'s first build`
        )}
      </p>
      <p className="mt-1 text-sm text-[var(--text-secondary)]">
        {[health?.label, deployedAt && `rolled out ${relativeTime(deployedAt)}`].filter(Boolean).join(" · ")}
      </p>
      <p className="mt-3 text-sm text-[var(--text-secondary)]">
        This worker has no builds of its own: every deploy of {of} rolls it out too. To restart it on the same image, use Restart in the
        actions menu.
      </p>
      {source && (
        <Button
          size="sm"
          variant="secondary"
          className="mt-3"
          nativeButton={false}
          render={<Link href={servicePageHref(project, source, { env: group, tab: "deployments" })} />}
        >
          Deployments of {source}
        </Button>
      )}
    </section>
  );
}

function CopiedImageCard({ env, tag, health }: { env?: KusoEnvironment; tag: string; health?: LiveHealth }) {
  const deployedAt = lastDeployedAt(env);
  return (
    <section
      aria-label={`Deployment in ${envGroupName(env)}`}
      className="rounded-lg border border-[var(--border-default)] bg-[var(--bg-secondary)] p-4"
    >
      <p className="text-base font-semibold text-[var(--text-primary)]">
        Runs image <span className="font-mono font-normal">{tag.slice(0, 12)}</span>
      </p>
      <p className="mt-1 text-sm text-[var(--text-secondary)]">
        {[health?.label, deployedAt && `rolled out ${relativeTime(deployedAt)}`].filter(Boolean).join(" · ") || "Deployed"}
      </p>
    </section>
  );
}

const OTHER_BRANCH_PAGE = 10;

function OtherBranchBuilds({
  builds,
  defaultOpen,
  linkedBuild,
  renderRow,
}: {
  builds: DeployBuild[];
  defaultOpen: boolean;
  linkedBuild?: string;
  renderRow: (b: DeployBuild) => React.ReactNode;
}) {
  const [limit, setLimit] = useState(OTHER_BRANCH_PAGE);
  const linkedAt = builds.findIndex((b) => b.id === linkedBuild);
  const shown = Math.max(limit, linkedAt + 1);
  const branches = Array.from(new Set(builds.map((b) => b.branch || "—")));
  const failed = builds.filter((b) => (b.status ?? "").toLowerCase() === "failed").length;
  return (
    <details open={defaultOpen || linkedAt >= 0 || undefined} className="group/other space-y-2">
      <summary className="cursor-pointer select-none text-xs font-medium text-[var(--text-secondary)] hover:text-[var(--text-primary)]">
        Other branches
        <span className="ml-1.5 font-normal text-[var(--text-tertiary)]">
          {builds.length} build{builds.length === 1 ? "" : "s"}
          {failed > 0 ? ` · ${failed} failed` : ""} on {branches.slice(0, 3).join(", ")}
          {branches.length > 3 ? ` and ${branches.length - 3} more` : ""}
        </span>
      </summary>
      <ul className="mt-2 space-y-2">{builds.slice(0, shown).map(renderRow)}</ul>
      {builds.length > shown && (
        <button
          type="button"
          onClick={() => setLimit(shown + OTHER_BRANCH_PAGE)}
          className="w-full rounded-lg border border-[var(--border-subtle)] py-2 text-xs text-[var(--text-secondary)] hover:bg-[var(--bg-secondary)] hover:text-[var(--text-primary)]"
        >
          Show {Math.min(OTHER_BRANCH_PAGE, builds.length - shown)} more
        </button>
      )}
    </details>
  );
}

// RollbackMarker pins the rollback itself at the top of the history: it
// isn't a build, so it would otherwise only show on the live card.
function RollbackMarker({
  live,
  from,
  at,
  onShowBuild,
}: {
  live: DeployBuild;
  from: DeployBuild;
  at?: string;
  onShowBuild: (id: string) => void;
}) {
  const fromSha = buildRefLabel(from, 7) || from.id;
  return (
    <li className="flex flex-wrap items-center gap-x-2 gap-y-1 rounded-lg border border-[var(--border-default)] bg-[var(--bg-tertiary)] px-3 py-2 text-xs text-[var(--text-secondary)] sm:px-4">
      <Undo2 aria-hidden className="h-4 w-4 shrink-0 text-[var(--text-secondary)]" />
      <span className="min-w-0 flex-1 basis-40">
        <span className="font-medium text-[var(--text-primary)]">
          Rolled back to <span className="font-mono">{buildRefLabel(live, 7) || live.id}</span>
        </span>{" "}
        from{" "}
        <button
          type="button"
          onClick={() => onShowBuild(from.id)}
          className="font-mono text-[var(--text-primary)] underline-offset-2 hover:underline"
        >
          {fromSha}
        </button>
        {at && (
          <>
            {" · "}
            <time dateTime={at} title={new Date(at).toLocaleString()}>
              {relativeTime(at)}
            </time>
          </>
        )}
      </span>
      <StatusChip icon={Pin}>Pinned</StatusChip>
    </li>
  );
}

// podsComingUp: the first pods exist but aren't all ready yet (or none
// have been created). A crashloop is labelled as such and isn't this.
function podsComingUp(h?: LiveHealth): boolean {
  if (!h) return false;
  return h.label === "Not running" || (h.tone !== "ok" && / ready$/.test(h.label));
}

function recentlyFinished(b: DeployBuild, minutes: number): boolean {
  const t = Date.parse(b.finishedAt ?? "");
  return Number.isFinite(t) && Date.now() - t < minutes * 60_000;
}

// ImageDeploymentCard replaces the build history for services that deploy a
// registry image: there are no builds, so show the rollout itself
// (scheduled → image pulled → started → ready) from env state + pods.
function ImageDeploymentCard({
  project,
  service,
  env,
  url,
  openUrl,
  image,
  canDeploy,
  onNavigate,
}: {
  project: string;
  service: string;
  env?: KusoEnvironment;
  url?: string;
  openUrl?: string;
  image?: { repository?: string; tag?: string };
  canDeploy: boolean;
  onNavigate?: (tab: string, anchor?: string) => void;
}) {
  const envName = env?.metadata?.name;
  const envState = env?.status?.state;
  const silent = notListening(env?.status);
  const svc = useService(project, service);
  const group = envGroupName(env);
  // Same cache entry as useServicePods; polls faster until the rollout settles.
  const pods = useQuery({
    queryKey: ["pods", "service", project, service, envName ?? ""],
    queryFn: () => listServicePods(project, service, envName ?? ""),
    enabled: !!envName,
    refetchInterval: (q) => {
      const st = imageRolloutState(envState, (q.state.data?.pods ?? undefined) as RolloutPod[] | undefined, silent?.summary);
      return (st && st.status === "active") || envState === "deploying" ? 3_000 : IDLE_POLL_MS;
    },
  });
  const qc = useQueryClient();
  // Pods are read more often than the env: once they're all ready, ask for
  // the env's state so every surface turns "Live" together.
  const settling = envState === "deploying" && !!pods.data?.pods?.length && (pods.data.pods as RolloutPod[]).filter(isCurrentPod).every((p) => p.ready);
  useEffect(() => {
    if (!settling) return;
    const refresh = () => {
      void qc.invalidateQueries({ queryKey: ["projects", project, "envs"] });
      void qc.invalidateQueries({ queryKey: ["projects", project], exact: true });
    };
    refresh();
    const id = window.setInterval(refresh, 2_000);
    return () => window.clearInterval(id);
  }, [settling, qc, project]);
  const podList = pods.data ? ((pods.data.pods ?? []) as RolloutPod[]) : undefined;
  const inFlight = rolloutInFlight(env);
  const podState = imageRolloutState(envState, podList, silent?.summary, env?.status?.rolloutPending === "applying", !!inFlight);
  // The env already names the new tag, but the operator hasn't rolled it
  // into the pods yet: every ready pod still runs the previous image.
  const state: RolloutState | undefined =
    podState?.status === "done" && inFlight && !inFlight.failing
      ? {
          ...podState,
          step: "scheduling",
          status: "active",
          title: `Rolling out ${imageTag(inFlight.newImage) ?? "the new image"}`,
          detail: `${imageTag(inFlight.previousImage) ?? "The previous version"} ${stopsFirst(env?.spec.volumes) ? "stops before the new instance starts" : "keeps serving until the new instances are ready"}.`,
        }
      : podState;
  // An env rolled back on its own runs a different image than the service.
  const envImage = (env?.spec as { image?: { repository?: string; tag?: string } } | undefined)?.image;
  const shown = envImage?.repository ? envImage : image;
  const ref = shown?.repository ? `${shown.repository}:${shown.tag || "latest"}` : undefined;
  const deployedAt = lastDeployedAt(env);

  if (!state) {
    return pods.isError ? (
      <QueryErrorState what="instances" error={pods.error} onRetry={() => void pods.refetch()} />
    ) : (
      <Skeleton className="h-36 w-full rounded-lg" />
    );
  }
  const live = state.status === "done";
  const tone =
    state.status === "failed"
      ? "border-[var(--danger)]/45"
      : live
        ? "border-[var(--success)]/35"
        : "border-[var(--border-default)]";
  // The digest ready pods of the spec image resolved to. Pods of another
  // release (mid-rollout, or an old server that doesn't send image) give
  // none, so a digest is never pinned on a release it didn't come from.
  const runningImageID = (podList ?? [])
    .filter((p) => isCurrentPod(p) && p.ready && !!ref && (p as { image?: string }).image === ref)
    .map((p) => (p as { imageID?: string }).imageID ?? "")
    .find(Boolean);
  // Mid-rollout (failing or not), the older ReplicaSet's ready pods are
  // what's live; before the change is applied that's the server's word.
  const servingRef = inFlight
    ? ((podList ?? []).map((p) => ({ ...p, image: (p as { image?: string }).image })).find((p) => !isCurrentPod(p) && p.ready && !!p.image)
        ?.image ?? inFlight.previousImage)
    : undefined;

  return (
    <div className="space-y-4">
    {/* A failing rollout's card above already carries this rollout; a
        second "Rolling out" card with a spinner would contradict it. */}
    {envState !== "rollout_failing" && (
    <section aria-label={`Deployment in ${group}`} className={cn("rounded-lg border bg-[var(--bg-secondary)] p-4", tone)}>
      <div className="flex flex-wrap items-center gap-2 text-xs">
        <RolloutBadge state={state} />
        <span className="text-[var(--text-secondary)]">in {group}</span>
        {inFlight && podList ? (
          <span className="rounded-full border border-[var(--border-subtle)] px-2 py-0.5 text-[var(--text-secondary)]">
            {podServingSplit(podList, (env?.status?.replicas as { desired?: number } | undefined)?.desired)}
          </span>
        ) : state.total > 0 ? (
          <span className="rounded-full border border-[var(--border-subtle)] px-2 py-0.5 text-[var(--text-secondary)]">
            {state.ready}/{state.total} {state.total === 1 ? "instance" : "instances"} ready
          </span>
        ) : null}
        {live && deployedAt && (
          <time dateTime={deployedAt} title={new Date(deployedAt).toLocaleString()} className="text-[var(--text-tertiary)]">
            rolled out {relativeTime(deployedAt)}
          </time>
        )}
      </div>

      <p className="mt-3 text-base font-semibold text-[var(--text-primary)]">{state.title}</p>
      {state.detail && <p className="mt-0.5 break-words text-sm text-[var(--text-secondary)]">{state.detail}</p>}

      {ref && (
        <div className="mt-3 flex min-w-0 items-center gap-1 text-xs text-[var(--text-secondary)]">
          <span className="shrink-0">Image</span>
          <span className="min-w-0 truncate font-mono text-[var(--text-primary)]" title={ref}>
            {ref}
          </span>
          <CopyButton value={ref} label="Copy image reference" size="xs" />
        </div>
      )}

      {(state.status === "active" || state.status === "failed") && <RolloutSteps state={state} />}
      {silent && (state.status === "active" || state.status === "failed") && onNavigate && (
        <Button
          size="sm"
          className="mt-3"
          onClick={() => {
            const port = silent.listeningPort;
            if (port && svc.data && canDeploy) stagePort({ project, service, svc: svc.data, port });
            else onNavigate("settings", "net-port");
          }}
        >
          {silent.listeningPort ? `Change port to ${silent.listeningPort}` : "Change port"}
        </Button>
      )}
      {state.tooBig && onNavigate && (
        <Button size="sm" variant="secondary" className="mt-3" onClick={() => onNavigate("settings", "scale")}>
          Use a smaller size
        </Button>
      )}
      {state.status === "failed" && state.step === "starting" && !silent && (
        <CrashDiagnosis project={project} service={service} envName={envName} onNavigate={onNavigate} className="mt-4" />
      )}

      {live && url && (
        <div className="mt-3 flex min-w-0 items-center gap-1 rounded-md border border-[var(--border-subtle)] bg-[var(--bg-primary)] py-1 pl-2.5 pr-1">
          <a href={openUrl} target="_blank" rel="noreferrer" className="min-w-0 flex-1 truncate font-mono text-xs text-[var(--text-primary)] hover:underline">
            {url.replace(/^https?:\/\//, "")}
          </a>
          <CopyButton value={url} label="Copy URL" size="xs" />
          <a
            href={openUrl}
            target="_blank"
            rel="noreferrer"
            aria-label="Open in new tab"
            className="inline-flex h-6 w-6 items-center justify-center rounded text-[var(--text-tertiary)] hover:bg-[var(--bg-tertiary)] hover:text-[var(--text-primary)]"
          >
            <ExternalLink className="h-3.5 w-3.5" />
          </a>
        </div>
      )}
    </section>
    )}
    <ImageReleaseHistory
      project={project}
      service={service}
      env={env}
      image={shown}
      rollout={state}
      runningImageID={runningImageID}
      servingRef={servingRef}
      canDeploy={canDeploy}
    />
    </div>
  );
}

const RELEASE_OUTCOME: Record<RolloutState["status"], { label: string; dot: string }> = {
  done: { label: "Live", dot: "bg-[var(--success)]" },
  active: { label: "Rolling out", dot: "bg-[var(--info)]" },
  failed: { label: "Rollout stuck", dot: "bg-[var(--danger)]" },
  idle: { label: "Current", dot: "bg-[var(--text-tertiary)]" },
};

const SERVING_PREVIOUS = { label: "Serving · previous version", dot: "bg-[var(--success)]" };

// ImageReleaseHistory is the release list for runtime=image services: one
// row per saved image tag (from service revisions), with the other config
// changes interleaved under "All changes". Rolling back replays the
// revision that set that tag.
function ImageReleaseHistory({
  project,
  service,
  env,
  image,
  rollout,
  runningImageID,
  servingRef,
  canDeploy,
}: {
  project: string;
  service: string;
  env?: KusoEnvironment;
  image?: { repository?: string; tag?: string };
  rollout: RolloutState;
  runningImageID?: string;
  // The image the previous version's pods run while a rollout fails.
  servingRef?: string;
  canDeploy: boolean;
}) {
  const envCRName = env?.metadata?.name;
  const serviceRevs = useRevisions(project, "service", service);
  const envRevs = useRevisions(project, "environment", envCRName ? envRevisionName(project, envCRName) : undefined);
  const [filter, setFilter] = useHistoryFilter();
  const [limit, setLimit] = useState(HISTORY_PAGE);
  // Between a sent revert and its pods coming up, the reverted-to release
  // is on its way, not stuck.
  const reverting = useReverting(project, service, env?.status?.state === "rollout_failing");
  const canAll = useCanChangeService(project, service) && canDeploy;
  // Access to one environment doesn't cover what all of them share; the
  // environment's own history is still there.
  const hidden = serviceRevs.isError && classifyError(serviceRevs.error) === "forbidden" && envRevs.isSuccess;

  if (serviceRevs.isPending) return <Skeleton className="h-16 w-full rounded-lg" />;
  if (serviceRevs.isError && !hidden) {
    return <QueryErrorState what="release history" error={serviceRevs.error} onRetry={() => void serviceRevs.refetch()} />;
  }
  // Env revisions carry this env's own image rollbacks.
  const revs = releaseRevisionsFor(serviceRevs.data ?? [], envRevs.data ?? [], {
    // The env the service's own image belongs to: production, or an
    // env-group copy's only env.
    primary: !env || envGroupName(env) === "production" || env.metadata.name === `${env.spec.service}-production`,
    ownImage: !!env?.metadata.annotations?.[OWN_IMAGE_ANNOTATION],
  });
  const { releases: all, other: config } = imageReleases(mergeVarSets(revs), image);
  const live = liveImagesOf(env?.metadata?.annotations);
  // A release that never became ready stays its own row: folding it into
  // "N earlier switches" after a rollback would hide the failure.
  const releases = collapseFlipFlops(all, (r) => neverRan(r, live));
  const group = envGroupName(env);
  const outcome = configRolloutOutcome(revs, env);
  // interleaveTimeline orders "builds" by startedAt; a release is placed by
  // the time its tag was saved.
  const items = releases.map((r) => ({ ...r, startedAt: r.revision.createdAt }));
  // Image rows lead; any run of config changes between them folds.
  const timeline = groupRevisionRuns(interleaveTimeline(items, filter === "builds" ? [] : config), 2);
  const shown = timeline.slice(0, limit);
  const currentRef = image?.repository ? imageRef(image.repository, image.tag) : "";
  // While the newest image rolls out (or fails to), the release before it
  // still serves; it isn't "replaced" yet. Without pod info, the newest
  // other image is the best reading.
  const inFlight = rolloutInFlight(env);
  // A rollout that moves no image (a variable, a setting) is about the
  // config: this release is the one serving on both sides of it.
  const configOnly = !!inFlight?.newImage && inFlight.newImage === inFlight.previousImage;
  const servingId =
    inFlight && !configOnly
      ? releases.find((r) => !r.current && (servingRef ? r.ref === servingRef : r.ref !== currentRef))?.revision.id
      : undefined;

  if (releases.length === 0 && config.length === 0) {
    return (
      <p className="text-xs text-[var(--text-tertiary)]">
        No image changes recorded yet. Each new tag you save shows up here with a one-click rollback.
      </p>
    );
  }

  return (
    <section aria-labelledby="image-history-h" className="space-y-2">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h3 id="image-history-h" className="text-xs font-medium text-[var(--text-secondary)]">
          Releases
          <span className="ml-1.5 font-normal text-[var(--text-tertiary)]">
            {all.length} image change{all.length === 1 ? "" : "s"}
            {filter === "all" && config.length > 0
              ? ` · ${config.length} config change${config.length === 1 ? "" : "s"}`
              : ""}
          </span>
        </h3>
        {config.length > 0 && (
          <Segmented
            size="sm"
            label="Show in history"
            options={[
              { value: "builds", label: "Releases" },
              { value: "all", label: "All changes", title: "Image releases plus config changes (variables, scale, settings)" },
            ]}
            value={filter}
            onChange={setFilter}
          />
        )}
      </div>
      <ul className="space-y-2 overflow-hidden">
        {shown.map((item) => {
          if (item.type === "revisions") {
            return (
              <RevisionGroup
                key={`revs-${item.revisions[0].id}`}
                project={project}
                revisions={item.revisions}
                canRevert={canAll}
                history={config}
                outcome={outcome}
              />
            );
          }
          if (item.type === "revision") {
            return (
              <RevisionRow
                key={`rev-${item.revision.id}`}
                project={project}
                revision={item.revision}
                canRevert={canAll}
                history={config}
                outcome={outcome?.id === item.revision.id ? outcome.outcome : undefined}
              />
            );
          }
          const r = item.build;
          return (
            <ImageReleaseRow
              key={r.revision.id}
              project={project}
              release={r}
              outcome={
                r.current
                  ? reverting
                    ? RELEASE_OUTCOME.active
                    : configOnly
                      ? RELEASE_OUTCOME.done
                      : RELEASE_OUTCOME[rollout.status]
                  : r.revision.id === servingId
                    ? SERVING_PREVIOUS
                    : undefined
              }
              digest={r.current ? shortDigest(runningImageID) : ""}
              canRollBack={canDeploy && !r.current && r.ref !== currentRef}
              neverRan={neverRan(r, live)}
              neverRanOf={(f) => neverRan(f, live)}
              envGroup={group}
            />
          );
        })}
      </ul>
      {timeline.length > limit && (
        <button
          type="button"
          onClick={() => setLimit((l) => l + HISTORY_PAGE)}
          className="w-full rounded-lg border border-[var(--border-subtle)] py-2 text-xs text-[var(--text-secondary)] hover:bg-[var(--bg-secondary)] hover:text-[var(--text-primary)]"
        >
          Show {Math.min(HISTORY_PAGE, timeline.length - limit)} more of {timeline.length - limit}
        </button>
      )}
    </section>
  );
}

function ImageReleaseRow({
  project,
  release,
  outcome,
  digest,
  canRollBack,
  neverRan,
  neverRanOf,
  envGroup,
}: {
  project: string;
  release: ImageRelease;
  outcome?: { label: string; dot: string };
  digest: string;
  canRollBack: boolean;
  // The image never reached a ready rollout in this env.
  neverRan: boolean;
  neverRanOf: (r: ImageRelease) => boolean;
  envGroup: string;
}) {
  const [confirm, setConfirm] = useState(false);
  const [allEnvs, setAllEnvs] = useState(false);
  const revert = useRevertRevision(project);
  const { revision } = release;
  // Only a service revision can move every env; an env's own rollback row
  // belongs to that env.
  // An environment revision's name is the env ("web-production"), not a
  // service: looking it up as one was a 404 on every service page.
  const canAll = useCanChangeService(project, revision.kind === "service" ? revision.name : "");
  const canScopeAll = revision.kind === "service" && canAll;
  const onConfirm = () =>
    revert.mutate(
      { id: revision.id, env: canScopeAll && allEnvs ? undefined : envGroup },
      {
        onSuccess: (res) => {
          if (!allEnvs && res.kind === "service") {
            toast.success(`Rolling back to ${release.ref}`, {
              description: "This server can't scope a rollback to one environment, so every environment rolls.",
            });
          } else {
            toast.success(`Rolling ${allEnvs ? "every environment" : envGroup} back to ${release.ref}`);
          }
        },
        onError: (e) => toastError(e, "Rollback failed"),
        onSettled: () => {
          setConfirm(false);
          setAllEnvs(false);
        },
      },
    );
  return (
    <li
      className={cn(
        "flex flex-wrap items-center gap-x-3 gap-y-1.5 rounded-lg border px-3 py-2.5 sm:px-4",
        release.current ? "border-[var(--border-default)] bg-[var(--bg-secondary)]" : "border-[var(--border-subtle)]",
      )}
    >
      <div className="min-w-0 flex-1 basis-52">
        <div className="flex min-w-0 items-center gap-2">
          <span className="min-w-0 truncate font-mono text-[13px] text-[var(--text-primary)]" title={release.ref}>
            {release.ref}
          </span>
          <CopyButton value={release.ref} label="Copy image reference" size="xs" />
        </div>
        <p className="mt-0.5 flex flex-wrap items-center gap-x-1.5 text-xs text-[var(--text-tertiary)]">
          {outcome ? (
            <span className="inline-flex items-center gap-1.5 text-[var(--text-secondary)]">
              <span aria-hidden className={cn("h-1.5 w-1.5 rounded-full", outcome.dot)} />
              {outcome.label}
            </span>
          ) : neverRan ? (
            <span className="inline-flex items-center gap-1.5 text-[var(--text-secondary)]">
              <span aria-hidden className="h-1.5 w-1.5 rounded-full bg-[var(--danger)]" />
              Never became ready
            </span>
          ) : (
            <span>Replaced</span>
          )}
          <span>· {releaseWhy(release)}</span>
          <span>
            ·{" "}
            <time dateTime={revision.createdAt} title={new Date(revision.createdAt).toLocaleString()}>
              {relativeTime(revision.createdAt)}
            </time>
          </span>
          {digest && (
            <span className="font-mono" title="Digest the running instances pulled">
              · {digest}
            </span>
          )}
        </p>
      </div>
      {canRollBack && !neverRan && (
        <Button
          size="sm"
          variant="secondary"
          onClick={() => setConfirm(true)}
          disabled={revert.isPending}
        >
          <Undo2 className="h-3.5 w-3.5" />
          Roll back to this image
        </Button>
      )}
      {release.folded && release.folded.length > 0 && (
        <details className="w-full text-xs text-[var(--text-tertiary)]">
          <summary className="cursor-pointer select-none text-[var(--text-secondary)] hover:text-[var(--text-primary)]">
            {release.folded.length} earlier switch{release.folded.length === 1 ? "" : "es"} between{" "}
            <span className="font-mono">{release.tag}</span> and{" "}
            <span className="font-mono">{release.folded[0].tag}</span>
          </summary>
          <ul className="mt-1.5 space-y-1 pl-3">
            {release.folded.map((f) => (
              <li key={f.revision.id}>
                <span className="font-mono text-[var(--text-secondary)]">{f.tag}</span>
                {neverRanOf(f) ? " · never became ready" : ""} · {releaseWhy(f)} ·{" "}
                <time dateTime={f.revision.createdAt} title={new Date(f.revision.createdAt).toLocaleString()}>
                  {relativeTime(f.revision.createdAt)}
                </time>
              </li>
            ))}
          </ul>
        </details>
      )}
      <ConfirmDialog
        open={confirm}
        title={`Roll back to ${release.tag}?`}
        destructive={false}
        confirmLabel="Roll back"
        body={
          <div className="space-y-3">
            <p>
              Sets {allEnvs ? "every environment of this service" : <strong>{envGroup}</strong>} to{" "}
              <span className="font-mono">{release.ref}</span> and restarts it.
              {allEnvs ? "" : " Other environments keep the image they run."} A release hook, if configured, runs first.
            </p>
            {canScopeAll && (
              <label className="flex items-start gap-2 text-sm text-[var(--text-secondary)]">
                <input
                  type="checkbox"
                  className="mt-0.5"
                  checked={allEnvs}
                  onChange={(e) => setAllEnvs(e.target.checked)}
                />
                <span>
                  All environments
                  <span className="block text-xs text-[var(--text-tertiary)]">Sets the service&apos;s image, so every environment rolls.</span>
                </span>
              </label>
            )}
          </div>
        }
        pending={revert.isPending}
        onConfirm={onConfirm}
        onCancel={() => setConfirm(false)}
      />
    </li>
  );
}

// releaseWhy: who changed the image and how ("rolled back by admin").
function releaseWhy(r: ImageRelease): string {
  const by = r.revision.actor ? ` by ${r.revision.actor}` : "";
  switch (r.source) {
    case "rollback":
      return `rolled back${by}`;
    case "create":
      return `first image${by}`;
    case "promotion":
      return `promoted from ${r.from}${by}`;
    default:
      return `tag set${by}`;
  }
}

function RolloutBadge({ state }: { state: RolloutState }) {
  if (state.status === "done") {
    return (
      <span className="inline-flex items-center gap-1.5 font-medium text-[var(--success)]">
        <span className="h-2 w-2 rounded-full bg-[var(--success)]" />
        Live
      </span>
    );
  }
  if (state.status === "failed") {
    return (
      <span className="inline-flex items-center gap-1.5 font-medium text-[var(--danger)]">
        <span className="h-2 w-2 rounded-full bg-[var(--danger)]" />
        Rollout stuck
      </span>
    );
  }
  if (state.status === "idle") {
    return (
      <span className="inline-flex items-center gap-1.5 font-medium text-[var(--text-primary)]">
        <span className="h-2 w-2 rounded-full bg-[var(--text-tertiary)]" />
        {state.title}
      </span>
    );
  }
  return (
    <span className="inline-flex items-center gap-1.5 font-medium text-[var(--info)]">
      <Loader2 className="h-3 w-3 motion-safe:animate-spin" aria-hidden />
      Rolling out
    </span>
  );
}

function RolloutSteps({ state }: { state: RolloutState }) {
  const current = ROLLOUT_STEPS.findIndex((s) => s.step === state.step);
  return (
    <ol className="mt-4 grid grid-cols-4 gap-1.5 sm:gap-2" aria-label="Rollout progress">
      {ROLLOUT_STEPS.map((s, i) => {
        const done = i < current || (i === current && state.status === "done");
        const failed = i === current && state.status === "failed";
        const active = i === current && state.status === "active";
        return (
          <li key={s.step} className="min-w-0" aria-current={i === current ? "step" : undefined}>
            <div
              className={cn(
                "h-1 rounded-full",
                done ? "bg-[var(--success)]" : failed ? "bg-[var(--danger)]" : active ? "bg-[var(--info)]" : "bg-[var(--border-default)]",
              )}
            />
            <div
              className={cn(
                "mt-1.5 flex items-start gap-1 text-xs leading-tight",
                done || active || failed ? "text-[var(--text-primary)]" : "text-[var(--text-tertiary)]",
              )}
            >
              {done ? (
                <Check className="mt-px h-3 w-3 shrink-0 text-[var(--success)]" aria-hidden />
              ) : failed ? (
                <X className="h-3 w-3 shrink-0 text-[var(--danger)]" aria-hidden />
              ) : active ? (
                <Loader2 className="h-3 w-3 shrink-0 text-[var(--info)] motion-safe:animate-spin" aria-hidden />
              ) : null}
              <span className="min-w-0">{s.label}</span>
            </div>
          </li>
        );
      })}
    </ol>
  );
}
