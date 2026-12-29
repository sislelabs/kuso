package failures

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// LOOP-07: byte-offset cuts must not split a multi-byte rune.
func TestTruncateKeepsValidUTF8(t *testing.T) {
	t.Parallel()
	long := "x" + strings.Repeat("я", 400)
	for _, s := range []string{truncateLine(long), briefLine(long)} {
		if !utf8.ValidString(s) {
			t.Errorf("invalid UTF-8: %q", s)
		}
	}
}

func TestClassify_PodStatusSignals(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		sig      Signal
		wantKind Kind
		wantTab  Tab
	}{
		{"OOMKilled reason", Signal{Reason: "OOMKilled"}, KindOOM, TabLogs},
		{"exit 137 no reason", Signal{ExitCode: 137}, KindOOM, TabLogs},
		{"CrashLoopBackOff", Signal{Reason: "CrashLoopBackOff"}, KindCrashLoop, TabLogs},
		{"ErrImagePull", Signal{Reason: "ErrImagePull"}, KindImagePullFailed, TabSettings},
		{"ImagePullBackOff", Signal{Reason: "ImagePullBackOff"}, KindImagePullFailed, TabSettings},
		{"CreateContainerConfigError", Signal{Reason: "CreateContainerConfigError"}, KindMissingEnv, TabVariables},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Classify(nil, tc.sig)
			if got.Kind != tc.wantKind {
				t.Errorf("Kind = %q, want %q", got.Kind, tc.wantKind)
			}
			if got.Tab != tc.wantTab {
				t.Errorf("Tab = %q, want %q", got.Tab, tc.wantTab)
			}
			if got.Summary == "" {
				t.Error("Summary is empty")
			}
		})
	}
}

func TestClassify_LogRegexes(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		lines    []string
		wantKind Kind
		wantTab  Tab
		// substrMustAppearInSummary lets us assert the summary actually
		// extracted the salient detail (env name / port number) without
		// hard-coding the whole sentence.
		substrMustAppearInSummary string
	}{
		{
			"missing env DATABASE_URL",
			[]string{"npm install completed", "Error: Missing env var DATABASE_URL"},
			KindMissingEnv, TabVariables, "DATABASE_URL",
		},
		{
			// Some Python apps print a more verbose "environment variable
			// DATABASE_URL not set" before the KeyError; we match the
			// verbose form because a bare KeyError is too ambiguous (lots
			// of non-env KeyErrors exist).
			"python explicit env-var missing",
			[]string{"RuntimeError: environment variable DATABASE_URL not set"},
			KindMissingEnv, TabVariables, "DATABASE_URL",
		},
		{
			"port already in use 8080",
			[]string{"Error: listen EADDRINUSE: address already in use :::8080"},
			KindPortConflict, TabLogs, "8080",
		},
		{
			"readiness probe failed",
			[]string{"Warning  Unhealthy  pod/web  Readiness probe failed: HTTP probe failed with statuscode: 500"},
			KindHealthcheckFailed, TabLogs, "",
		},
		{
			"build failed",
			[]string{"error building image: failed to execute command"},
			KindBuildCommandFailed, TabLogs, "",
		},
		{
			"go panic",
			[]string{"panic: runtime error: invalid memory address or nil pointer dereference"},
			KindCrashLoop, TabLogs, "",
		},
		{
			"python traceback",
			[]string{"Traceback (most recent call last):"},
			KindCrashLoop, TabLogs, "",
		},
		{
			"no match falls back to generic",
			[]string{"some unrelated chatter", "more chatter"},
			KindGeneric, TabLogs, "",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Classify(tc.lines, Signal{})
			if got.Kind != tc.wantKind {
				t.Errorf("Kind = %q, want %q (summary=%q)", got.Kind, tc.wantKind, got.Summary)
			}
			if got.Tab != tc.wantTab {
				t.Errorf("Tab = %q, want %q", got.Tab, tc.wantTab)
			}
			if got.Summary == "" {
				t.Error("Summary is empty")
			}
			if tc.substrMustAppearInSummary != "" &&
				!containsAny(got.Summary, tc.substrMustAppearInSummary) {
				t.Errorf("Summary %q does not contain %q", got.Summary, tc.substrMustAppearInSummary)
			}
		})
	}
}

