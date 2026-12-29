"use client";

import { AlertTriangle, X } from "lucide-react";
import { useState } from "react";
import { AnsiText } from "@/components/logs/AnsiText";

// FailureKind mirrors the server-side internal/failures.Kind enum.
// Stable strings — adding a new kind here means adding the matching
// case in COPY below; unknown kinds fall through to the generic copy
// so a server that ships a new kind ahead of the web bundle still
// renders something coherent.
export type FailureKind =
  | "generic"
  | "missing_env"
  | "oom"
  | "crash_loop"
  | "image_pull_failed"
  | "port_conflict"
  | "healthcheck_failed"
  | "build_command_failed"
  // Build-time (pre-image) kinds. These come from the build log, not a
  // running pod, and most carry a server-computed Remediation with a
  // copy-pasteable fix — see the `remediation` prop.
  | "dockerfile_missing_copy"
  | "lockfile_drift"
  | "missing_build_arg"
  | "dependency_resolution"
  | "dockerfile_not_found"
  | "build_oom"
  | "registry_auth"
  | "registry_unreachable"
  | "build_daemon_lost"
  | "build_interrupted"
  | "build_path_not_found"
  | "clone_ref_missing"
  | "clone_unreachable"
  | "release_failed"
  | "missing_capability"
  | "migration_lock"
  | "wrong_arch"
  | "vuln-blocked";

interface CopyPair {
  // headline reads as the bold first line ("Build crashed: missing env
  // var."); body is the actionable hint underneath ("Add it below or
  // paste a ${{ addon.KEY }} reference.").
  headline: string;
  body: string;
  // Optional in-overlay jump rendered as a link under the body.
  action?: { label: string; tab: string; anchor?: string };
}

