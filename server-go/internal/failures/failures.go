// Package failures classifies build and pod terminal failures into a
// fixed set of kinds so the UI can deep-link the right overlay tab
// with a human summary instead of dumping the user on the canvas
// with a red ring and 300 lines of raw stderr to grep through.
//
// This is the "what just went wrong" path that runs once per failure
// event. It's intentionally NOT the streaming log scanner — that
// belongs to internal/errorscan, which pre-aggregates ERROR-level log
// lines for the alert engine and dashboard. failures.Classify reads
// the last N lines of the dead container/build pod's logs (plus the
// pod's terminated container status when available) and returns one
// Classification with the kind, the tab the UI should open on, a
// one-line human summary, and the offending log line for highlight.
//
// Kinds are an enum string, not an iota, because they cross the wire
// into the bell-popover JSON + the persisted NotificationEvent row,
// and a stable string is forgiving when consumers ship at different
// versions. Add new kinds at the bottom of the const block; existing
// ones do not change spelling.
package failures

import (
	"fmt"
	"regexp"
	"strings"

	"kuso/server/internal/rollout"
)

// Kind enumerates the failure classes the UI knows how to route. The
// zero value KindGeneric is the fallback when no detector matches —
// the UI still opens the Logs tab; it just shows a generic banner.
type Kind string

const (
	KindGeneric            Kind = "generic"
	KindMissingEnv         Kind = "missing_env"
	KindOOM                Kind = "oom"
	KindCrashLoop          Kind = "crash_loop"
	KindImagePullFailed    Kind = "image_pull_failed"
	KindPortConflict       Kind = "port_conflict"
	KindHealthcheckFailed  Kind = "healthcheck_failed"
	KindBuildCommandFailed Kind = "build_command_failed"
	// KindMigrationLock: a migration tool (Prisma) timed out waiting for
	// its advisory lock — another migrate holds it, often leaked through
	// a transaction-mode pooler, or replicas migrate at start concurrently.
	KindMigrationLock Kind = "migration_lock"
	// Build-time (pre-image) failure kinds. These come from the Docker /
	// buildkit / nixpacks / buildpacks build log, NOT the running pod.
	// Most carry an actionable Remediation with a copy-pasteable fix
	// because the fix lives in the user's repo (Dockerfile / lockfile),
	// not in kuso settings.
	KindDockerfileMissingCopy Kind = "dockerfile_missing_copy" // a COPY'd path / referenced file isn't in the build context
	KindLockfileDrift         Kind = "lockfile_drift"          // --frozen-lockfile / npm ci out of sync with package.json
	KindMissingBuildArg       Kind = "missing_build_arg"       // a build needs an ARG/env the build didn't pass
	KindDependencyResolution  Kind = "dependency_resolution"   // npm/pnpm/yarn/pip/go could not resolve a dependency or version
	KindDockerfileNotFound    Kind = "dockerfile_not_found"    // the configured Dockerfile path doesn't exist in the repo/subdir
	KindBuildOOM              Kind = "build_oom"               // the build pod (not the app) ran out of memory
	KindRegistryAuth          Kind = "registry_auth"           // pull/push to a registry denied (base image or cache)
	KindRegistryUnreachable   Kind = "registry_unreachable"    // kuso's own registry didn't answer the push
	KindBuildDaemonLost       Kind = "build_daemon_lost"       // buildkitd dropped the build session (overload/restart), not the user's code
	// KindCloneRefMissing is the clone init container failing because the
	// ref it was told to build no longer exists on the remote — the branch
	// was deleted or force-pushed while the build sat queued. This is NOT a
	// real failure (nothing is broken; the commit is simply unreachable), so
	// the poller diverts builds classified this way to CANCELLED rather than
	// FAILED and suppresses the @here page. Detected from the clone git
	// fatal; distinct from KindRegistryAuth (a genuine credential problem).
	KindCloneRefMissing Kind = "clone_ref_missing"
	// KindReleaseFailed is the pre-deploy release hook (migrations) exiting
	// non-zero against the new image. The image built fine and was NOT
	// promoted; the hook's own log tail is the cause.
	KindReleaseFailed Kind = "release_failed"
	// KindMissingCapability is a stock image failing at startup because
	// kuso drops ALL Linux capabilities: it chowns a dir, switches user
	// (setuid/setgroups via gosu/su-exec/setpriv) or binds a port < 1024.
	KindMissingCapability Kind = "missing_capability"
	// KindWrongArch: the binary is for another CPU than the node's.
	KindWrongArch Kind = "wrong_arch"
	// KindVulnBlocked is the vulnerability gate refusing to promote an
	// image with fixable critical CVEs (internal/vulnscan). Hyphenated,
	// unlike its siblings, because docs/VULN_SCANNING.md fixes the slug.
	KindVulnBlocked Kind = "vuln-blocked"
	// KindCloneUnreachable is the clone step failing to reach the git host
	// (DNS lookup or connection failure). An infrastructure problem, not
	// the user's repo.
	KindCloneUnreachable Kind = "clone_unreachable"
	// KindBuildPathNotFound is the service's build path (a monorepo subdir)
	// missing from the repository.
	KindBuildPathNotFound Kind = "build_path_not_found"
	// KindBuildInterrupted is the build's container disappearing under it:
	// its node or the container runtime restarted.
	KindBuildInterrupted Kind = "build_interrupted"
)

// Tab is the overlay tab slug the UI should open on. Kept as a string
// for the same wire-stability reason Kind is. The web's ServiceOverlay
// already accepts ?tab=<slug>; we just need to populate the right one.
type Tab string