func TestClassify_BuildDetectors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		lines      []string
		wantKind   Kind
		wantTab    Tab
		wantRemed  bool   // expect a non-nil Remediation
		summarySub string // optional substring the summary must contain
		fixSub     string // optional substring the Remediation.Fix must contain
	}{
		{
			name: "pnpm patch file missing from build context",
			lines: []string{
				"#14 [prod-deps 3/3] RUN pnpm install --frozen-lockfile",
				"#14 0.778  ENOENT  ENOENT: no such file or directory, open '/app/patches/@payloadcms__ui@3.85.1.patch'",
			},
			wantKind:   KindDockerfileMissingCopy,
			wantTab:    TabBuild,
			wantRemed:  true,
			summarySub: "@payloadcms__ui@3.85.1.patch",
			fixSub:     "COPY patches/",
		},
		{
			name:      "pnpm outdated lockfile",
			lines:     []string{"using pnpm@9.15.0", "ERR_PNPM_OUTDATED_LOCKFILE  Cannot install with \"frozen-lockfile\""},
			wantKind:  KindLockfileDrift,
			wantTab:   TabBuild,
			wantRemed: true,
			fixSub:    "pnpm install",
		},
		{
			name:      "npm ci lockfile out of sync",
			lines:     []string{"npm ci", "npm ERR! can only install packages when your package.json and package-lock.json are in sync"},
			wantKind:  KindLockfileDrift,
			wantTab:   TabBuild,
			wantRemed: true,
			fixSub:    "npm install",
		},
		{
			name:      "dockerfile not found",
			lines:     []string{"failed to read dockerfile: open Dockerfile: no such file or directory"},
			wantKind:  KindDockerfileNotFound,
			wantTab:   TabBuild,
			wantRemed: true,
		},
		{
			name:      "build OOM (node heap)",
			lines:     []string{"<--- Last few GCs --->", "FATAL ERROR: Reached heap limit Allocation failed - JavaScript heap out of memory"},
			wantKind:  KindBuildOOM,
			wantTab:   TabBuild,
			wantRemed: true,
			fixSub:    "max-old-space-size",
		},
		{
			name:      "registry pull access denied",
			lines:     []string{"ERROR: failed to solve: pull access denied, repository does not exist or may require authorization"},
			wantKind:  KindRegistryAuth,
			wantTab:   TabBuild,
			wantRemed: true,
		},
		{
			name:      "dependency not resolvable",
			lines:     []string{"npm ERR! code ETARGET", "npm ERR! notarget No matching version found for left-pad@99.0.0"},
			wantKind:  KindDependencyResolution,
			wantTab:   TabBuild,
			wantRemed: true,
		},
		{
			// The clone init container was told to fetch a ref that no
			// longer exists (branch deleted / force-pushed while queued).
			name:      "clone couldn't find remote ref",
			lines:     []string{"Cloning into '/workspace/src'...", "fatal: couldn't find remote ref refs/heads/feature-x"},
			wantKind:  KindCloneRefMissing,
			wantTab:   TabLogs,
			wantRemed: true,
		},
		{
			name:      "clone remote branch not found",
			lines:     []string{"fatal: Remote branch pr-42 not found in upstream origin"},
			wantKind:  KindCloneRefMissing,
			wantTab:   TabLogs,
			wantRemed: true,
		},
		{
			// Ref-missing must WIN over a trailing generic "build failed"
			// line — otherwise the poller can't divert to cancelled.
			name:      "ref-missing beats trailing build-failed line",
			lines:     []string{"fatal: couldn't find remote ref refs/heads/gone", "error: build failed with exit code 128"},
			wantKind:  KindCloneRefMissing,
			wantTab:   TabLogs,
			wantRemed: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Classify(tc.lines, Signal{})
			if got.Kind != tc.wantKind {
				t.Errorf("Kind = %q, want %q", got.Kind, tc.wantKind)
			}
			if got.Tab != tc.wantTab {
				t.Errorf("Tab = %q, want %q", got.Tab, tc.wantTab)
			}
			if tc.wantRemed && got.Remediation == nil {
				t.Fatalf("expected a Remediation, got nil")
			}
			if !tc.wantRemed && got.Remediation != nil {
				t.Errorf("expected no Remediation, got %+v", got.Remediation)
			}
			if tc.summarySub != "" && !containsAny(got.Summary, tc.summarySub) {
				t.Errorf("Summary %q does not contain %q", got.Summary, tc.summarySub)
			}
			if tc.fixSub != "" {
				if got.Remediation == nil || !containsAny(got.Remediation.Fix, tc.fixSub) {
					t.Errorf("Remediation.Fix does not contain %q (remed=%+v)", tc.fixSub, got.Remediation)
				}
			}
			if got.Remediation != nil && got.Remediation.Title == "" {
				t.Error("Remediation.Title is empty")
			}
		})
	}
}