const COPY: Record<FailureKind, CopyPair> = {
  missing_env: {
    headline: "A variable the app needs isn't set.",
    body: "Set it below, or add the database that provides it and kuso wires it in.",
  },
  oom: {
    headline: "The app ran out of memory and was stopped.",
    body: "Pick a bigger size in Settings → Scale and sleep, or check the logs for a leak.",
    action: { label: "Open Settings → Scale and sleep", tab: "settings", anchor: "scale" },
  },
  crash_loop: {
    headline: "The app crashes on start and keeps restarting.",
    body: "The last lines it printed before each restart usually say why.",
    action: { label: "Open logs", tab: "logs" },
  },
  image_pull_failed: {
    headline: "Can't download the app's image.",
    body: "Check the image name and tag, and the registry login if it's private.",
  },
  port_conflict: {
    headline: "The app's port is already in use.",
    body: "Something else in the app is listening on the port this service is set to.",
  },
  healthcheck_failed: {
    headline: "Health check failing.",
    body: "The app isn't answering its health check. Check how long it takes to start, and the health check path and port.",
    action: { label: "Open Settings → Health check", tab: "settings", anchor: "healthcheck" },
  },
  build_command_failed: {
    headline: "Build command exited non-zero.",
    body: "See the build log below — the failing step is the last command before the non-zero exit.",
  },
  dockerfile_missing_copy: {
    headline: "A COPY in the Dockerfile referenced a missing path.",
    body: "The file isn't in the build context — check .dockerignore and the build path in Settings → Source.",
  },
  lockfile_drift: {
    headline: "Lockfile is out of sync with the manifest.",
    body: "The install ran with a frozen lockfile. Re-run the install locally, commit the updated lockfile, and push.",
  },
  missing_build_arg: {
    headline: "Build needed an ARG that wasn't provided.",
    body: "Add it as a build arg in Settings → Build, or give it a default in the Dockerfile.",
  },
  dependency_resolution: {
    headline: "A dependency couldn't be resolved.",
    body: "The package or version doesn't exist, or the registry was unreachable. Check the failing package in the log below.",
  },
  dockerfile_not_found: {
    headline: "Dockerfile not found at the configured path.",
    body: "Check the Dockerfile path in Settings → Source — it's relative to the build path, not the repo root.",
  },
  build_oom: {
    headline: "The build ran out of memory.",
    body: "This is the build toolchain, not your app. Cap the heap in your Dockerfile with ENV NODE_OPTIONS=--max-old-space-size=3072 — Node sizes itself from the host's RAM, not the container limit.",
  },
  registry_auth: {
    headline: "Registry denied the pull or push.",
    body: "Check the registry credentials in Settings → Build. A private base image needs auth too.",
  },
  clone_ref_missing: {
    headline: "Build failed: the branch no longer exists.",
    body: "The branch or commit was deleted or force-pushed away, so every retry fails the same way. Pick an existing branch and redeploy.",
    action: { label: "Open Settings → Source", tab: "settings", anchor: "source" },
  },
  registry_unreachable: {
    headline: "kuso's registry didn't accept the image.",
    body: "The build finished, but kuso's image store was down or out of disk when the image was saved. Nothing in your code needs to change; retry once it is back.",
  },
  build_daemon_lost: {
    headline: "The build daemon dropped this build twice.",
    body: "The build server lost the build, usually because it was busy or restarted, and a second attempt went the same way. Nothing in your code needs to change; retry the build.",
  },
  build_interrupted: {
    headline: "The server restarted during this build.",
    body: "The build was cut off. Nothing in your code needs to change; run the build again.",
  },
  build_path_not_found: {
    headline: "The build path isn't in the repository.",
    body: "This service is built from a directory the commit doesn't have. Fix the path, or commit the directory on this branch.",
    action: { label: "Open Settings → Source", tab: "settings", anchor: "source" },
  },
  clone_unreachable: {
    headline: "kuso couldn't reach the git host.",
    body: "The download failed before any code was read: the repository host didn't answer. Check the repository URL, then retry.",
  },
  "vuln-blocked": {
    headline: "Blocked: the image has fixable critical vulnerabilities.",
    body: "The previous version keeps running. Update the affected packages and push again, ignore the CVE with a reason, or set this service's policy to report.",
    action: { label: "Open Vulnerabilities", tab: "vulnerabilities" },
  },
  release_failed: {
    headline: "Release hook failed; the new image was not promoted.",
    body: "The previous version keeps running. The hook's last log line is below — fix it and push again.",
  },
  missing_capability: {
    headline: "The image needs system permissions kuso turns off by default.",
    body: "Its startup changes file owners, switches user or binds a port below 1024. Check the logs for the failing call, then add the capabilities it needs.",
    action: { label: "Open Settings → Security", tab: "settings", anchor: "security" },
  },
  migration_lock: {
    headline: "Migrations timed out waiting for the database lock.",
    body: "Another migration is holding the lock, usually one that went through the connection pooler, or a second instance migrating at start. Run migrations once as a release hook on the direct database URL, not in the start command.",
    action: { label: "Open Settings → Release hook", tab: "settings", anchor: "release" },
  },
  wrong_arch: {
    headline: "The image is built for a different type of CPU.",
    body: "It started on a node that can't run it, for example an amd64 image on an arm64 node. Redeploy and kuso builds for the right one. If you brought your own image, use one that supports this node.",
  },
  generic: {
    headline: "Deploy failed.",
    body: "See logs below for details.",
  },
};

interface Props {
  // kind is the server-classified failure type. We accept `string`
  // (not the strict union) so a future server kind not yet known to
  // the web bundle still renders — falls back to "generic" copy.
  kind?: string;
  // lineHint is the single offending log line the classifier extracted.
  // Rendered in a code block under the body when provided. Truncation
  // happens server-side (max ~400 chars) so we don't need to clamp here.
  lineHint?: string;
  // remediation is the server-computed, actionable fix for this
  // failure (internal/failures attaches one to most BUILD-time kinds).
  // When present it renders below the copy as a titled block with a
  // copy-pasteable snippet and a docs link.
  //
  // This used to be dropped on the floor: the classifier computed a
  // Remediation, BuildRow rendered it, and this banner — the other
  // surface users hit — showed only "Deploy failed. See logs below."
  // The server's best diagnostic reached one of two UIs.
  remediation?: FailureRemediation;
  // onDismiss clears the banner. Wired to the overlay so closing the
  // service overlay implicitly dismisses; clicking the X dismisses
  // explicitly without closing.
  onDismiss?: () => void;
  // onNavigate switches the overlay to another tab (and optionally
  // scrolls to a settings section) for kinds with an in-app fix.
  onNavigate?: (tab: string, anchor?: string) => void;
}