const (
	TabLogs      Tab = "logs"
	TabVariables Tab = "variables"
	TabSettings  Tab = "settings"
	// TabBuild opens the Build settings section — the right place for
	// build-time failures whose fix is a build config (Dockerfile path,
	// build args, build memory) rather than runtime env.
	TabBuild Tab = "build"
	// TabVulnerabilities opens the service's vulnerability findings.
	TabVulnerabilities Tab = "vulnerabilities"
)

// Remediation is the actionable "here's how to fix it" payload attached
// to classifications where kuso can name a concrete fix. It's optional
// (nil for kinds where we only know "something failed"). The UI renders
// Title as a heading, Detail as prose, and — when Fix is set — a
// copy-pasteable code block (a Dockerfile snippet, a CLI command, …).
// DocsAnchor, when set, is a slug into the kuso docs the UI can deep-link.
type Remediation struct {
	// Title is a short imperative headline, e.g. "Copy the patches
	// directory into the build context".
	Title string `json:"title"`
	// Detail is one or two sentences explaining the cause + fix.
	Detail string `json:"detail"`
	// Fix is an optional copy-pasteable snippet (Dockerfile lines, a
	// shell command). Empty when the fix isn't a single paste.
	Fix string `json:"fix,omitempty"`
	// FixLang hints the UI's syntax highlighter ("dockerfile", "bash",
	// "json"). Empty = plain.
	FixLang string `json:"fixLang,omitempty"`
	// DocsAnchor is an optional docs slug, e.g. "build/dockerfile".
	DocsAnchor string `json:"docsAnchor,omitempty"`
}

// Classification is the wire shape that travels with a failure event.
// All fields are populated by Classify; consumers can rely on Kind,
// Tab, and Summary being non-empty (Classify falls back to KindGeneric
// + a generic summary if no detector matches). LineHint is the raw
// log line that triggered the match — empty for kinds detected from
// pod status alone (OOM, ImagePullBackOff). LineNum is best-effort:
// the 1-based offset of LineHint inside the supplied logs slice;
// zero (omitted) when the kind didn't come from a log match.
type Classification struct {
	Kind     Kind   `json:"kind"`
	Tab      Tab    `json:"tab"`
	Summary  string `json:"summary"`
	LineHint string `json:"lineHint,omitempty"`
	LineNum  int    `json:"lineNum,omitempty"`
	// Remediation is the actionable fix when kuso recognises one. Nil
	// for generic / unrecognised failures (the UI then shows only the
	// summary + logs). Populated mostly by the build-time detectors.
	Remediation *Remediation `json:"remediation,omitempty"`
}

// Signal is the optional pod-status side-channel the caller can pass
// when a pod-watcher already has the terminated container's reason
// (CrashLoopBackOff, OOMKilled, ErrImagePull, ImagePullBackOff,
// CreateContainerConfigError). Build failures don't have these and
// pass an empty Signal. Both fields are strings to keep this package
// stdlib-only — no k8s.io imports — so the classifier can be unit-
// tested without faking a kube client.
type Signal struct {
	// Reason is the kubelet "waiting" or "terminated" reason. Examples:
	// "CrashLoopBackOff", "OOMKilled", "ErrImagePull",
	// "ImagePullBackOff", "CreateContainerConfigError".
	Reason string
	// ExitCode is the terminated container's exit code. 137 = SIGKILL
	// (often OOM); 139 = SIGSEGV; 0 = clean (won't be a failure event
	// in the first place). Zero value means the caller didn't have it
	// — Reason takes precedence.
	ExitCode int32
	// Runtime marks logs from a running pod rather than a build. Build
	// detectors are skipped for them: pnpm prints "Command failed with
	// exit code 1" for any failing script, and a crashing app was being
	// reported as a failed build.
	Runtime bool
	// PullCause is the registry's answer for a failed image pull
	// (rollout.Pull*), "" when unknown. Image is the reference the pod
	// tried to pull, and PreviousServing says an older pod of the same
	// env is still Ready, i.e. a rollout is stuck rather than the
	// service down.
	PullCause       string
	Image           string
	PreviousServing bool
}

// ReasonContainerLost is the termination reason the container runtime
// reports for a container it lost track of, which happens when the node or
// the runtime restarts. No process exits with it.
const ReasonContainerLost = "Unknown"

// BuildInterruptedSummary is the message of a KindBuildInterrupted build.
const BuildInterruptedSummary = "The server running the build restarted, so the build was cut off. Not a problem in your code."

// Classify inspects pod-status signal + the last N log lines and
// returns a Classification. logLines should already be tail-sliced
// (the caller knows what "the relevant tail" looks like for its
// kind of failure — 5 lines for a Discord card, 50 for diagnostics).
//
// Detection order matters: more specific signals win over log regex
// matches. A pod with OOMKilled reason classifies as OOM even if its
// logs also contain "Address already in use" from an earlier boot.
func Classify(logLines []string, sig Signal) Classification {
	logLines = stripLines(logLines)
	// Pod-status signals first — these are unambiguous when present.
	// Exception: CrashLoopBackOff only says "it keeps dying"; a log line
	// naming a dropped capability is the actual cause, so it wins.
	if sig.Reason == ReasonContainerLost && !sig.Runtime {
		return Classification{
			Kind:    KindBuildInterrupted,
			Tab:     TabLogs,
			Summary: BuildInterruptedSummary,
			Remediation: &Remediation{
				Title:  "Run the build again",
				Detail: "The node or its container runtime restarted while the build ran. Nothing in the repo needs to change; building the same commit again normally succeeds.",
			},
		}
	}
	c, ok := classifyFromSignal(sig)
	if ok && c.Kind != KindCrashLoop {
		return c
	}
	if mc, found := classifyMissingCapability(logLines); found {
		return mc
	}
	// CrashLoopBackOff only says the container keeps dying; a runtime
	// detector matching its logs (migration lock, missing env, port
	// conflict…) names the actual cause, so it wins over the bare signal.
	if ok {
		if rc, found := matchRuntimeLines(logLines, false); found {
			return rc
		}
		return c
	}
	// Log-line regex matches second, in two phases.
	//
	// Phase 1 — build-specific detectors, PRIORITY-first and position-
	// independent. A build log routinely contains a generic "build
	// failed" / "command failed with exit code" line at the very END
	// as well as the specific root cause (missing COPY, lockfile drift,
	// …) printed EARLIER. A naive reverse LINE walk would let the
	// generic tail line win because it's later in the buffer. So we try
	// each build-specific detector across ALL lines first: the most
	// actionable cause wins regardless of where it appears.
	if !sig.Runtime {
		if c, ok := matchDetectors(logLines, true, false); ok {
			return c
		}
	}
	// Phase 2 — runtime detectors, reverse LINE walk (most-recent line
	// wins). For the runtime kinds there's no "specific-vs-generic tail"
	// problem; the freshest line is genuinely the one that took the pod
	// down, so we preserve most-recent-wins here.
	if rc, found := matchRuntimeLines(logLines, true); found {
		return rc
	}
	if !sig.Runtime {
		if c, ok := matchDetectors(logLines, true, true); ok {
			return c
		}
	}
	return Classification{
		Kind:    KindGeneric,
		Tab:     TabLogs,
		Summary: "Deploy failed. See logs for details.",
	}
}