// TestCloneRefMissing_DoesNotSwallowAuthFailures guards the narrowness of
// the clone-ref-missing detector: genuine clone failures (bad credentials,
// repo not found) AND git plumbing errors a user's own build step can emit
// must NOT be misclassified as ref-missing, or they'd be silently cancelled
// instead of failing loudly with their real cause.
func TestCloneRefMissing_DoesNotSwallowRealFailures(t *testing.T) {
	t.Parallel()
	realFailures := [][]string{
		// Auth / repo-not-found (real clone problems).
		{"fatal: Authentication failed for 'https://github.com/x/y.git/'"},
		{"remote: Repository not found.", "fatal: repository 'https://github.com/x/y.git/' not found"},
		{"fatal: could not read Username for 'https://github.com': terminal prompts disabled"},
		// Git plumbing phrases a USER'S OWN build step legitimately prints
		// — these previously false-matched and would have silently
		// cancelled a real failure. Must classify as anything BUT ref-missing.
		{"RUN git checkout config.yml", "error: pathspec 'config.yml' did not match any file(s) known to git"},
		{"RUN git describe --tags", "fatal: No names found, cannot describe anything.", "fatal: ambiguous argument 'HEAD'"},
		{"error: object file .git/objects/ab/cd is empty", "fatal: loose object is corrupt", "reference broken"},
	}
	for _, ls := range realFailures {
		if got := Classify(ls, Signal{}); got.Kind == KindCloneRefMissing {
			t.Errorf("real failure misclassified as ref-missing (would be silently cancelled): %v → %v", ls, got.Kind)
		}
	}
}

// TestClassify_Precedence covers which detector wins when several match.
func TestClassify_Precedence(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		lines     []string
		sig       Signal
		wantKind  Kind
		wantRemed bool
	}{
		{
			// An OOMKilled pod whose logs also mention "address already in use"
			// from an earlier boot still classifies as OOM.
			name:     "SignalBeatsLogs",
			lines:    []string{"Error: address already in use :::3000"},
			sig:      Signal{Reason: "OOMKilled"},
			wantKind: KindOOM,
		},
		{
			// When two log detectors could match, the more-recent line (further
			// down the slice) wins — the failure that took the pod down was
			// the last thing that happened.
			name: "RecentMostLineWins",
			lines: []string{
				"Missing env var DATABASE_URL",        // older
				"panic: runtime error: nil ptr deref", // newer
			},
			wantKind: KindCrashLoop,
		},
		{
			// A build log prints the SPECIFIC root cause (lockfile drift) early
			// and a GENERIC "build failed" / "command failed with exit code"
			// line at the very end. A naive reverse LINE walk would let the
			// generic tail win because it's later in the buffer. The build-
			// specific detector must win regardless of line position.
			name: "SpecificBuildDetectorBeatsGenericLaterLine",
			lines: []string{
				"using pnpm@9.15.0",
				"ERR_PNPM_OUTDATED_LOCKFILE  Cannot install with \"frozen-lockfile\"", // specific, early
				"#14 ERROR: process \"/bin/sh -c pnpm install\" did not complete",
				"command failed with exit code 1", // generic, LATE
			},
			wantKind:  KindLockfileDrift,
			wantRemed: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Classify(tc.lines, tc.sig)
			if got.Kind != tc.wantKind {
				t.Errorf("Kind = %q, want %q", got.Kind, tc.wantKind)
			}
			if tc.wantRemed && got.Remediation == nil {
				t.Error("expected a Remediation, got nil")
			}
		})
	}
}

