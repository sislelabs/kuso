"use client";

import { useEffect, useState } from "react";
import Link from "next/link";
import { Github, GitBranch, Info, PauseCircle, X } from "lucide-react";
import { useRouteParams } from "@/lib/dynamic-params";
import type { KusoServiceSpec } from "@/types/projects";
import { githubRepoSlug } from "@/features/builds";
import { useRepoAccess, useSetupStatus, type RepoAccess } from "@/features/github";
import { Button } from "@/components/ui/button";
import { Perms, useCan } from "@/features/auth";

export type PushDeploy =
  | { on: true; repo: string; branch: string; watchPaths: string[] }
  | { on: false; paused: true; repo: string; branch: string }
  // The App or repo-access check hasn't answered yet.
  | { on: false; paused?: false; checking: true }
  // The check failed or the viewer may not run it: neither on nor off.
  | { on: false; paused?: false; unknown: true; repo: string; branch: string }
  | {
      on: false;
      paused?: false;
      reason: string;
      hint: string;
      action?: { label: string; tab: string; anchor?: string };
      // The cause is instance-wide (no GitHub App), the same for every
      // service: the notice shows once per project and can be dismissed.
      instanceWide?: boolean;
    };

// pushDeployState answers "will a git push deploy this env?" from what the
// server's push dispatcher checks: a GitHub repo on the service (or the
// project default), the instance's GitHub App, and a buildable runtime.
// Besides those, spec.autoDeployPaused is the per-service pause switch.
export function pushDeployState({
  spec,
  projectRepoUrl,
  envBranch,
  githubConfigured,
  repoAccess,
}: {
  spec: KusoServiceSpec | undefined;
  projectRepoUrl?: string;
  envBranch?: string;
  githubConfigured: boolean | undefined;
  // Whether the App can see the repository: without it no push event comes.
  repoAccess: RepoAccess;
}): PushDeploy | null {
  if (!spec) return null;
  if (spec.runtime === "image") {
    return {
      on: false,
      reason: "This service runs a pre-built image, so pushes don't deploy it.",
      hint: "Saving a new image tag rolls out that version.",
      action: { label: "Change the image tag", tab: "settings", anchor: "build" },
    };
  }
  if (spec.runtime === "worker" && spec.fromService) {
    return {
      on: false,
      reason: `This worker reuses ${spec.fromService}'s image.`,
      hint: `It redeploys whenever ${spec.fromService} does.`,
    };
  }
  const repoUrl = spec.repo?.url || projectRepoUrl;
  if (!repoUrl) {
    return {
      on: false,
      reason: "No repository connected, so pushes can't deploy.",
      hint: "",
      action: { label: "Connect a repository", tab: "settings", anchor: "source" },
    };
  }
  const slug = githubRepoSlug(repoUrl);
  if (!slug) {
    return {
      on: false,
      reason: "The repository isn't on GitHub, so pushes don't trigger deploys.",
      hint: "Redeploy by hand, or call the deploy hook (Settings → Deploy) from your CI.",
    };
  }
  const branch = envBranch || spec.repo?.defaultBranch || "main";
  // An explicit pause is the user's own switch: show it (with Resume) even
  // when something else would also stop pushes.
  if (spec.autoDeployPaused) return { on: false, paused: true, repo: slug, branch };
  if (githubConfigured === false) {
    return {
      on: false,
      reason: "The GitHub App isn't set up on this instance, so pushes don't reach kuso.",
      hint: "An admin can connect it under Settings → GitHub.",
      instanceWide: true,
    };
  }
  if (repoAccess === "pending") return { on: false, checking: true };
  if (githubConfigured !== true || repoAccess === "unknown") return { on: false, unknown: true, repo: slug, branch };
  if (repoAccess === "none") {
    return {
      on: false,
      reason: `kuso's GitHub App isn't installed for ${slug}, so pushes don't start builds.`,
      hint: "Install it on the repository, or call the deploy hook from your CI.",
      action: { label: "Deploy hook", tab: "settings", anchor: "deploy" },
    };
  }
  // Only a confirmed App and repo access say pushes deploy. A caller who
  // can't read the GitHub setup (editors, viewers) gets no claim at all.
  if (githubConfigured !== true || repoAccess !== "ok") return null;
  return { on: true, repo: slug, branch, watchPaths: spec.watchPaths ?? [] };
}