// matchRuntimeLines runs the runtime (non-build) detectors over the log
// tail, most-recent line first. withCrashLoop=false leaves out the
// crash-loop catch-all, for callers that already fall back to it.
func matchRuntimeLines(logLines []string, withCrashLoop bool) (Classification, bool) {
	for i := len(logLines) - 1; i >= 0; i-- {
		line := logLines[i]
		for _, d := range logDetectors {
			if d.buildTime || (!withCrashLoop && d.kind == KindCrashLoop) {
				continue
			}
			if d.re.MatchString(line) {
				return buildClassification(d, line, i, logLines), true
			}
		}
	}
	return Classification{}, false
}

// ClassifyRelease classifies a failed release hook from its pod log tail.
// A recognised runtime cause (missing env, OOM, …) wins; otherwise it is
// KindReleaseFailed with the last log line as the hint, since a migration
// tool usually prints its reason last.
func ClassifyRelease(logLines []string) Classification {
	logLines = stripLines(logLines)
	if c := Classify(logLines, Signal{}); c.Kind != KindGeneric {
		return c
	}
	c := Classification{
		Kind:    KindReleaseFailed,
		Tab:     TabLogs,
		Summary: "Release hook failed; the new image was not promoted and the previous version keeps running.",
		Remediation: &Remediation{
			Title:  "Fix the release command, then push again",
			Detail: "The release hook (usually migrations) ran against the new image and exited non-zero. Fix the cause in the log lines, or the release command in the service settings, and push; kuso retries the hook with the next build.",
		},
	}
	if n := len(logLines); n > 0 {
		c.LineHint = truncateLine(logLines[n-1])
		c.LineNum = n
	}
	return c
}

// matchDetectors tries every detector whose buildTime flag equals
// `buildTime` and whose buildFallback flag equals `fallback`, in their
// declared (specific-first) order, against ALL
// log lines — so detector priority dominates line position. For the
// winning detector it picks the MOST-RECENT matching line (reverse
// scan) so a repeated failure surfaces its freshest occurrence.
// Returns ok=false when no matching detector fired.
func matchDetectors(logLines []string, buildTime, fallback bool) (Classification, bool) {
	for _, d := range logDetectors {
		if d.buildTime != buildTime || d.buildFallback != fallback {
			continue
		}
		for i := len(logLines) - 1; i >= 0; i-- {
			if d.re.MatchString(logLines[i]) {
				return buildClassification(d, logLines[i], i, logLines), true
			}
		}
	}
	return Classification{}, false
}

// buildClassification assembles the Classification for a detector match
// on `line` at 0-based index `i`, running the detector's remediation
// builder (which gets the whole tail for cross-line context).
func buildClassification(d logDetector, line string, i int, tail []string) Classification {
	c := Classification{
		Kind:     d.kind,
		Tab:      d.tab,
		Summary:  d.summarize(line),
		LineHint: truncateLine(line),
		LineNum:  i + 1,
	}
	if d.remediate != nil {
		c.Remediation = d.remediate(line, tail)
	}
	return c
}

// classifyFromSignal maps kubelet container-state reasons to Kinds.
// Returns ok=false when the signal doesn't match any known reason;
// the caller then falls through to log-regex matching.
func classifyFromSignal(sig Signal) (Classification, bool) {
	switch sig.Reason {
	case "OOMKilled":
		return Classification{
			Kind:    KindOOM,
			Tab:     TabLogs,
			Summary: "Ran out of memory and was restarted. Pick a bigger size in Settings → Scale and sleep.",
		}, true
	case "CrashLoopBackOff":
		return Classification{
			Kind:    KindCrashLoop,
			Tab:     TabLogs,
			Summary: "Crashes on start. The last lines it printed before exiting show why.",
		}, true
	case "ErrImagePull", "ImagePullBackOff", "InvalidImageName", "ErrImageNeverPull":
		return Classification{Kind: KindImagePullFailed, Tab: TabSettings, Summary: imagePullSummary(sig)}, true
	case "CreateContainerConfigError":
		// CreateContainerConfigError on a kuso pod almost always means
		// a referenced Secret/ConfigMap key is missing — i.e. an env
		// var the spec asked for isn't there. Route to Variables.
		return Classification{
			Kind:    KindMissingEnv,
			Tab:     TabVariables,
			Summary: "Can't start: a variable it needs points at a secret that doesn't exist.",
		}, true
	}
	// Exit-code-only fallback when Reason was blank (some kubelet
	// versions leave it empty on the terminated state). 137 means
	// SIGKILL which on Kubernetes is almost always the OOM-killer.
	if sig.Reason == "" && sig.ExitCode == 137 {
		return Classification{
			Kind:    KindOOM,
			Tab:     TabLogs,
			Summary: "Ran out of memory and was stopped. Pick a bigger size in Settings → Scale and sleep.",
		}, true
	}
	return Classification{}, false
}