func TestClassify_LineHintTruncated(t *testing.T) {
	t.Parallel()
	long := make([]byte, maxLineHint+200)
	for i := range long {
		long[i] = 'x'
	}
	line := "panic: " + string(long)
	got := Classify([]string{line}, Signal{})
	// The truncation appends a 3-byte UTF-8 ellipsis ("…"), so the
	// upper bound is maxLineHint + 3 bytes — not +1.
	if len(got.LineHint) > maxLineHint+3 {
		t.Errorf("LineHint not truncated: %d chars", len(got.LineHint))
	}
}

func TestClassify_LineNumIs1Based(t *testing.T) {
	t.Parallel()
	got := Classify(
		[]string{"first line", "second line", "panic: bang"},
		Signal{},
	)
	if got.LineNum != 3 {
		t.Errorf("LineNum = %d, want 3 (1-based)", got.LineNum)
	}
	if got.LineHint == "" {
		t.Error("LineHint should be populated for log-matched kinds")
	}
}

func containsAny(haystack, needle string) bool {
	// Tiny helper — strings.Contains in 3 chars less.
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return true
		}
	}
	return false
}

func TestClassify_MissingCapability(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		lines    []string
		sig      Signal
		wantCaps []string // every cap must appear as --cap-add X in Fix
		denyCaps []string // none of these may appear
	}{
		{
			"nginx chown (live repro)",
			[]string{`2026/09/27 10:00:00 [emerg] 1#1: chown("/var/cache/nginx/client_temp", 101) failed (1: Operation not permitted)`,
				`nginx: [emerg] chown("/var/cache/nginx/client_temp", 101) failed (1: Operation not permitted)`},
			Signal{Reason: "Error", ExitCode: 1},
			[]string{"CHOWN"}, []string{"SETUID", "NET_BIND_SERVICE"},
		},
		{
			"coreutils chown",
			[]string{"chown: changing ownership of '/data': Operation not permitted"},
			Signal{},
			[]string{"CHOWN"}, nil,
		},
		{
			"nginx setgid",
			[]string{`nginx: [emerg] setgid(101) failed (1: Operation not permitted)`},
			Signal{},
			[]string{"SETUID", "SETGID"}, []string{"CHOWN"},
		},
		{
			"setpriv exit 127 (marketplace uptime-kuma)",
			[]string{"setpriv: setgroups failed: Operation not permitted"},
			Signal{Reason: "Error", ExitCode: 127},
			[]string{"SETUID", "SETGID"}, nil,
		},
		{
			"gosu switch user",
			[]string{`error: failed switching to "redis": operation not permitted`},
			Signal{},
			[]string{"SETUID", "SETGID"}, nil,
		},
		{
			"su-exec setgroups",
			[]string{"su-exec: setgroups: Operation not permitted"},
			Signal{},
			[]string{"SETUID", "SETGID"}, nil,
		},
		{
			"nginx bind :80",
			[]string{`nginx: [emerg] bind() to 0.0.0.0:80 failed (13: Permission denied)`},
			Signal{},
			[]string{"NET_BIND_SERVICE"}, []string{"CHOWN", "SETUID"},
		},
		{
			"node listen EACCES :443",
			[]string{"Error: listen EACCES: permission denied 0.0.0.0:443"},
			Signal{},
			[]string{"NET_BIND_SERVICE"}, nil,
		},
		{
			"apache bind :80",
			[]string{"(13)Permission denied: AH00072: make_sock: could not bind to address [::]:80"},
			Signal{},
			[]string{"NET_BIND_SERVICE"}, nil,
		},
		{
			// CrashLoopBackOff is the waiting reason when the terminated
			// state is missing; the log still names the precise cause and
			// must win over the generic crash_loop.
			"crashloop signal still yields capability kind",
			[]string{"chown: changing ownership of '/data': Operation not permitted"},
			Signal{Reason: "CrashLoopBackOff"},
			[]string{"CHOWN"}, nil,
		},
		{
			"union of caps across the tail",
			[]string{
				"chown: changing ownership of '/data': Operation not permitted",
				"setgroups: Operation not permitted",
			},
			Signal{},
			[]string{"CHOWN", "SETUID", "SETGID"}, nil,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Classify(tc.lines, tc.sig)
			if got.Kind != KindMissingCapability {
				t.Fatalf("Kind = %q, want %q", got.Kind, KindMissingCapability)
			}
			if got.Tab != TabLogs {
				t.Errorf("Tab = %q, want logs", got.Tab)
			}
			if got.Summary != "The image needs Linux capabilities kuso drops by default." {
				t.Errorf("Summary = %q", got.Summary)
			}
			if got.LineHint == "" {
				t.Error("LineHint empty")
			}
			r := got.Remediation
			if r == nil || r.Title == "" {
				t.Fatalf("Remediation missing: %+v", r)
			}
			if !containsAny(r.Fix, "kuso project service set <project> <service>") {
				t.Errorf("Fix = %q, want the service set command", r.Fix)
			}
			for _, c := range tc.wantCaps {
				if !containsAny(r.Fix, "--cap-add "+c) {
					t.Errorf("Fix = %q, missing --cap-add %s", r.Fix, c)
				}
			}
			for _, c := range tc.denyCaps {
				if containsAny(r.Fix, "--cap-add "+c) {
					t.Errorf("Fix = %q, must not add %s", r.Fix, c)
				}
			}
		})
	}
}