// usePushRepoAccess is pushDeployState's repoAccess for a service. While
// the App setup check is still loading it is "pending", not "unknown".
export function usePushRepoAccess(
  spec: KusoServiceSpec | undefined,
  projectRepoUrl: string | undefined,
  githubConfigured: boolean | undefined,
): RepoAccess {
  const setup = useSetupStatus();
  const url = spec?.repo?.url || projectRepoUrl;
  const slug = spec && spec.runtime !== "image" && url ? githubRepoSlug(url) : null;
  const access = useRepoAccess(slug, spec?.github?.installationId ?? 0, githubConfigured === true);
  return githubConfigured === undefined && setup.isPending ? "pending" : access;
}

// isPushDeployLine: states shown as the one line under the Deployments
// heading; the rest get a box of their own.
export function isPushDeployLine(state: PushDeploy): boolean {
  return state.on || "checking" in state || "unknown" in state;
}

// autoDeploySwitchCopy is the settings switch's word and reason for the
// same state the Deployments banner shows, so "Enabled" never sits next
// to a banner saying pushes can't deploy.
export function autoDeploySwitchCopy(state: PushDeploy): { label: string; blocked?: string; unverified?: string } {
  if (state.on) return { label: "Enabled" };
  if (state.paused) return { label: "Paused" };
  if ("checking" in state) return { label: "Enabled", unverified: "Checking whether pushes reach kuso…" };
  if ("unknown" in state) return { label: "Enabled", unverified: "Couldn't check whether pushes reach kuso, so a push may not deploy." };
  if (state.instanceWide) {
    return {
      label: "Enabled · blocked",
      blocked: "Blocked: connect the GitHub App (Settings → GitHub) so pushes reach kuso.",
    };
  }
  return { label: "Enabled · blocked", blocked: state.reason };
}

export function AutoDeployBanner({
  state,
  onNavigate,
  onResume,
  resuming,
}: {
  state: PushDeploy;
  onNavigate?: (tab: string, anchor?: string) => void;
  // Omitted when the viewer can't edit the service.
  onResume?: () => void;
  resuming?: boolean;
}) {
  if (state.on) {
    return (
      <p className="flex flex-wrap items-center gap-x-1.5 gap-y-0.5 text-xs text-[var(--text-secondary)]">
        <GitBranch aria-hidden className="h-3.5 w-3.5 text-[var(--text-tertiary)]" />
        Pushes to <span className="font-mono text-[var(--text-primary)]">{state.branch}</span> on{" "}
        <span className="font-mono text-[var(--text-primary)]">{state.repo}</span> deploy automatically
        {state.watchPaths.length > 0 && (
          <span title={state.watchPaths.join(", ")}>
            {" "}
            when they touch <span className="font-mono text-[var(--text-primary)]">{state.watchPaths[0]}</span>
            {state.watchPaths.length > 1 ? ` (+${state.watchPaths.length - 1})` : ""}
          </span>
        )}
        .
      </p>
    );
  }
  if ("checking" in state) {
    // Holds the one-line height so the answer doesn't push the page down.
    return <p aria-hidden className="h-4 text-xs" />;
  }
  if ("unknown" in state) {
    return (
      <p className="flex flex-wrap items-center gap-x-1.5 gap-y-0.5 text-xs text-[var(--text-secondary)]">
        <Info aria-hidden className="h-3.5 w-3.5 text-[var(--text-tertiary)]" />
        Couldn&apos;t check whether pushes to <span className="font-mono text-[var(--text-primary)]">{state.branch}</span> on{" "}
        <span className="font-mono text-[var(--text-primary)]">{state.repo}</span> deploy automatically.
      </p>
    );
  }
  if (state.paused) {
    return (
      <div
        role="note"
        className="flex flex-wrap items-center gap-x-3 gap-y-2 rounded-lg border border-[var(--warning)]/40 bg-[var(--warning-subtle)] px-3 py-2.5 text-sm"
      >
        <PauseCircle aria-hidden className="h-4 w-4 shrink-0 text-[var(--warning)]" />
        <div className="min-w-0 flex-1 basis-52">
          <p className="font-medium text-[var(--text-primary)]">Auto-deploy paused</p>
          <p className="mt-0.5 text-xs leading-relaxed text-[var(--text-secondary)]">
            Pushes to <span className="font-mono">{state.branch}</span> on <span className="font-mono">{state.repo}</span>{" "}
            don&apos;t build this service. Manual deploys still work.
          </p>
        </div>
        {onResume && (
          <Button size="sm" variant="secondary" onClick={onResume} disabled={resuming}>
            {resuming ? "Resuming…" : "Resume"}
          </Button>
        )}
      </div>
    );
  }
  if (state.instanceWide) return <InstanceWideNotice reason={state.reason} hint={state.hint} />;
  const action = state.action;
  return (
    <div
      role="note"
      className="flex items-start gap-2.5 rounded-lg border border-[var(--info)]/35 bg-[var(--info-subtle)] px-3 py-2.5 text-sm"
    >
      <Info aria-hidden className="mt-0.5 h-4 w-4 shrink-0 text-[var(--info)]" />
      <div className="min-w-0">
        <p className="font-medium text-[var(--text-primary)]">Auto-deploy is off</p>
        <p className="mt-0.5 text-xs leading-relaxed text-[var(--text-secondary)]">
          {state.reason} {state.hint}
          {action && onNavigate && (
            <>
              {" "}
              <button
                type="button"
                onClick={() => onNavigate(action.tab, action.anchor)}
                className="font-medium text-[var(--text-primary)] underline underline-offset-2 hover:text-[var(--link)]"
              >
                {action.label}
              </button>
            </>
          )}
        </p>
      </div>
    </div>
  );
}