// imagePullSummary names a failed pull by the registry's answer: a
// missing tag is a typo or an unpushed image, a 401/403 is credentials.
// With the previous version still serving it's a stuck rollout, not an
// outage.
func imagePullSummary(sig Signal) string {
	var what, hint string
	switch sig.PullCause {
	case rollout.PullNotFound:
		what = "image not found in the registry"
		if tag := rollout.ImageTag(sig.Image); tag != "" {
			what = "tag " + tag + " not found"
		}
		hint = "Check the tag for a typo, or push the image, then redeploy."
	case rollout.PullUnauthorized:
		what = "the registry refused the image (401/403)"
		hint = "Check the registry credentials in Settings → Source."
	case rollout.PullUnreachable:
		what = "the image registry can't be reached"
		hint = "Check the registry host in the image reference."
	default:
		what = "the image can't be pulled"
		hint = "Check the image tag and the registry credentials in Settings → Source."
	}
	if sig.PreviousServing {
		return "Rollout stuck: " + what + " (old version still serving). " + hint
	}
	return "Can't start: " + what + ". " + hint
}

// logDetector pairs a regex with the Kind it implies plus a short
// per-kind summarizer that pulls a human one-liner out of the matched
// line. Detectors are tried in order; the first match wins.
type logDetector struct {
	kind Kind
	tab  Tab
	re   *regexp.Regexp
	// buildTime marks the pre-image build-log detectors (missing COPY,
	// lockfile drift, build OOM, …). Classify tries these PRIORITY-first
	// and position-independent (across all lines) so a generic "build
	// failed" tail line can't outrank the specific root cause printed
	// earlier. Runtime detectors leave this false and use the
	// most-recent-line reverse walk instead.
	buildTime bool
	// buildFallback marks a buildTime detector that only runs after the
	// runtime detectors found nothing either.
	buildFallback bool
	summarize     func(line string) string
	// remediate is an optional builder for the actionable fix. It
	// receives the matched line AND the full tail (for cross-line
	// context). Returns nil when no concrete fix can be named for this
	// particular match. Nil remediate = no remediation (runtime kinds).
	remediate func(line string, tail []string) *Remediation
}