func TestClassify_MissingCapability_NginxSuggestsUnprivilegedImage(t *testing.T) {
	t.Parallel()
	nginx := Classify([]string{`nginx: [emerg] chown("/var/cache/nginx/client_temp", 101) failed (1: Operation not permitted)`}, Signal{Runtime: true})
	if nginx.Remediation == nil || !containsAny(nginx.Remediation.Detail, "nginxinc/nginx-unprivileged") {
		t.Fatalf("nginx detail should suggest the unprivileged image: %+v", nginx.Remediation)
	}
	other := Classify([]string{"chown: changing ownership of '/data': Operation not permitted"}, Signal{Runtime: true})
	if other.Remediation == nil || containsAny(other.Remediation.Detail, "nginx") {
		t.Fatalf("non-nginx detail must not mention nginx: %+v", other.Remediation)
	}
}

func TestClassify_MissingCapability_NotOverbroad(t *testing.T) {
	t.Parallel()
	cases := [][]string{
		// Plain file permission errors are not capability problems.
		{"Error: EACCES: permission denied, open '/app/config.json'"},
		// Binding an unprivileged port is not a NET_BIND_SERVICE problem.
		{"Error: listen EACCES: permission denied 0.0.0.0:8080"},
		// Build-step output (buildkit #N prefix) must not become a runtime
		// capability fix.
		{"#12 0.345 chown: changing ownership of '/app': Operation not permitted"},
		// exit 127 alone is "command not found", not a capability issue.
		{"sh: exec: line 1: ./start.sh: not found"},
	}
	for _, ls := range cases {
		if got := Classify(ls, Signal{ExitCode: 127}); got.Kind == KindMissingCapability {
			t.Errorf("%v misclassified as missing_capability", ls)
		}
	}
	// A hard signal still beats a capability log line.
	if got := Classify([]string{"setgroups: Operation not permitted"}, Signal{Reason: "OOMKilled"}); got.Kind != KindOOM {
		t.Errorf("OOMKilled + cap line = %q, want oom", got.Kind)
	}
}

// A plain compile error under buildkit ends in "failed to solve … did not
// complete successfully"; it used to fall through to the generic
// "See logs" banner.
func TestClassify_BuildkitStepFailure(t *testing.T) {
	t.Parallel()
	lines := []string{
		`#13 ERROR: process "/bin/sh -c CGO_ENABLED=0 go build -o /out/api ." did not complete successfully: exit code: 1`,
		`7.345 ./main.go:330:14: syntax error: unexpected {, expected )`,
		`Dockerfile:6`,
		`error: failed to solve: process "/bin/sh -c CGO_ENABLED=0 go build -o /out/api ." did not complete successfully: exit code: 1`,
	}
	c := Classify(lines, Signal{})
	if c.Kind != KindBuildCommandFailed {
		t.Fatalf("kind = %q, want %q", c.Kind, KindBuildCommandFailed)
	}
	if !strings.Contains(c.Summary, "go build") {
		t.Errorf("summary should name the failing command, got %q", c.Summary)
	}
}