const NOTICE_KEY = (project: string) => `kuso:instance-notice:github-app:${project}`;

const GITHUB_SETTINGS = "/settings/github";

// InstanceWideNotice is the "no GitHub App" notice. Every service in the
// project has the same cause, so the full box shows on the first service
// it's seen on; elsewhere it's one quiet line, and once dismissed (from
// either) it's gone for the whole project. Admins get the fix in place.
function InstanceWideNotice({ reason, hint }: { reason: string; hint: string }) {
  const canConnect = useCan(Perms.SettingsAdmin);
  const { project = "", service: routeService = "" } = useRouteParams<{ project: string; service: string }>([
    "project",
    "service",
  ]);
  const [seen, setSeen] = useState<string | null | undefined>(undefined);
  const [service, setService] = useState(routeService);
  useEffect(() => {
    if (!project) return;
    // The canvas peek carries the service in ?service=, not the path.
    const service = routeService || new URLSearchParams(window.location.search).get("service") || "";
    setService(service);
    try {
      const v = window.localStorage.getItem(NOTICE_KEY(project));
      if (!v && service) window.localStorage.setItem(NOTICE_KEY(project), service);
      setSeen(v || service || null);
    } catch {
      setSeen(null);
    }
  }, [project, routeService]);
  if (seen === undefined || seen === "dismissed") return null;
  const dismiss = () => {
    setSeen("dismissed");
    try {
      window.localStorage.setItem(NOTICE_KEY(project), "dismissed");
    } catch {
      // Storage blocked: it shows again on the next visit.
    }
  };
  const dismissButton = (className: string) => (
    <button
      type="button"
      onClick={dismiss}
      aria-label="Dismiss for this project"
      title="Dismiss for this project"
      className={`inline-flex shrink-0 items-center justify-center rounded text-[var(--text-tertiary)] hover:bg-[var(--bg-tertiary)] hover:text-[var(--text-primary)] ${className}`}
    >
      <X className="h-4 w-4" />
    </button>
  );
  if (seen && service && seen !== service) {
    return (
      <p className="flex flex-wrap items-center gap-x-1.5 gap-y-0.5 text-xs text-[var(--text-secondary)]">
        <Info aria-hidden className="h-3.5 w-3.5 text-[var(--text-tertiary)]" />
        Auto-deploy is off: the GitHub App isn&apos;t set up on this instance.
        {canConnect && (
          <Link href={GITHUB_SETTINGS} className="font-medium text-[var(--text-primary)] underline underline-offset-2 hover:text-[var(--link)]">
            Connect GitHub
          </Link>
        )}
        {dismissButton("h-6 w-6")}
      </p>
    );
  }
  return (
    <div
      role="note"
      className="flex items-start gap-2.5 rounded-lg border border-[var(--info)]/35 bg-[var(--info-subtle)] px-3 py-2.5 text-sm"
    >
      <Info aria-hidden className="mt-0.5 h-4 w-4 shrink-0 text-[var(--info)]" />
      <div className="min-w-0 flex-1">
        <p className="font-medium text-[var(--text-primary)]">Auto-deploy is off</p>
        <p className="mt-0.5 text-xs leading-relaxed text-[var(--text-secondary)]">
          {reason} {canConnect ? "" : `${hint} `}This applies to every service in the project.
        </p>
        {canConnect && (
          <Button size="sm" variant="secondary" className="mt-2" render={<Link href={GITHUB_SETTINGS} />} nativeButton={false}>
            <Github aria-hidden className="h-3.5 w-3.5" />
            Connect GitHub
          </Button>
        )}
      </div>
      {dismissButton("-mr-1 -mt-0.5 h-7 w-7")}
    </div>
  );
}