// logDetectors is the regex-driven detection list. Order is meaningful
// — more specific patterns come first. Keep this short: every line of
// every failed pod gets walked over it, so adding a slow regex here
// is a noticeable cost.
var logDetectors = []logDetector{
	// ── Build-time detectors (Docker / buildkit / package managers) ──
	// These come FIRST: a build log can contain a generic "build failed"
	// line as well as the specific root cause, and we want the specific,
	// actionable one to win. Each carries a Remediation because the fix
	// lives in the user's repo, not kuso settings.

	// Clone target ref is gone. The clone init container was told to fetch
	// a specific branch/SHA that no longer exists on the remote — the
	// branch was deleted (squash-merge + delete) or force-pushed while the
	// build sat queued behind the concurrency limit. git prints one of a
	// handful of distinctive fatals. This MUST win over the generic
	// exit-128 / "build failed" lines so the poller can divert the build to
	// CANCELLED instead of paging @here. Kept ahead of KindRegistryAuth so
	// a "couldn't find remote ref" never reads as a credentials problem.
	{
		// Regex is deliberately NARROW: only phrases git emits when the
		// FETCH of the target ref fails. Broader git plumbing errors
		// ("did not match any file(s) known to git", "invalid/ambiguous
		// reference/argument", "reference broken") were removed — a user's
		// own build step (RUN git checkout / git describe / a corrupted
		// checkout) prints those, and matching them would silently CANCEL a
		// genuine build failure and suppress its page. These alternatives
		// are specific to fetching the remote ref the build was told to
		// build; a normal RUN step does not produce them.
		kind:      KindCloneRefMissing,
		tab:       TabLogs,
		buildTime: true,
		re:        cloneRefMissingRe,
		// The default copy is for a build that FAILED on it: it never says
		// "nothing to fix", because only the poller knows whether the ref
		// was a throwaway branch (it then cancels and applies
		// RefDeletedWhileQueued) or the service's own branch (BranchMissing).
		summarize: func(line string) string {
			return "The branch or commit this build targeted no longer exists in the repository."
		},
		remediate: func(line string, tail []string) *Remediation {
			return &Remediation{
				Title:  "Point the service at a branch that exists",
				Detail: "The clone couldn't find the commit: the branch was deleted or force-pushed. If it's the branch this service deploys, pick an existing one in Settings → Source and redeploy.",
			}
		},
	},

	// The git host couldn't be reached: DNS failed or the connection was
	// refused/timed out. Nothing in the repo is wrong; the cluster's
	// outbound network or DNS is. Narrow to git/curl's own phrasing so a
	// RUN step's npm network error still reads as a dependency failure.
	{
		kind:      KindCloneUnreachable,
		tab:       TabLogs,
		buildTime: true,
		re:        regexp.MustCompile(`(?i)fatal: unable to access '[^']*'|could not resolve host:|ssh: could not resolve hostname`),
		summarize: func(line string) string {
			if m := cloneHTTPErrorRe.FindStringSubmatch(line); m != nil {
				return "The git host answered the clone with HTTP " + m[1] + "."
			}
			if h := extractUnreachableHost(line); h != "" {
				return "The build couldn't reach " + h + " to clone the repository (the host name didn't resolve or the connection failed)."
			}
			return "The build couldn't reach the git host to clone the repository (the host name didn't resolve or the connection failed)."
		},
		remediate: func(line string, tail []string) *Remediation {
			if m := cloneHTTPErrorRe.FindStringSubmatch(line); m != nil {
				if m[1][0] == '4' {
					return &Remediation{
						Title:  "Check the access to the repository",
						Detail: "The git host refused the clone. Check that the GitHub App or the deploy token may still read this repository, then build again.",
					}
				}
				return &Remediation{
					Title:  "Build again",
					Detail: "The git host had an error of its own. Nothing in the repository needs to change; build again once it recovers.",
				}
			}
			return &Remediation{
				Title:  "Check the cluster's outbound network and DNS",
				Detail: "The clone step couldn't connect to the git host. Nothing in the repository needs to change: the build node couldn't resolve or reach the host. Check DNS and outbound internet access from the cluster's nodes, then build again.",
			}
		},
	},

	// The configured build path isn't in the repo. Each build step starts
	// with a cd into it, so the shell's own error is the whole log.
	{
		kind:      KindBuildPathNotFound,
		tab:       TabBuild,
		buildTime: true,
		re:        buildPathMissingRe,
		summarize: func(line string) string {
			return "The build path " + buildPathMissingRe.FindStringSubmatch(line)[1] + " doesn't exist in the repository."
		},
		remediate: func(line string, tail []string) *Remediation {
			return &Remediation{
				Title:  "Fix the build path",
				Detail: "kuso builds the service from this directory of the repository, and the commit doesn't have it. Set the path in Settings → Source (or with `kuso service set <project> <service> --path <dir>`), relative to the repository root, and check that the directory is committed on this branch.",
			}
		},
	},

	// pnpm/npm patch file missing from the build context. The package
	// manager reads `patchedDependencies` from package.json, tries to
	// open the patch file, and ENOENTs because the Dockerfile copied
	// package.json + lockfile but NOT the patches/ dir. Very common with
	// Payload/pnpm setups. The fix is a one-line COPY before install.
	{
		kind:      KindDockerfileMissingCopy,
		tab:       TabBuild,
		buildTime: true,
		re:        regexp.MustCompile(`(?i)ENOENT.{0,80}\.patch|no such file or directory.{0,40}patches/|failed to (?:read|open).{0,40}\.patch`),
		summarize: func(line string) string {
			if f := extractPatchPath(line); f != "" {
				return "Build can't find patch file " + f + " — it's declared in package.json but not COPYed into the image."
			}
			return "Build can't find a pnpm/npm patch file — the patches/ dir isn't COPYed into the build context."
		},
		remediate: func(line string, tail []string) *Remediation {
			return &Remediation{
				Title:      "Copy the patches directory into the build context",
				Detail:     "Your package.json declares patchedDependencies, but the Dockerfile copies package.json and the lockfile without the patches/ directory — so the package manager can't find the patch at install time. Add a COPY for patches/ before the install step (in every stage that runs install).",
				Fix:        "COPY package.json pnpm-lock.yaml* ./\nCOPY patches/ ./patches/\nRUN pnpm install --frozen-lockfile",
				FixLang:    "dockerfile",
				DocsAnchor: "build/dockerfile-context",
			}
		},
	},
	// Lockfile out of sync with package.json under a frozen/CI install.
	// pnpm: "ERR_PNPM_OUTDATED_LOCKFILE"; npm ci: "can only install
	// packages when your package.json and package-lock.json are in sync";
	// yarn: "lockfile needs to be updated".
	{
		kind:      KindLockfileDrift,
		tab:       TabBuild,
		buildTime: true,
		re:        regexp.MustCompile(`(?i)ERR_PNPM_OUTDATED_LOCKFILE|lockfile.{0,40}(?:out of date|outdated|needs to be updated|not up to date)|npm ci.{0,80}out of sync|can only install packages when your package\.json and package-lock\.json.{0,20}in sync|lockfile needs to be modified|lockfile would have been modified|Cannot install with "?frozen-lockfile"?`),
		summarize: func(line string) string {
			return "Lockfile is out of sync with package.json — a frozen/CI install can't reconcile it."
		},
		remediate: func(line string, tail []string) *Remediation {
			pm := detectPackageManager(tail)
			fix := "npm install   # regenerate package-lock.json, then commit it"
			switch pm {
			case "pnpm":
				fix = "pnpm install   # regenerate pnpm-lock.yaml, then commit it"
			case "yarn":
				fix = "yarn install   # regenerate yarn.lock, then commit it"
			}
			return &Remediation{
				Title:      "Update and commit your lockfile",
				Detail:     "The build runs a frozen/CI install (no lockfile writes), but your lockfile doesn't match package.json. Run a normal install locally to regenerate the lockfile, commit it, and push.",
				Fix:        fix,
				FixLang:    "bash",
				DocsAnchor: "build/lockfile",
			}
		},
	},
	// Configured Dockerfile path doesn't exist. buildkit: "failed to
	// read dockerfile" / "Dockerfile: no such file". Usually a wrong
	// build path / subdir in service settings.
	{
		kind:      KindDockerfileNotFound,
		tab:       TabBuild,
		buildTime: true,
		re:        regexp.MustCompile(`(?i)failed to read dockerfile|dockerfile.{0,20}no such file|cannot locate specified Dockerfile|unable to prepare context.{0,40}dockerfile`),
		summarize: func(line string) string {
			return "The configured Dockerfile wasn't found in the build path."
		},
		remediate: func(line string, tail []string) *Remediation {
			return &Remediation{
				Title:      "Fix the build path or Dockerfile location",
				Detail:     "kuso looked for a Dockerfile in the configured build path and didn't find one. Check Settings → Build for the path (monorepo subdir) and the Dockerfile name, and confirm the file is committed at that location.",
				DocsAnchor: "build/dockerfile",
			}
		},
	},
	// Build ran out of memory (the BUILD pod, not the app). buildkit /
	// node often print "JavaScript heap out of memory" or the step is
	// killed (exit 137) during a heavy `next build` / webpack.
	{
		kind:      KindBuildOOM,
		tab:       TabBuild,
		buildTime: true,
		re:        regexp.MustCompile(`(?i)JavaScript heap out of memory|FATAL ERROR:.{0,40}heap|Killed\s*$|signal: killed|exit code: 137\b|out of memory.{0,20}(?:build|compil)`),
		summarize: func(line string) string {
			return "The build ran out of memory. Cap the toolchain's heap in your Dockerfile (NODE_OPTIONS)."
		},
		remediate: func(line string, tail []string) *Remediation {
			return &Remediation{
				Title: "Cap the build toolchain's memory",
				// Fix is a Dockerfile ENV because NODE_OPTIONS is on the
				// reserved list (buildenv.go) and is stripped from build
				// env before it reaches the build.
				Detail:     "The build step was killed for exceeding available memory (common for large Next.js / webpack builds). Node sizes its heap and worker count from the host's total RAM and core count, not the container's limit, so it must be capped explicitly in the Dockerfile. Note that for the dockerfile, nixpacks and static strategies the compile runs in the shared BuildKit daemon — raising the per-build memory limit in Settings → Build does not affect it. That limit applies only to strategy=buildpacks.",
				Fix:        "ENV NODE_OPTIONS=--max-old-space-size=3072",
				FixLang:    "dockerfile",
				DocsAnchor: "build/resources",
			}
		},
	},
	// Registry auth / pull denied for the base image or build cache.
	{
		kind:      KindRegistryAuth,
		tab:       TabBuild,
		buildTime: true,
		re:        regexp.MustCompile(`(?i)(?:pull access denied|denied: requested access to the resource is denied|unauthorized: authentication required|error response from daemon.{0,40}unauthorized|failed to authorize)`),
		summarize: func(line string) string {
			return "A registry denied the build (base image or cache pull) — check the image name / credentials."
		},
		remediate: func(line string, tail []string) *Remediation {
			return &Remediation{
				Title:      "Check the base image and registry credentials",
				Detail:     "The build couldn't pull from a registry — usually a typo'd base image, a private base image without credentials, or a rate-limited Docker Hub pull. Verify the FROM line and, for private bases, add registry credentials.",
				DocsAnchor: "build/registry",
			}
		},
	},
	// kuso's registry was down when the finished image was pushed.
	{
		kind:      KindRegistryUnreachable,
		tab:       TabLogs,
		buildTime: true,
		re:        regexp.MustCompile(`(?i)(?:failed to (?:push|do request|solve|copy)|\bpush\b|kuso-registry).*kuso-registry.*(?:connection refused|no route to host|i/o timeout|deadline exceeded|no such host|service unavailable|unexpected status.*50[0-9]|\bEOF\b)`),
		summarize: func(line string) string {
			return "The image was built, but kuso's registry did not accept it. Not a problem in your code."
		},
		remediate: func(line string, tail []string) *Remediation {
			return &Remediation{
				Title:  "Check the registry, then retry",
				Detail: "kuso-registry didn't answer while the image was pushed: it is down, restarting or out of disk. An admin sees which in `kuso health`. Nothing in the repo needs to change; retry once it is back.",
			}
		},
	},
	// buildkitd dropped the client's session mid-build: an overloaded
	// daemon missed its session healthcheck, or it restarted. Kept after
	// every repo-caused detector so a real cause in the same log wins.
	// The command line `pnpm install --frozen-lockfile` must never read as
	// lockfile drift here; the lockfile detector only matches error text.
	{
		kind:      KindBuildDaemonLost,
		tab:       TabLogs,
		buildTime: true,
		// buildkitd is the build client's only gRPC peer, so any gRPC
		// transport failure (refused, reset, EOF, DNS, goaway) means it went
		// away. Both status renderings occur: grpc's "rpc error: code =
		// Unavailable" and buildkit's grpcerrors "Unavailable: ...".
		re: regexp.MustCompile(`(?i)rpc error: code = Unavailable|\bUnavailable: (?:connection error|closing transport|error reading from server|transport is closing)|transport: Error while dialing|error reading from server: |transport is closing|failed to receive status: rpc error: code = Canceled|failed to solve: (?:rpc error: code = )?Canceled`),
		summarize: func(line string) string {
			return "The build daemon dropped the build (overloaded or restarted). Not a problem in your code."
		},
		remediate: func(line string, tail []string) *Remediation {
			return &Remediation{
				Title:  "Retry the build",
				Detail: "buildkitd lost the build session, usually because it was busy with other builds or restarted. Nothing in the repo needs to change; retrying the same commit normally succeeds.",
			}
		},
	},
	// Generic dependency resolution failures across ecosystems. Kept
	// after the specific lockfile/patch detectors so those win.
	{
		kind:      KindDependencyResolution,
		tab:       TabBuild,
		buildTime: true,
		re:        regexp.MustCompile(`(?i)ERR_PNPM_NO_MATCHING_VERSION|npm ERR!.{0,40}(?:404|notarget|ETARGET)|Could not resolve dependency|No matching version found|Cannot find module|pip.{0,40}Could not find a version|go: .*: unknown revision|ERROR: No matching distribution found`),
		summarize: func(line string) string {
			return "A dependency couldn't be resolved. " + briefLine(line)
		},
		remediate: func(line string, tail []string) *Remediation {
			return &Remediation{
				Title:      "Fix the unresolved dependency",
				Detail:     "The package manager couldn't resolve a dependency or version. Check for a typo'd package name, a version that doesn't exist, or a private package that needs registry auth, then update and commit your manifest + lockfile.",
				DocsAnchor: "build/dependencies",
			}
		},
	},

	// ── Runtime detectors (existing) ─────────────────────────────────
	// Missing env var — handled before the generic "Error:" catchers
	// because a missing-env error usually says ERROR somewhere too.
	{
		kind: KindMissingEnv,
		tab:  TabVariables,
		re:   regexp.MustCompile(`(?i)(missing|undefined|not set|required).{0,40}env|KeyError:.{0,40}env|environment variable .* (?:not set|required|missing)`),
		summarize: func(line string) string {
			if name := extractEnvName(line); name != "" {
				return "Missing env var: " + name
			}
			return "Missing env var — see logs for the variable name."
		},
	},
	// Port-conflict — happens when the container tries to listen on a
	// port already bound (commonly because the user changed the port
	// in settings but the prior process didn't release it).
	{
		kind: KindPortConflict,
		tab:  TabLogs,
		re:   regexp.MustCompile(`(?i)address already in use|EADDRINUSE|bind: address already in use`),
		summarize: func(line string) string {
			if p := extractPort(line); p != "" {
				return "Port " + p + " is already in use inside the container."
			}
			return "Container port is already in use."
		},
	},
	// Migration lock timeout — Prisma's migrate takes a session advisory
	// lock; through a transaction-mode pooler (PgBouncer) the lock can
	// leak on a pooled server connection and every later migrate waits
	// on it, and replicas that migrate at start contend for it.
	{
		kind: KindMigrationLock,
		tab:  TabLogs,
		re:   regexp.MustCompile(`(?i)timed out trying to acquire a postgres advisory lock|pg_advisory_lock\(\d+\).*time(d)? ?out|Error: P1002`),
		summarize: func(line string) string {
			return "Migrations timed out waiting for Prisma's database lock."
		},
		remediate: func(line string, tail []string) *Remediation {
			return &Remediation{
				Title:  "Run migrations once, on the direct database connection",
				Detail: "Another migrate is holding the lock, usually one that went through the connection pooler (PgBouncer keeps the lock on a pooled connection) or a second replica migrating at start. Move the migrate command out of the start command into a release hook, and point it at the direct URL.",
				Fix:    `DATABASE_URL="$DIRECT_URL" npx prisma migrate deploy   # as the service's release hook`,
			}
		},
	},
	// Healthcheck — readiness/liveness failures echoed by some
	// frameworks ("Health check failed", "probe failed").
	{
		kind: KindHealthcheckFailed,
		tab:  TabLogs,
		re:   regexp.MustCompile(`(?i)(readiness|liveness) probe failed|health(?: ?check)? (?:failed|did not pass)`),
		summarize: func(line string) string {
			return "Health probe failing — pod isn't accepting traffic."
		},
	},
	// Build command failed — kaniko / nixpacks / buildpacks usually
	// echo "command failed with exit code N" or "Error: build failed".
	{
		kind:      KindBuildCommandFailed,
		tab:       TabLogs,
		buildTime: true,
		re:        regexp.MustCompile(`(?i)build failed|command failed with exit code|error building image|nixpacks build failed|buildpack failed`),
		summarize: func(line string) string {
			return "Build command exited non-zero. " + briefLine(line)
		},
	},
	// The buildkit footer ends EVERY failed buildkit build, so it is a
	// fallback: it only applies when no build or runtime detector named a
	// more specific cause (a missing env var printed during `next build`).
	{
		kind:          KindBuildCommandFailed,
		tab:           TabLogs,
		buildTime:     true,
		buildFallback: true,
		re:            regexp.MustCompile(`(?i)failed to solve: process|did not complete successfully: exit code`),
		summarize: func(line string) string {
			return "Build command exited non-zero. " + briefLine(line)
		},
	},
	{
		kind: KindWrongArch,
		tab:  TabSettings,
		re:   regexp.MustCompile(`(?i)exec format error`),
		summarize: func(string) string {
			return "The image is built for another CPU than the node it started on (for example amd64 on an arm64 node). Redeploy to have kuso build it for the right one, or use an image that supports this node."
		},
	},
	// Crash-loop catch-all — Go/Python/Node panics. Last in the list
	// so more specific causes (missing env, port conflict) classify
	// first when both patterns match.
	{
		kind: KindCrashLoop,
		tab:  TabLogs,
		re:   regexp.MustCompile(`^panic:|Traceback \(most recent call last\)|UnhandledPromiseRejection|java\.lang\..*Exception`),
		summarize: func(line string) string {
			return "Process crashed: " + briefLine(line)
		},
	},
}