// The buildkit footer ends every failed buildkit build, so it must not
// shadow a specific cause printed earlier (here a runtime-kind detector).
func TestClassify_BuildkitFooterDoesNotShadowSpecificCause(t *testing.T) {
	t.Parallel()
	footer := `error: failed to solve: process "/bin/sh -c npm run build" did not complete successfully: exit code: 1`
	withEnv := []string{
		`#14 9.12 Error: Missing required env var DATABASE_URL`,
		footer,
	}
	if c := Classify(withEnv, Signal{}); c.Kind != KindMissingEnv {
		t.Errorf("missing env + footer = %q (%s), want %q", c.Kind, c.Summary, KindMissingEnv)
	}
	if c := Classify([]string{footer}, Signal{}); c.Kind != KindBuildCommandFailed {
		t.Errorf("footer alone = %q, want %q", c.Kind, KindBuildCommandFailed)
	}
	oom := []string{`error: failed to solve: process "/bin/sh -c next build" did not complete successfully: exit code: 137`}
	if c := Classify(oom, Signal{}); c.Kind != KindBuildOOM {
		t.Errorf("exit code 137 = %q, want %q", c.Kind, KindBuildOOM)
	}
	if c := Classify(oom, Signal{Runtime: true}); c.Kind == KindBuildOOM || c.Kind == KindBuildCommandFailed {
		t.Errorf("runtime logs reached build detectors: %q", c.Kind)
	}
}

// QA r4: a clone that failed on DNS read "generic · Deploy failed".
func TestClassify_CloneUnreachable(t *testing.T) {
	t.Parallel()
	lines := []string{
		"Cloning into '/workspace'...",
		"fatal: unable to access 'https://github.com/acme/reports.git/': Could not resolve host: github.com",
	}
	c := Classify(lines, Signal{})
	if c.Kind != KindCloneUnreachable {
		t.Fatalf("kind = %q, want %q", c.Kind, KindCloneUnreachable)
	}
	if !strings.Contains(c.Summary, "github.com") {
		t.Errorf("summary %q should name the host", c.Summary)
	}
	if c.Remediation == nil {
		t.Error("want a remediation")
	}
	// The host was reached and said no.
	c = Classify([]string{"fatal: unable to access 'https://github.com/acme/reports.git/': The requested URL returned error: 403"}, Signal{})
	if c.Kind != KindCloneUnreachable || !strings.Contains(c.Summary, "HTTP 403") || !strings.Contains(c.Remediation.Title, "access") {
		t.Errorf("403 = %+v", c)
	}
}

// acornshop 319fea9 (2026-11-10): a clean frozen install, the image
// pushed, then buildkitd dropped the session while exporting the cache.
// The RUN line's --frozen-lockfile used to classify this as lockfile drift.
func TestClassify_FrozenLockfileCommandLineIsNotDrift(t *testing.T) {
	t.Parallel()
	got := Classify([]string{
		"#15 [deps 4/4] RUN --mount=type=cache,target=/root/.local/share/pnpm/store     pnpm install --frozen-lockfile",
		"#15 0.976 Lockfile is up to date, resolution step is skipped",
		"#15 10.56 Progress: resolved 968, reused 968, downloaded 0, added 968, done",
		"#33 pushing manifest for kuso-registry.kuso.svc.cluster.local:5000/s/s:319fea95d35e@sha256:81fd 0.0s done",
		"#33 DONE 28.1s",
		"#34 exporting cache to registry",
		"error: failed to receive status: rpc error: code = Unavailable desc = error reading from server: connection reset by peer",
	}, Signal{})
	if got.Kind != KindBuildDaemonLost {
		t.Errorf("Kind = %q, want %q", got.Kind, KindBuildDaemonLost)
	}
	yarn := Classify([]string{"error Your lockfile needs to be modified, but yarn was called with `--frozen-lockfile`."}, Signal{})
	if yarn.Kind != KindLockfileDrift {
		t.Errorf("yarn frozen-lockfile error: Kind = %q, want %q", yarn.Kind, KindLockfileDrift)
	}
}