// FailureRemediation mirrors the server's failures.Remediation and the
// web API's BuildFailureRemediation. Declared structurally (not
// imported) so this presentational component stays free of a features/
// dependency.
export interface FailureRemediation {
  title: string;
  detail?: string;
  fix?: string;
  fixLang?: string;
  docsAnchor?: string;
}

// FailureBanner shows up at the top of the routed overlay tab when a
// bell-popover click deep-links into a classified failure. Visually
// it's a red-accented strip with a short headline + hint and (when the
// classifier had one) the offending log line in a code block.
//
// Why a banner instead of a toast: toasts vanish in 4s; a failure
// you've just clicked into deserves to stay visible until the user
// dismisses or navigates away. Inline placement also keeps the
// affordance scoped to the right tab — variables tab shows env-var
// hints, logs tab shows crash hints, etc.
export function FailureBanner({ kind, lineHint, remediation, onDismiss, onNavigate }: Props) {
  const [dismissed, setDismissed] = useState(false);
  if (dismissed) return null;
  const key = (kind && (COPY as Record<string, CopyPair>)[kind])
    ? (kind as FailureKind)
    : "generic";
  const copy = COPY[key];
  return (
    <div
      role="alert"
      className="mb-4 rounded-lg border border-[var(--error)]/40 bg-[var(--error)]/5 px-4 py-3 text-sm text-[var(--text-primary)]"
    >
      <div className="flex items-start gap-3">
        <AlertTriangle className="mt-0.5 h-4 w-4 shrink-0 text-[var(--error)]" />
        <div className="min-w-0 flex-1">
          <div className="font-medium">{copy.headline}</div>
          <div className="mt-0.5 text-[var(--text-secondary)]">{copy.body}</div>
          {copy.action && onNavigate ? (
            <button
              type="button"
              onClick={() => onNavigate(copy.action!.tab, copy.action!.anchor)}
              className="mt-1 font-mono text-[0.7rem] underline underline-offset-2 text-[var(--text-secondary)] hover:text-[var(--text-primary)]"
            >
              {copy.action.label} →
            </button>
          ) : null}
          {lineHint ? (
            <pre tabIndex={0} role="region" aria-label="The line that failed" className="mt-2 max-h-32 overflow-auto whitespace-pre-wrap rounded-md bg-[var(--bg-secondary)] px-2 py-1.5 font-mono text-[0.75rem] text-[var(--text-secondary)]">
              <AnsiText text={lineHint} />
            </pre>
          ) : null}
          {remediation ? (
            <div className="mt-2 rounded-md border border-[var(--error)]/30 bg-[var(--bg-primary)]/40 p-2">
              <div className="text-[0.8rem] font-semibold">{remediation.title}</div>
              {remediation.detail ? (
                <p className="mt-0.5 text-[0.8rem] leading-snug text-[var(--text-secondary)]">
                  {remediation.detail}
                </p>
              ) : null}
              {remediation.fix ? (
                <pre tabIndex={0} role="region" aria-label="Suggested fix" className="mt-1.5 max-h-40 overflow-auto whitespace-pre-wrap rounded bg-[var(--bg-secondary)] px-2 py-1.5 font-mono text-[0.75rem]">
                  {remediation.fix}
                </pre>
              ) : null}
              {remediation.docsAnchor ? (
                <a
                  href={remediation.docsAnchor}
                  target="_blank"
                  rel="noreferrer"
                  className="mt-1.5 inline-block font-mono text-[0.7rem] underline underline-offset-2 text-[var(--text-secondary)] hover:text-[var(--text-primary)]"
                >
                  read the docs →
                </a>
              ) : null}
            </div>
          ) : null}
        </div>
        <button
          type="button"
          aria-label="Dismiss failure banner"
          onClick={() => {
            setDismissed(true);
            onDismiss?.();
          }}
          className="text-[var(--text-tertiary)] transition-colors hover:text-[var(--text-primary)]"
        >
          <X className="h-4 w-4" />
        </button>
      </div>
    </div>
  );
}