// extractEnvName pulls the env-var name out of common missing-env log
// shapes:
//
//	"Missing env var DATABASE_URL"
//	"KeyError: 'DATABASE_URL'"
//	"environment variable DATABASE_URL not set"
//
// Returns "" when no name is extractable. We accept ASCII identifier
// shapes (uppercase letters, digits, underscore) — env var names that
// don't match that convention exist but are rare and the cost of a
// false miss is just a less-specific summary string.
var envNameRE = regexp.MustCompile(`[A-Z][A-Z0-9_]{1,63}`)

var buildPathMissingRe = regexp.MustCompile(`\bcd: (?:line \d+: )?(?:can't cd to )?/workspace/src/([^\s:]+)`)

var cloneHTTPErrorRe = regexp.MustCompile(`unable to access '[^']*': The requested URL returned error: ([45]\d\d)`)

var unreachableHostRe = regexp.MustCompile(`(?i)(?:could not resolve host(?:name)?:?\s*|unable to access 'https?://)([A-Za-z0-9.-]+)`)

// extractUnreachableHost pulls the host name out of a git/curl
// connection error, or "".
func extractUnreachableHost(line string) string {
	m := unreachableHostRe.FindStringSubmatch(line)
	if m == nil {
		return ""
	}
	return strings.TrimRight(m[1], ".")
}

