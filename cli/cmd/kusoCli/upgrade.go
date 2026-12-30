package kusoCli

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/go-resty/resty/v2"
	"github.com/spf13/cobra"
)

// `kuso upgrade` — drives the same self-update flow as the web UI's
// "Update available" banner. Hits /api/system/version to discover the
// target tag, POSTs /api/system/update to launch the kube Job, then
// polls /api/system/update/status until the rollout finishes.

var (
	upgradeCheck   bool
	upgradeRefresh bool
	upgradeForce   bool
	upgradeVersion string
	upgradeYes     bool
	// upgradeAllowUnverified accepts a release whose release.json has no
	// asset sha256s / updater digest (releases from before those existed).
	upgradeAllowUnverified bool
	upgradeAllowDowngrade  bool
	upgradeTimeout         time.Duration
)

// versionRe matches vX.Y.Z, optionally with a dash-suffix. Used to
// fail fast when --version is malformed instead of letting the server
// 404 from gh.
var versionRe = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+([-A-Za-z0-9.]+)?$`)

var upgradeCmd = &cobra.Command{
	Use:   "upgrade",
	Short: "Upgrade the kuso SERVER (control plane) to the latest release",
	Long: `Upgrade the kuso server this CLI is logged in to. This does NOT update
the kuso CLI binary itself; re-run the install-cli.sh one-liner for that.

The server rolls to the new image (a short API outage) and the release's
CRDs and platform manifests are applied. It asks for confirmation first;
pass --yes to skip the prompt (required when stdin is not a terminal).

Reads /api/system/version to find the latest GitHub release, then
launches a kube Job that swaps the server image. Without --force,
exits early when no update is available. If the last update failed, was
rolled back or was interrupted, it runs again, also when the server itself
is already on the latest version.

Pin to a specific release with --version vX.Y.Z. Useful for
re-running the same release, rolling back, or pulling a hotfix
that hasn't propagated to "latest" yet. Pinned upgrades skip the
"needsUpdate" gate (the user explicitly asked for that tag).`,
	Example: `  kuso upgrade --check               # just print version state
  kuso upgrade                       # update the server to latest (asks first)
  kuso upgrade --yes                 # same, without the prompt
  kuso upgrade --version v0.7.13     # pin to a specific tag
  kuso upgrade --force               # apply the running version again`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		if upgradeVersion != "" && !versionRe.MatchString(upgradeVersion) {
			return fmt.Errorf("--version must look like vX.Y.Z (got %q)", upgradeVersion)
		}
		// Step 1: read current state. --refresh forces a synchronous
		// GitHub poll (POST /version/refresh) instead of returning
		// the cached value, which can be up to 6h stale on long-
		// running instances. Useful right after `make ship` when the
		// user wants the cluster to see the new release immediately.
		var resp *resty.Response
		var err error
		if upgradeRefresh {
			resp, err = api.RawPost("/api/system/version/refresh", nil, "application/json")
		} else {
			resp, err = api.RawGet("/api/system/version")
		}
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("version check: %w", err)
		}
		var v serverUpdateState
		if err := json.Unmarshal(resp.Body(), &v); err != nil {
			return fmt.Errorf("decode version: %w", err)
		}
		fmt.Printf("Current: %s\n", v.Current)
		if upgradeVersion != "" {
			fmt.Printf("Target:  %s (pinned)\n", upgradeVersion)
		} else if v.Latest != "" {
			fmt.Printf("Latest:  %s\n", v.Latest)
		}
		if v.breakingAhead(upgradeVersion) {
			fmt.Printf("WARNING: %[1]s has breaking changes. Read its release notes, then run `kuso upgrade --version %[1]s`.\n", v.Latest)
		}
		blocked := v.blocked(upgradeVersion)
		if blocked != "" && upgradeCheck {
			fmt.Printf("Blocked: %s\n", blocked)
		}
		// Nothing newer to install: only --force or an update that did not
		// finish leaves something to do, which is this version once more.
		pin := upgradeVersion
		if pin == "" && !v.NeedsUpdate || pin != "" && pin == v.Current {
			unfinished := ""
			if !v.NeedsUpdate {
				unfinished = unfinishedUpgrade()
			}
			if unfinished != "" {
				fmt.Printf("The last update did not finish (%s). `kuso upgrade` runs it again.\n", unfinished)
			} else if !upgradeForce && !upgradeCheck {
				if pin == "" {
					fmt.Println("Already up to date.")
				} else {
					fmt.Printf("Already on %s.\n", pin)
				}
				return nil
			}
			pin = v.Current
		}
		if upgradeCheck {
			return nil
		}

		if blocked != "" {
			return fmt.Errorf("the server won't update to %s: %s", v.Latest, blocked)
		}

		target := pin
		if target == "" {
			target = v.Latest
		}
		prompt := fmt.Sprintf("Upgrade the kuso SERVER at %s from %s to %s? The control plane restarts.",
			api.BaseURL(), v.Current, target)
		if target == v.Current {
			prompt = fmt.Sprintf("Apply %s again on the kuso SERVER at %s? Parts of the control plane may restart.", target, api.BaseURL())
		}
		if err := confirmDestructive(upgradeYes, prompt); err != nil {
			return err
		}

		// Step 2: kick the Job. Empty version = "latest" path on the
		// server; non-empty pins the tag.
		fmt.Println("Starting update job…")
		var bodyBytes []byte
		if pin != "" || upgradeAllowUnverified || upgradeAllowDowngrade {
			req := map[string]any{}
			if pin != "" {
				req["version"] = pin
			}
			if upgradeAllowUnverified {
				req["allowUnverified"] = true
			}
			if upgradeAllowDowngrade {
				req["allowDowngrade"] = true
			}
			bodyBytes, _ = json.Marshal(req)
		}
		startResp, err := api.RawPost("/api/system/update", bodyBytes, "application/json")
		if err := checkRespErr(startResp, err); err != nil {
			return fmt.Errorf("start update: %w", err)
		}
		var startBody struct {
			Job string `json:"job"`
		}
		_ = json.Unmarshal(startResp.Body(), &startBody)
		if startBody.Job != "" {
			fmt.Printf("Job: %s\n", startBody.Job)
		}

		// Step 3: wait for the in-cluster updater to reach a terminal phase.
		return waitForUpgrade(upgradeTimeout)
	},
}