// A push kuso's registry didn't answer is the registry's failure; a base
// image elsewhere that can't be reached isn't.
func TestClassify_RegistryUnreachable(t *testing.T) {
	t.Parallel()
	for line, want := range map[string]Kind{
		`ERROR: failed to solve: failed to push kuso-registry.kuso.svc.cluster.local:5000/rel/api:abc: failed to do request: Head "http://kuso-registry.kuso.svc.cluster.local:5000/v2/rel/api/blobs/sha256:0": dial tcp 10.43.1.2:5000: connect: connection refused`: KindRegistryUnreachable,
		`ERROR: failed to solve: failed to push kuso-registry.kuso.svc.cluster.local:5000/rel/api:abc: unexpected status from PUT request: 503 Service Unavailable`:                                                                                                   KindRegistryUnreachable,
	} {
		if got := Classify([]string{"#12 exporting layers", line, "exit code 1"}, Signal{}).Kind; got != want {
			t.Errorf("%s\n got %s, want %s", line, got, want)
		}
	}
	if got := Classify([]string{`failed to solve: docker.io/library/node:99: dial tcp: i/o timeout`}, Signal{}).Kind; got == KindRegistryUnreachable {
		t.Errorf("another registry: %s", got)
	}
}

// r5 M1: every way buildctl/nixpacks report that buildkitd went away is a
// platform restart, not the user's code: classify it so the one-shot retry
// runs and no build.failed page names the repo.
func TestClassify_BuildDaemonGoneTexts(t *testing.T) {
	t.Parallel()
	for _, line := range []string{
		`error: failed to run Build function: Unavailable: connection error: desc = "transport: Error while dialing: dial tcp 10.42.0.32:1234: connect: connection refused"`,
		`error: failed to solve: Unavailable: connection error: desc = "transport: Error while dialing: dial tcp 10.43.12.5:1234: connect: connection refused"`,
		`error: failed to get status: rpc error: code = Unavailable desc = connection error: desc = "transport: Error while dialing: dial tcp 10.43.12.5:1234: connect: connection refused"`,
		`error: failed to receive status: rpc error: code = Unavailable desc = error reading from server: read tcp 10.42.0.40:51234->10.43.12.5:1234: read: connection reset by peer`,
		`error: failed to receive status: rpc error: code = Unavailable desc = error reading from server: EOF`,
		`error: failed to solve: rpc error: code = Unavailable desc = error reading from server: EOF`,
		`error: failed to solve: rpc error: code = Unavailable desc = transport is closing`,
		`error: failed to solve: Unavailable: closing transport due to: connection error: desc = "error reading from server: EOF", received prior goaway: code: NO_ERROR, debug data: ""`,
		`error: failed to solve: Unavailable: connection error: desc = "transport: Error while dialing: dial tcp: lookup kuso-buildkitd.kuso.svc.cluster.local on 10.43.0.10:53: no such host"`,
		`error: listing workers for Build: failed to list workers: Unavailable: connection error: desc = "transport: Error while dialing: dial tcp: lookup kuso-buildkitd.kuso.svc.cluster.local: i/o timeout"`,
		`error: failed to run Build function: rpc error: code = Unavailable desc = connection error: desc = "transport: Error while dialing: dial tcp 10.42.0.32:1234: i/o timeout"`,
	} {
		tail := []string{"==> buildkit: daemon=tcp://kuso-buildkitd.kuso.svc.cluster.local:1234", "#12 [build 3/7] RUN pnpm install --frozen-lockfile", line}
		if got := Classify(tail, Signal{}).Kind; got != KindBuildDaemonLost {
			t.Errorf("%s\n got %s, want %s", line, got, KindBuildDaemonLost)
		}
	}
	for line, want := range map[string]Kind{
		`fatal: unable to access 'https://github.com/acme/reports.git/': Could not resolve host: github.com`: KindCloneUnreachable,
		`ERROR: failed to solve: failed to push kuso-registry.kuso.svc.cluster.local:5000/rel/api:abc: failed to do request: Head "http://kuso-registry.kuso.svc.cluster.local:5000/v2/rel/api/blobs/sha256:0": dial tcp 10.43.1.2:5000: connect: connection refused`: KindRegistryUnreachable,
	} {
		if got := Classify([]string{line}, Signal{}).Kind; got != want {
			t.Errorf("%s\n got %s, want %s", line, got, want)
		}
	}
}