// MissingEnvName is the variable a missing-env failure names, or "".
func (c Classification) MissingEnvName() string {
	if c.Kind != KindMissingEnv {
		return ""
	}
	return extractEnvName(c.LineHint)
}

func extractEnvName(line string) string {
	return envNameRE.FindString(line)
}

// extractPatchPath pulls the offending patch-file path out of an ENOENT
// line like:
//
//	ENOENT: no such file or directory, open '/app/patches/@payloadcms__ui@3.85.1.patch'
//
// Returns "" when no .patch path is present. We surface the basename
// (patches/<file>.patch) since the absolute /app prefix is a build-stage
// detail the user doesn't care about.
var patchPathRE = regexp.MustCompile(`(patches/[^\s'"]+\.patch)`)

func extractPatchPath(line string) string {
	if m := patchPathRE.FindStringSubmatch(line); m != nil {
		return m[1]
	}
	// Fall back to any *.patch token so we still name the file even when
	// it isn't under a patches/ dir.
	if m := regexp.MustCompile(`([^\s'"/]+\.patch)`).FindStringSubmatch(line); m != nil {
		return m[1]
	}
	return ""
}

// detectPackageManager sniffs the build tail for which JS package
// manager is in play so lockfile-drift remediation names the right
// command + lockfile. Returns "pnpm" | "yarn" | "npm" (default npm).
func detectPackageManager(tail []string) string {
	for _, l := range tail {
		switch {
		case strings.Contains(l, "pnpm") || strings.Contains(l, "pnpm-lock"):
			return "pnpm"
		case strings.Contains(l, "yarn") || strings.Contains(l, "yarn.lock"):
			return "yarn"
		}
	}
	return "npm"
}