// serverUpdateState is the answer of /api/system/version.
type serverUpdateState struct {
	Current        string `json:"current"`
	Latest         string `json:"latest"`
	NeedsUpdate    bool   `json:"needsUpdate"`
	CanAutoUpgrade *bool  `json:"canAutoUpgrade"`
	BlockedReason  string `json:"blockedReason"`
	// Manifest is the latest release's, not that of a pinned one.
	Manifest struct {
		Breaking bool `json:"breaking"`
		CRDs     struct {
			MinServer string `json:"minServer"`
		} `json:"crds"`
	} `json:"manifest"`
}

func (v serverUpdateState) targetsLatest(pin string) bool {
	return v.NeedsUpdate && (pin == "" || pin == v.Latest)
}

func (v serverUpdateState) tooOld() bool {
	min := v.Manifest.CRDs.MinServer
	return min != "" && versionLess(v.Current, min)
}

func (v serverUpdateState) breakingAhead(pin string) bool {
	return v.targetsLatest(pin) && v.Manifest.Breaking && !v.tooOld()
}

// blocked is why the server will refuse this upgrade, or "". A pin skips
// every reason but a server too old for the release, which servers up to
// v0.58.0 don't put into blockedReason.
func (v serverUpdateState) blocked(pin string) string {
	if !v.targetsLatest(pin) {
		return ""
	}
	if v.tooOld() {
		return fmt.Sprintf("it needs kuso %[1]s or newer and this server runs %[2]s. Read the release notes of %[1]s, which list breaking changes, then install it first: `kuso upgrade --version %[1]s`",
			v.Manifest.CRDs.MinServer, v.Current)
	}
	if pin == "" && v.CanAutoUpgrade != nil && !*v.CanAutoUpgrade {
		return v.BlockedReason
	}
	return ""
}

// unfinishedUpgrade describes the last update when it stopped before it was
// done, else "". The server rolls first, so its version alone can't tell.
// Best-effort: a server with update checks off has no status to read.
func unfinishedUpgrade() string {
	resp, err := api.RawGet("/api/system/update/status")
	if checkRespErr(resp, err) != nil {
		return ""
	}
	var s struct {
		Phase   string `json:"phase"`
		Message string `json:"message"`
	}
	if json.Unmarshal(resp.Body(), &s) != nil {
		return ""
	}
	switch s.Phase {
	case "failed", "rolled-back", "rollback-failed":
		return s.Phase + ": " + s.Message
	}
	return ""
}