// extractPort pulls a TCP port number out of a port-conflict log line.
// Looks for "port N" or ":N" patterns. Returns "" when not found —
// the summary then omits the specific port and just says "the port".
var portRE = regexp.MustCompile(`port\s+(\d{2,5})|:(\d{2,5})\b`)

func extractPort(line string) string {
	m := portRE.FindStringSubmatch(line)
	if m == nil {
		return ""
	}
	for i := 1; i < len(m); i++ {
		if m[i] != "" {
			return m[i]
		}
	}
	return ""
}

// truncateLine bounds the LineHint that travels in the notification
// payload. Log lines can be megabytes long (some structured loggers
// dump entire request bodies); we never want to push that through a
// webhook or store it on a NotificationEvent row.
const maxLineHint = 400

func truncateLine(s string) string {
	s = strings.TrimRight(s, "\r\n")
	if len(s) <= maxLineHint {
		return s
	}
	return strings.ToValidUTF8(s[:maxLineHint], "") + "…"
}

// briefLine is truncateLine but tighter, for embedding inside a
// summary string. The full line still travels in LineHint for the
// UI to render in a code block.
const maxBriefLine = 120

func briefLine(s string) string {
	s = strings.TrimSpace(s)
	if len(s) <= maxBriefLine {
		return s
	}
	return strings.ToValidUTF8(s[:maxBriefLine], "") + "…"
}

var cloneRefMissingRe = regexp.MustCompile(`(?i)couldn't find remote ref|remote branch \S+ not found|fatal: reference is not a tree:|unadvertised object|wanted ref \S+ not found|fatal: couldn't find remote ref`)

// refMissingSummary is in both summaries a clone_ref_missing build is
// stored with (the default one and BranchMissing's).
const refMissingSummary = "no longer exists in the repository"

// IsRefMissing reports whether a failed build's stored message says the
// branch or commit it cloned is gone: the raw git line or its summary.
func IsRefMissing(msg string) bool {
	return strings.Contains(msg, refMissingSummary) || cloneRefMissingRe.MatchString(msg)
}

// BranchMissing rewrites a clone_ref_missing classification for the case
// where the missing ref is the branch the service deploys: every build
// will fail the same way until the branch is changed, so it's a failure
// with a fix, not a cancelled non-event.
func BranchMissing(c *Classification, branch string) {
	if c == nil || c.Kind != KindCloneRefMissing || branch == "" {
		return
	}
	c.Summary = fmt.Sprintf("Branch %q no longer exists in the repository.", branch)
	c.Remediation = &Remediation{
		Title:  "Point the service at a branch that exists",
		Detail: fmt.Sprintf("This service deploys branch %q, but the clone could not find it. Pick an existing branch (for example the repository's default, often main or master) and redeploy.", branch),
	}
}

// RefDeletedWhileQueued is the copy for a clone_ref_missing build the
// poller cancelled: the branch it was asked for isn't in the repository,
// because it went while the build waited or was never pushed (a typo).
func RefDeletedWhileQueued(c *Classification, branch string) {
	if c == nil || c.Kind != KindCloneRefMissing {
		return
	}
	c.Summary = "The branch or commit this build targeted was deleted or force-pushed while the build was queued."
	if branch != "" {
		c.Summary = fmt.Sprintf("Branch %q isn't in the repository: it was never pushed, or was deleted or force-pushed while the build was queued.", branch)
	}
	c.Remediation = &Remediation{
		Title:  "Check the branch name",
		Detail: "If the branch name is mistyped, build the one that exists. If it was a throwaway branch that is gone (e.g. a squash-merge removed the PR branch), there is nothing to fix. The build is marked cancelled, not failed.",
	}
}