// waitForUpgrade polls /api/system/update/status, printing each phase
// change, until the updater reports a terminal phase. Shared by
// `kuso upgrade` and `kuso upgrade status --wait`.
func waitForUpgrade(timeout time.Duration) error {
	var lastPhase string
	p := newPoller(3*time.Second, timeout, maxUpgradePollFailures)
	err := p.run("update status", func() (*resty.Response, error) {
		return api.RawGet("/api/system/update/status")
	}, func(body []byte) (bool, error) {
		var s struct {
			Phase   string `json:"phase"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(body, &s)
		if s.Phase != "" && s.Phase != lastPhase {
			if s.Message != "" {
				fmt.Printf("==> %s — %s\n", s.Phase, s.Message)
			} else {
				fmt.Printf("==> %s\n", s.Phase)
			}
			lastPhase = s.Phase
		}
		terminal, err := classifyUpgradePhase(s.Phase, s.Message)
		return terminal, err
	})
	if errors.Is(err, errPollTimeout) {
		return fmt.Errorf("%w; the upgrade may still be running, re-attach with 'kuso upgrade status --wait'", err)
	}
	if err != nil {
		return err
	}
	fmt.Println("Upgrade finished.")
	return nil
}

var upgradeStatusWait bool

var upgradeStatusCmd = &cobra.Command{
	Use:   "status",
	Short: "Show the server's update job state; --wait blocks until it finishes",
	Long: `Print the phase of the most recent server update (started by
'kuso upgrade', the web UI's Update button, or POST /api/system/update).

With --wait, block until that update reaches a terminal phase: exit 0 on
"done", non-zero on "failed" / "rolled-back" / "rollback-failed" or on
timeout. Brief API outages while the server pod is replaced are
tolerated.`,
	Example: `  kuso upgrade status           # one-shot
  kuso upgrade status --wait    # block until the running update finishes`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		if upgradeStatusWait {
			return waitForUpgrade(upgradeTimeout)
		}
		resp, err := api.RawGet("/api/system/update/status")
		if _, verr := pollVerdict("update status", resp, err); verr != nil {
			return verr
		}
		var s struct {
			Phase   string `json:"phase"`
			Message string `json:"message"`
			Started string `json:"started"`
			Updated string `json:"updated"`
		}
		if err := json.Unmarshal(resp.Body(), &s); err != nil {
			return fmt.Errorf("decode update status: %w", err)
		}
		if s.Phase == "" {
			fmt.Println("No update has run on this server.")
			return nil
		}
		fmt.Printf("Phase:   %s\nMessage: %s\nStarted: %s\nUpdated: %s\n", s.Phase, s.Message, s.Started, s.Updated)
		return nil
	},
}

var upgradeResolveKeep, upgradeResolveTake, upgradeResolveRetry bool

var upgradeResolveCmd = &cobra.Command{
	Use:   "resolve <kind/name>",
	Short: "Decide about a platform piece an update couldn't change on its own",
	Long: `After an update kuso-server brings its own Deployments, CronJobs and
ConfigMaps to the new release and keeps what was changed on this cluster.
Two cases need a decision; 'kuso needs' and Settings, Health name them:

  a conflict     you and the release changed the same field:
                 --keep-mine or --take-release
  a failed one   the new version didn't come up and the old one was put
                 back: --retry, or --keep-mine to stay on the old one until
                 a release changes it

It takes effect within seconds, without running the update again.`,
	Example: `  kuso upgrade resolve configmap/kuso-prometheus-config --keep-mine
  kuso upgrade resolve deployment/kuso-registry --retry`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		answer, err := upgradeResolveAnswer(upgradeResolveKeep, upgradeResolveTake, upgradeResolveRetry)
		if err != nil {
			return err
		}
		body, err := json.Marshal(map[string]string{"object": args[0], "answer": answer})
		if err != nil {
			return err
		}
		resp, err := api.RawPost("/api/system/update/resolve", body, "application/json")
		if err := checkRespErr(resp, err); err != nil {
			return err
		}
		fmt.Printf("%s: %s. kuso applies it within a minute; 'kuso needs' shows if anything is left.\n", args[0], answer)
		return nil
	},
}

// upgradeResolveAnswer picks the answer from the three flags. Cobra counts
// --keep-mine=false as a flag that was given, so "one required" passes with
// none of them true.
func upgradeResolveAnswer(keep, take, retry bool) (string, error) {
	switch {
	case keep:
		return "keep-mine", nil
	case take:
		return "take-release", nil
	case retry:
		return "retry", nil
	}
	return "", fmt.Errorf("pass one of --keep-mine, --take-release, --retry")
}

// maxUpgradePollFailures is how many consecutive transient status-poll
// failures (3s apart) are tolerated: about a minute, enough for the API
// pod to be replaced.
const maxUpgradePollFailures = 20

// classifyUpgradePhase decides whether an update-status phase is terminal.
// It matches the phase vocabulary the in-cluster updater actually writes
// (updater.go UpdateStatus.Phase): pending | applying-crds | rolling-server
// | reverting | rolling-operator | delivering-manifests | done | failed, plus rolled-back / rollback-failed from
// the auto-rollback path. The capitalized aliases ("Done", "Succeeded",
// "Failed", "Error") are defensive only — the updater never emits them, and
// matching ONLY those is what made a successful upgrade ("done") fall through
// to a false "timed out after 15m". Returns terminal=false for non-terminal
// (or empty/unknown) phases so the caller keeps polling.
func classifyUpgradePhase(phase, message string) (terminal bool, err error) {
	switch phase {
	case "done", "Done", "Succeeded":
		return true, nil
	case "rolled-back":
		// Upgrade failed but the updater auto-rolled back to the prior
		// version — the instance is healthy on the OLD tag.
		return true, fmt.Errorf("upgrade failed and was rolled back to the previous version: %s", message)
	case "failed", "Failed", "Error", "rollback-failed":
		return true, fmt.Errorf("upgrade failed: %s", message)
	default:
		return false, nil
	}
}

// upgradeWaitDefault matches the updater Job's deadline
// (server-go/internal/updater/job.go updateJobDeadline): a slow but healthy
// update can take ~25min, so a shorter wait reported a timeout mid-roll.
const upgradeWaitDefault = 45 * time.Minute

func init() {
	rootCmd.AddCommand(upgradeCmd)
	upgradeCmd.AddCommand(upgradeStatusCmd)
	upgradeCmd.AddCommand(upgradeResolveCmd)
	upgradeResolveCmd.Flags().BoolVar(&upgradeResolveKeep, "keep-mine", false, "keep this cluster's values, or stay on the old version after a failed update")
	upgradeResolveCmd.Flags().BoolVar(&upgradeResolveTake, "take-release", false, "take the release's values for the conflicting fields")
	upgradeResolveCmd.Flags().BoolVar(&upgradeResolveRetry, "retry", false, "try a failed update again")
	upgradeResolveCmd.MarkFlagsMutuallyExclusive("keep-mine", "take-release", "retry")
	upgradeResolveCmd.MarkFlagsOneRequired("keep-mine", "take-release", "retry")
	upgradeStatusCmd.Flags().BoolVar(&upgradeStatusWait, "wait", false, "block until the update reaches a terminal phase; non-zero exit on failure")
	upgradeStatusCmd.Flags().DurationVar(&upgradeTimeout, "timeout", upgradeWaitDefault, "how long --wait waits")
	upgradeCmd.Flags().BoolVar(&upgradeCheck, "check", false, "only print version info, don't upgrade")
	upgradeCmd.Flags().BoolVar(&upgradeRefresh, "refresh", false, "force a synchronous GitHub poll instead of using the 6h-cached value")
	upgradeCmd.Flags().BoolVar(&upgradeForce, "force", false, "apply the running version again when there is no newer one")
	upgradeCmd.Flags().StringVar(&upgradeVersion, "version", "", "pin to a specific release tag (e.g. v0.7.13)")
	upgradeCmd.Flags().BoolVarP(&upgradeYes, "yes", "y", false, "skip the confirmation prompt")
	upgradeCmd.Flags().BoolVar(&upgradeAllowUnverified, "allow-unverified", false, "accept a release whose release.json can't pin its assets or updater image by hash (older releases); the server refuses them otherwise")
	upgradeCmd.Flags().DurationVar(&upgradeTimeout, "timeout", upgradeWaitDefault, "how long to wait for the update to finish")
	upgradeCmd.Flags().BoolVar(&upgradeAllowDowngrade, "allow-downgrade", false, "allow --version to roll back to a release older than the running one (admin only)")
}
