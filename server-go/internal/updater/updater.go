// Package updater is the self-update subsystem. It polls the GitHub
// releases API for the latest tag's manifest, caches it in the
// existing sqlite DB, and exposes:
//
//	GET  /api/system/version   → current + latest + canAutoUpgrade
//	POST /api/system/update    → schedules a Job that applies CRDs +
//	                             rolls server + operator
//
// Design choices that bit me on previous PaaS attempts:
//
//   - The handler must NOT shell out to kubectl. The server gets
//     killed mid-update; the cluster keeps running. So the actual
//     work is delegated to a kube Job in the kuso-system namespace,
//     and the server just creates it + watches a status ConfigMap.
//   - CRD migration safety is encoded in release.json, not inferred
//     at update time. Today every release is "additive" so this is
//     trivial; but the structure is here so a v0.6 with a rename
//     can ship the pre-rewrite step in the manifest.
package updater

import (
	"cmp"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/db"
	"kuso/server/internal/kube"
	"kuso/server/internal/placement"
)

// Manifest is the wire shape of release.json that we publish on every
// GitHub release. Keep it stable — old kuso instances pulling a new
// release manifest must still be able to parse the bits they care
// about. New optional fields are fine; renaming or removing is not.
type Manifest struct {
	Version     string             `json:"version"`
	PublishedAt time.Time          `json:"publishedAt"`
	Components  ManifestComponents `json:"components"`
	CRDs        ManifestCRDs       `json:"crds"`
	// Manifests points at the release's upgrade-manifests.yaml — the
	// non-workload platform resources (RBAC, ServiceAccounts,
	// PriorityClasses, NetworkPolicies, PDBs) the updater Job applies
	// before rolling images so self-updating installs don't drift.
	// Optional: absent on releases that predate the bundle.
	Manifests ManifestBundle `json:"manifests,omitempty"`
	Notes     string         `json:"notes,omitempty"`
	Breaking  bool           `json:"breaking,omitempty"`
	// Platforms the release's images are built for. Empty on releases that
	// predate the field, which are linux/amd64 only.
	Platforms []string `json:"platforms,omitempty"`
}

// ManifestBundle references an applyable YAML asset on the release.
// SHA256 (hex) pins the asset bytes under the release.json signature;
// the updater Job refuses to apply a download that doesn't match.
// Empty on releases cut before v0.31.0's successor.
type ManifestBundle struct {
	URL    string `json:"url"`
	SHA256 string `json:"sha256,omitempty"`
}

type ManifestComponents struct {
	Server   ComponentRef `json:"server"`
	Operator ComponentRef `json:"operator"`
	// Updater is the in-cluster Job image that performs the rollout
	// (kubectl-set-image + CRD apply). Optional in old release.json
	// payloads — when missing we fall back to
	// ghcr.io/sislelabs/kuso-updater:<version>, then to :latest.
	Updater ComponentRef `json:"updater,omitempty"`
}

type ComponentRef struct {
	Image string `json:"image"`
}

type ManifestCRDs struct {
	URL        string      `json:"url"`
	SHA256     string      `json:"sha256,omitempty"` // see ManifestBundle.SHA256
	MinServer  string      `json:"minServer,omitempty"`
	Migrations []Migration `json:"migrations,omitempty"`
}

// Migration classifies a CRD change. The Kind drives whether we can
// auto-apply, and pre-rewrite scripts (when present) run BEFORE the
// new CRD lands so we can rename fields without losing data.
type Migration struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"`           // KusoService / KusoEnvironment / etc.
	Change     string `json:"kind_of_change"` // additive | defaulted | renamed | destructive
	PreRewrite string `json:"preRewrite,omitempty"`
}

// State is what we cache in DB. Includes the raw manifest so the UI
// can render notes without round-tripping to GitHub on every poll.
type State struct {
	Current        string    `json:"current"`
	Latest         string    `json:"latest"`
	Manifest       *Manifest `json:"manifest,omitempty"`
	NeedsUpdate    bool      `json:"needsUpdate"`
	CanAutoUpgrade bool      `json:"canAutoUpgrade"`
	BlockedReason  string    `json:"blockedReason,omitempty"`
	// WaitUntil is when the release-age wait ends, set while that wait is
	// all that keeps the update from being one click.
	WaitUntil      time.Time `json:"waitUntil,omitzero"`
	LastChecked    time.Time `json:"lastChecked,omitzero"`
	LastCheckError string    `json:"lastCheckError,omitempty"`
}

// Service polls GH and serves State. Construct with New + start with
// Run in a goroutine.
type Service struct {
	DB        *db.DB
	Kube      *kube.Client
	Namespace string // server namespace (where deploy/kuso-server lives)
	Repo      string // "sislelabs/kuso" — where releases are published
	Current   string // server's running version, baked at build time
	Logger    *slog.Logger
	Interval  time.Duration
	// Notify receives update.available once per new version. nil = off.
	Notify EventEmitter

	settings settingStore // test seam; defaults to DB
	// told mirrors the announced settings this process wrote (notify.go).
	told sync.Map

	// startMu makes StartUpdateWith single-flight within this replica; the
	// active-Job check covers other replicas and earlier calls.
	startMu sync.Mutex
	freshMu sync.Mutex

	mu    sync.RWMutex
	state State
	etag  string // for If-None-Match on the GH releases endpoint
	// rejectedTag is the release the last poll refused on verification.
	rejectedTag string
	client      *http.Client
}

// New builds a Service with sensible defaults. Repo overridable for
// air-gapped deployments that mirror releases internally.
func New(database *db.DB, kc *kube.Client, namespace, current string, logger *slog.Logger) *Service {
	return &Service{
		DB:        database,
		Kube:      kc,
		Namespace: namespace,
		Repo:      envOrDefault("KUSO_RELEASES_REPO", "sislelabs/kuso"),
		Current:   current,
		Logger:    logger,
		Interval:  6 * time.Hour,
		state: State{
			Current:     current,
			LastChecked: time.Time{},
		},
		client: &http.Client{Timeout: 15 * time.Second},
	}
}

// Run polls the GH releases endpoint forever. First tick is
// immediate so the UI has a real "latest" within 30s of boot.
func (s *Service) Run(ctx context.Context) {
	t := time.NewTicker(s.Interval)
	defer t.Stop()
	// The updater Job replaces this process mid-run, so its outcome is
	// read back from the status ConfigMap: once at boot (the new server
	// after a roll) and every minute (a rollback leaves the old one up).
	outcome := time.NewTicker(time.Minute)
	defer outcome.Stop()
	s.tick(ctx)
	s.checkUpdateOutcome(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.tick(ctx)
		case <-outcome.C:
			s.checkUpdateOutcome(ctx)
		}
	}
}

// State returns a copy of the current cached state. Safe to call
// from any goroutine — the handler does this on every request.
func (s *Service) State() State {
	s.mu.RLock()
	defer s.mu.RUnlock()
	cp := s.state
	return cp
}

// FreshState is State, after a check when this replica's own is missing or
// old: only the leader polls.
func (s *Service) FreshState(ctx context.Context) State {
	if !s.State().stale(s.Interval, time.Now()) {
		return s.State()
	}
	s.freshMu.Lock()
	defer s.freshMu.Unlock()
	if s.State().stale(s.Interval, time.Now()) {
		// A caller that goes away must not leave a failed check behind.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		s.pollOnce(ctx)
	}
	return s.State()
}

const retryFailedCheck = 5 * time.Minute

func (st State) stale(every time.Duration, now time.Time) bool {
	age := now.Sub(st.LastChecked)
	return st.LastChecked.IsZero() || age > every+time.Minute || st.LastCheckError != "" && age > retryFailedCheck
}

// Refresh runs one synchronous poll against the GH releases endpoint
// and returns the freshly-updated State. Used by the manual
// "Check for updates" button so the user doesn't have to wait for
// the 6h background ticker. ctx is honoured — callers should pass a
// short-bounded context so a slow upstream doesn't pin the request.
func (s *Service) Refresh(ctx context.Context) State {
	s.tick(ctx)
	return s.State()
}

func (s *Service) tick(ctx context.Context) {
	if s.pollOnce(ctx) {
		s.maybeNotifyAvailable(ctx, s.State())
		return
	}
	s.mu.RLock()
	tag, reason := s.rejectedTag, s.state.LastCheckError
	s.mu.RUnlock()
	if tag != "" {
		s.notifyRejected(ctx, tag, reason)
	}
}

// errRefused marks a release that was downloaded and did not verify.
var errRefused = errors.New("verify manifest signature")

// isVerificationError reports whether a poll error means the release
// itself was refused (signature / unsigned-manifest gate), as opposed to
// GitHub not answering for the release, its manifest or its signature.
func isVerificationError(err error) bool {
	return errors.Is(err, errRefused)
}

// pollOnce refreshes state from GitHub; reports whether the poll succeeded.
func (s *Service) pollOnce(ctx context.Context) bool {
	tag, manifest, err := s.fetchLatest(ctx)
	now := time.Now().UTC()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state.LastChecked = now
	s.rejectedTag = ""
	if err != nil {
		if isVerificationError(err) {
			s.rejectedTag = tag
		}
		s.state.LastCheckError = err.Error()
		s.Logger.Warn("updater: poll", "err", err)
		return false
	}
	s.state.LastCheckError = ""
	s.state.Latest = tag
	s.state.Manifest = manifest
	s.state.NeedsUpdate = compareTags(s.Current, tag) < 0
	reason, waitUntil := s.upgradeBlock(manifest)
	s.state.CanAutoUpgrade = reason == ""
	s.state.BlockedReason = reason
	s.state.WaitUntil = waitUntil
	return true
}

// fetchLatest queries the GH releases endpoint then downloads the
// release.json artifact. Returns (tag, manifest, error). 304 from GH
// is not an error — we just keep the cached manifest.
func (s *Service) fetchLatest(ctx context.Context) (string, *Manifest, error) {
	url := fmt.Sprintf("https://api.github.com/repos/%s/releases/latest", s.Repo)
	req, _ := http.NewRequestWithContext(ctx, "GET", url, nil)
	req.Header.Set("Accept", "application/vnd.github+json")
	// etag is shared between the periodic ticker and Refresh().
	// Read/write under mu so concurrent callers don't tear the
	// string and burn the GH rate limit on a flopped ETag.
	s.mu.RLock()
	cachedETag := s.etag
	s.mu.RUnlock()
	if cachedETag != "" {
		req.Header.Set("If-None-Match", cachedETag)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return "", nil, fmt.Errorf("gh releases: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotModified {
		// Cached state still good.
		s.mu.RLock()
		defer s.mu.RUnlock()
		return s.state.Latest, s.state.Manifest, nil
	}
	if resp.StatusCode == http.StatusNotFound {
		return "", nil, errors.New("no releases published yet")
	}
	if resp.StatusCode != 200 {
		return "", nil, fmt.Errorf("gh releases: status %d", resp.StatusCode)
	}
	// Capture the ETag but DON'T cache it yet. Caching it here — before
	// the manifest is decoded and its signature verified — means a
	// malformed or unverifiable release would still poison the cache:
	// the next poll sends If-None-Match, gets 304 Not Modified, and
	// never re-attempts, silently wedging the updater on a bad release.
	// We only commit the ETag on the success paths below (synthesized
	// pre-manifest release, or a fully decoded + verified manifest).
	newETag := resp.Header.Get("ETag")
	saveETag := func() {
		if newETag == "" {
			return
		}
		s.mu.Lock()
		s.etag = newETag
		s.mu.Unlock()
	}
	var rel struct {
		TagName string `json:"tag_name"`
		Body    string `json:"body"`
		Assets  []struct {
			Name               string `json:"name"`
			BrowserDownloadURL string `json:"browser_download_url"`
		} `json:"assets"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&rel); err != nil {
		return "", nil, fmt.Errorf("decode release: %w", err)
	}

	manifestURL := ""
	for _, a := range rel.Assets {
		if a.Name == "release.json" {
			manifestURL = a.BrowserDownloadURL
			break
		}
	}
	if manifestURL == "" {
		// Pre-manifest releases (anything before we shipped the
		// updater): synthesize a minimal manifest. This means the
		// server still surfaces "latest=v0.4.2" even when there's no
		// release.json, and `canAutoUpgrade=false` because we don't
		// know what migrations might be needed.
		//
		// SECURITY: a release with no release.json has no signature to
		// verify against, so synthesizing a manifest here would let an
		// attacker who can publish (or spoof) a GH release ship an
		// unsigned upgrade past the whole verifyManifestSignature gate.
		// Fail closed when signing is configured — see synthAllowed.
		if err := s.synthAllowed(rel.TagName); err != nil {
			return rel.TagName, nil, err
		}
		saveETag()
		return rel.TagName, &Manifest{
			Version: rel.TagName,
			Notes:   rel.Body,
		}, nil
	}

	mreq, _ := http.NewRequestWithContext(ctx, "GET", manifestURL, nil)
	mresp, err := s.client.Do(mreq)
	if err != nil {
		return rel.TagName, nil, fmt.Errorf("fetch manifest: %w", err)
	}
	defer mresp.Body.Close()
	if mresp.StatusCode != 200 {
		return rel.TagName, nil, fmt.Errorf("manifest: status %d", mresp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(mresp.Body, 1<<20))
	if err != nil {
		return rel.TagName, nil, fmt.Errorf("read manifest: %w", err)
	}
	// Signature verification. KUSO_REQUIRE_SIGNATURES defaults to
	// true and is the single source of truth: any verification
	// problem (including no-key-no-signature) refuses the update
	// when require is on. The previous version special-cased
	// ErrUnsignedNoKey to always proceed — meaning a shipped binary
	// with an empty releasekey.pub silently accepted every release.
	// That made the embed cosmetic. Now: require=true blocks the
	// no-key path with a clear "wire a key" message; require=false
	// keeps the legacy log-and-proceed behaviour for installs that
	// haven't rolled out keys yet.
	if err := s.verifyManifestSignature(ctx, rel.Assets, body); err != nil {
		if requireSignatures() {
			if errors.Is(err, ErrUnsignedNoKey) {
				return rel.TagName, nil, fmt.Errorf("%w: no public key configured and no signature attached — generate one via hack/release-keygen.sh, commit releasekey.pub, OR set KUSO_REQUIRE_SIGNATURES=false to opt out (data-loss-class hole)", errRefused)
			}
			return rel.TagName, nil, err
		}
		// require=false path — log + proceed. Distinguish the
		// no-key sub-case so monitors can differentiate "haven't
		// configured yet" from "real verification failure."
		if errors.Is(err, ErrUnsignedNoKey) {
			s.Logger.Warn("updater: unsigned release accepted (no public key configured AND KUSO_REQUIRE_SIGNATURES=false)",
				"version", rel.TagName,
				"hint", "set KUSO_REQUIRE_SIGNATURES=true once releasekey.pub is wired")
		} else {
			s.Logger.Warn("updater: signature problem accepted under KUSO_REQUIRE_SIGNATURES=false",
				"version", rel.TagName, "err", err,
				"hint", "set KUSO_REQUIRE_SIGNATURES=true to enforce")
		}
	}
	var m Manifest
	if err := json.Unmarshal(body, &m); err != nil {
		return rel.TagName, nil, fmt.Errorf("parse manifest: %w", err)
	}
	if m.Version == "" {
		m.Version = rel.TagName
	}
	// A validly signed release.json from an older release, attached to
	// the newest tag, would otherwise roll every cluster back to it.
	if m.Version != rel.TagName {
		return rel.TagName, nil, fmt.Errorf("%w: release.json is for %s but is attached to %s", errRefused, m.Version, rel.TagName)
	}
	if m.Notes == "" {
		m.Notes = rel.Body
	}
	defaultComponentImages(&m)
	// Fully decoded + signature-checked (or explicitly accepted under
	// require=false). Safe to cache the ETag now so the next poll can
	// short-circuit on 304.
	saveETag()
	return m.Version, &m, nil
}

// fetchVersion is fetchLatest's pinned cousin. Given a tag like
// "v0.7.13", grab the GH release by name and parse its release.json.
// Used by StartUpdateWith when the caller passes an explicit version.
//
// Why no caching: pinned upgrades are rare (probably a fix-forward or
// rollback), so we don't bother adding state. The 1-2s round-trip is
// fine; the caller already accepted a multi-minute job anyway.
func (s *Service) fetchVersion(ctx context.Context, version string) (*Manifest, error) {
	if !ValidVersion(version) {
		return nil, fmt.Errorf("invalid release version %q (want vX.Y.Z)", version)
	}
	url := fmt.Sprintf("https://api.github.com/repos/%s/releases/tags/%s", s.Repo, version)
	req, _ := http.NewRequestWithContext(ctx, "GET", url, nil)
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("gh release: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("no release tagged %s", version)
	}
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("gh release: status %d", resp.StatusCode)
	}
	var rel struct {
		TagName string `json:"tag_name"`
		Body    string `json:"body"`
		Assets  []struct {
			Name               string `json:"name"`
			BrowserDownloadURL string `json:"browser_download_url"`
		} `json:"assets"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&rel); err != nil {
		return nil, fmt.Errorf("decode release: %w", err)
	}
	manifestURL := ""
	for _, a := range rel.Assets {
		if a.Name == "release.json" {
			manifestURL = a.BrowserDownloadURL
			break
		}
	}
	if manifestURL == "" {
		// No release.json for that version. Synthesize a minimal one;
		// the updater image still knows how to roll the deploy from
		// just the version tag. Worst case we miss the migration
		// classification — pinned upgrades trust the user.
		//
		// SECURITY: same fail-closed gate as fetchLatest. A pinned
		// upgrade is exactly the path an attacker prefers (name an old,
		// unsigned tag), so with a signing key configured we refuse to
		// synthesize an unverifiable manifest rather than deploy it.
		if err := s.synthAllowed(rel.TagName); err != nil {
			return nil, err
		}
		return &Manifest{
			Version: rel.TagName,
			Notes:   rel.Body,
			Components: ManifestComponents{
				Server:   ComponentRef{Image: fmt.Sprintf("ghcr.io/sislelabs/kuso-server-go:%s", rel.TagName)},
				Operator: ComponentRef{Image: fmt.Sprintf("ghcr.io/sislelabs/kuso-operator:%s", rel.TagName)},
			},
			CRDs: ManifestCRDs{
				URL: fmt.Sprintf("https://github.com/%s/releases/download/%s/crds.yaml", s.Repo, rel.TagName),
			},
		}, nil
	}
	mreq, _ := http.NewRequestWithContext(ctx, "GET", manifestURL, nil)
	mresp, err := s.client.Do(mreq)
	if err != nil {
		return nil, fmt.Errorf("fetch manifest: %w", err)
	}
	defer mresp.Body.Close()
	if mresp.StatusCode != 200 {
		return nil, fmt.Errorf("manifest: status %d", mresp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(mresp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("read manifest: %w", err)
	}
	// Signature verification — same gate as fetchLatest. Pinned
	// upgrades shouldn't bypass signing because that's exactly the
	// path an attacker would prefer (server picks an old, unsigned
	// tag). KUSO_REQUIRE_SIGNATURES=true makes a missing signature
	// a hard error; otherwise we warn and proceed for compat with
	// pre-signing releases.
	relAssets := make([]struct {
		Name               string `json:"name"`
		BrowserDownloadURL string `json:"browser_download_url"`
	}, len(rel.Assets))
	for i, a := range rel.Assets {
		relAssets[i].Name = a.Name
		relAssets[i].BrowserDownloadURL = a.BrowserDownloadURL
	}
	if err := s.verifyManifestSignature(ctx, relAssets, body); err != nil {
		if requireSignatures() {
			if errors.Is(err, ErrUnsignedNoKey) {
				return nil, fmt.Errorf("%w: no public key configured — generate via hack/release-keygen.sh OR set KUSO_REQUIRE_SIGNATURES=false", errRefused)
			}
			return nil, err
		}
		if s.Logger != nil {
			if errors.Is(err, ErrUnsignedNoKey) {
				s.Logger.Warn("updater: unsigned release accepted (no public key AND KUSO_REQUIRE_SIGNATURES=false)",
					"hint", "set KUSO_REQUIRE_SIGNATURES=true once releasekey.pub is wired")
			} else {
				s.Logger.Warn("updater: manifest signature check failed",
					"version", rel.TagName, "err", err)
			}
		}
	}
	var m Manifest
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, fmt.Errorf("parse manifest: %w", err)
	}
	if m.Version == "" {
		m.Version = rel.TagName
	}
	if m.Notes == "" {
		m.Notes = rel.Body
	}
	defaultComponentImages(&m)
	return &m, nil
}

// defaultComponentImages fills a missing server/operator image with the
// version-tagged default (same shape as the synthesized-manifest path).
// A malformed/partial manifest must not blank a Deployment image on roll.
// It does NOT correct a wrong-but-present tag — that's release-time's job.
func defaultComponentImages(m *Manifest) {
	if m.Components.Server.Image == "" {
		m.Components.Server.Image = fmt.Sprintf("ghcr.io/sislelabs/kuso-server-go:%s", m.Version)
	}
	if m.Components.Operator.Image == "" {
		m.Components.Operator.Image = fmt.Sprintf("ghcr.io/sislelabs/kuso-operator:%s", m.Version)
	}
}

// upgradeBlock returns why the user can't hit "Update" without reading
// docs ("" when they can), and the time the release-age wait ends when
// that wait is the only thing in the way. The server is conservative —
// any "destructive" migration in the chain forces manual.
//
// Canary gate: KUSO_UPDATE_MIN_AGE_HOURS (default 24) requires a
// release to have been published at least that long ago before we
// surface it as auto-upgradable. This is the staged-rollout primitive
// — early adopters set the env to 0 (or run --version pin), and most
// installs pick up the upgrade only after canary clusters have soaked
// it for a day. Set KUSO_UPDATE_CHANNEL=canary to bypass the gate
// entirely.
func (s *Service) upgradeBlock(m *Manifest) (string, time.Time) {
	if m == nil {
		return "no manifest published for this release", time.Time{}
	}
	// Before the breaking check: it names the release to install first.
	if reason := s.minServerBlock(m); reason != "" {
		return reason, time.Time{}
	}
	if m.Breaking {
		return "release marked as breaking — see release notes", time.Time{}
	}
	for _, mg := range m.CRDs.Migrations {
		switch strings.ToLower(mg.Change) {
		case "destructive":
			return fmt.Sprintf("migration %s is destructive", mg.ID), time.Time{}
		case "additive", "defaulted", "renamed", "":
			// All safe to auto-apply.
		default:
			return fmt.Sprintf("unknown migration kind %q in %s", mg.Change, mg.ID), time.Time{}
		}
	}
	if reason := canaryGateReason(m); reason != "" {
		return reason, canaryGateEnds(m)
	}
	return "", time.Time{}
}

// canaryGateReason returns "" when the release is old enough to roll
// out automatically, or a human-readable reason when the canary
// window hasn't elapsed yet. KUSO_UPDATE_CHANNEL=canary opts into
// pre-soak rollouts (early-adopter clusters, the operator's own
// dogfood box). The default channel waits soakHours.
func canaryGateReason(m *Manifest) string {
	ends := canaryGateEnds(m)
	if ends.IsZero() {
		return ""
	}
	return fmt.Sprintf("canary window: release is %s old, need %s — set KUSO_UPDATE_CHANNEL=canary to bypass",
		time.Since(m.PublishedAt).Round(time.Minute), time.Until(ends).Round(time.Minute))
}

// canaryGateEnds is when the release is old enough, or zero when it
// already is.
func canaryGateEnds(m *Manifest) time.Time {
	if getenv("KUSO_UPDATE_CHANNEL") == "canary" {
		return time.Time{}
	}
	if m.PublishedAt.IsZero() {
		// No timestamp on the manifest — old release.json shape.
		// Don't block (older auto-upgrades shouldn't suddenly hang
		// because we can't tell their age).
		return time.Time{}
	}
	soakHours := 24
	if v := getenv("KUSO_UPDATE_MIN_AGE_HOURS"); v != "" {
		if n := parseIntDefault(v, soakHours); n >= 0 {
			soakHours = n
		}
	}
	ends := m.PublishedAt.Add(time.Duration(soakHours) * time.Hour)
	if !time.Now().Before(ends) {
		return time.Time{}
	}
	return ends
}

// minServerBlock returns why this server is too old for the release, naming
// the one to install first, or "". hack/release.sh sets crds.minServer to the
// newest breaking release before this one, so a later release can't hide it.
func (s *Service) minServerBlock(m *Manifest) string {
	if m == nil {
		return ""
	}
	min := strings.TrimSpace(m.CRDs.MinServer)
	if min == "" || compareTags(s.Current, min) >= 0 {
		return ""
	}
	notes := "Its release notes list breaking changes; read them first."
	if m.Breaking {
		notes = "Read the release notes of both first."
	}
	return fmt.Sprintf("%s needs kuso %s or newer and this server runs %s. Install %s first: `kuso upgrade --version %s`. %s",
		m.Version, min, s.Current, min, min, notes)
}

// platformBlock says why m can't run on this cluster's nodes, or "". The
// server, operator and updater pods may land on any node that isn't cordoned.
func (s *Service) platformBlock(ctx context.Context, m *Manifest) (string, error) {
	platforms := m.Platforms
	if len(platforms) == 0 {
		platforms = []string{"linux/amd64"}
	}
	nodes, err := s.Kube.ListNodesOrLive(ctx)
	if err != nil {
		return "", fmt.Errorf("list nodes: %w", err)
	}
	for i := range nodes {
		arch := placement.NodeArch(&nodes[i])
		if arch == "" || nodes[i].Spec.Unschedulable || slices.Contains(platforms, "linux/"+arch) {
			continue
		}
		return fmt.Sprintf("%s has no %s images, and node %s is %s: kuso's own pods couldn't start there. Pick a release built for %s, or cordon that node first.",
			m.Version, arch, nodes[i].Name, arch, arch), nil
	}
	return "", nil
}

// parseIntDefault parses s as an int, returning fallback when s
// doesn't parse cleanly. Avoids pulling strconv just for this one
// call site.
func parseIntDefault(s string, fallback int) int {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return fallback
		}
		n = n*10 + int(c-'0')
	}
	return n
}

// compareTags returns -1, 0, 1 for vA<B, ==, >. Tolerates the v
// prefix and pre-release suffixes (-rc.1, -beta.2) by string compare
// after the numeric segments — fine for our single-stream release
// cadence.
func compareTags(a, b string) int {
	a = strings.TrimPrefix(a, "v")
	b = strings.TrimPrefix(b, "v")
	if a == b {
		return 0
	}
	pa := splitVer(a)
	pb := splitVer(b)
	for i := 0; i < 3; i++ {
		if pa[i] != pb[i] {
			if pa[i] < pb[i] {
				return -1
			}
			return 1
		}
	}
	return comparePre(preRelease(a), preRelease(b))
}

// CompareVersions orders release versions: negative when a is older than b.
func CompareVersions(a, b string) int { return compareTags(a, b) }

func preRelease(v string) string {
	v, _, _ = strings.Cut(v, "+")
	_, pre, _ := strings.Cut(v, "-")
	return pre
}

// comparePre orders semver pre-release suffixes: none is newest, numeric
// parts compare as numbers and sort before words.
func comparePre(a, b string) int {
	switch {
	case a == b:
		return 0
	case a == "":
		return 1
	case b == "":
		return -1
	}
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(as) && i < len(bs); i++ {
		if as[i] == bs[i] {
			continue
		}
		an, aErr := strconv.ParseUint(as[i], 10, 64)
		bn, bErr := strconv.ParseUint(bs[i], 10, 64)
		switch {
		case aErr == nil && bErr == nil:
			return cmp.Compare(an, bn)
		case aErr == nil:
			return -1
		case bErr == nil:
			return 1
		}
		return strings.Compare(as[i], bs[i])
	}
	return cmp.Compare(len(as), len(bs))
}

func splitVer(s string) [3]int {
	parts := strings.SplitN(s, ".", 3)
	out := [3]int{}
	for i := 0; i < 3 && i < len(parts); i++ {
		// Strip pre-release suffix from the patch number.
		seg := parts[i]
		if dash := strings.IndexByte(seg, '-'); dash >= 0 {
			seg = seg[:dash]
		}
		n := 0
		for _, c := range seg {
			if c < '0' || c > '9' {
				break
			}
			n = n*10 + int(c-'0')
		}
		out[i] = n
	}
	return out
}

// ----- Update execution ----------------------------------------------

const updateConfigMapName = "kuso-update-status"

// UpdateStatus is what the UI polls during an in-flight update.
// Written to a ConfigMap by the updater Job + read by us; the Job
// keeps writing until it exits, so we always see the last reported
// step.
type UpdateStatus struct {
	Phase   string    `json:"phase"` // pending | applying-crds | rolling-server | reverting | rolling-operator | delivering-manifests | done | failed
	Message string    `json:"message,omitempty"`
	Started time.Time `json:"started"`
	Updated time.Time `json:"updated"`
}

// UpdateOptions are per-request overrides for StartUpdateWith.
type UpdateOptions struct {
	// AllowUnverified accepts a release whose signed release.json lacks
	// the sha256 of an asset it applies or the digest of its updater
	// image (releases shipped before those fields existed). Off by
	// default; every refusal names this override.
	AllowUnverified bool
	// AllowDowngrade lets a pinned version older than the running one
	// through. Without it a pinned downgrade is refused, so an old signed
	// release (possibly with a known hole) can't be rolled back to by
	// accident or by a holder of system:update alone.
	AllowDowngrade bool
}

// allowUnverifiedHint is appended to every refusal AllowUnverified lifts.
const allowUnverifiedHint = "re-run with `kuso upgrade --allow-unverified` (API: {\"allowUnverified\":true}) to accept it anyway"

func isDigestRef(img string) bool { return strings.Contains(img, "@sha256:") }

// unpinnedImagesBlock refuses a release whose server or operator image is
// a bare tag: the Job rolls them under the kuso-server ServiceAccount,
// and a re-pushed tag would run unsigned code. Applies to downgrades too,
// where older releases may predate the digest pins.
func unpinnedImagesBlock(m *Manifest) string {
	var tags []string
	for _, img := range []string{m.Components.Server.Image, m.Components.Operator.Image} {
		if img != "" && !isDigestRef(img) {
			tags = append(tags, img)
		}
	}
	if len(tags) == 0 {
		return ""
	}
	return fmt.Sprintf("release %s does not pin %s by digest; %s",
		m.Version, strings.Join(tags, " and "), allowUnverifiedHint)
}

// releaseVersionRe is the tag shape release.sh publishes. A pinned
// version is interpolated into a GitHub API path, so nothing else gets
// through.
var releaseVersionRe = regexp.MustCompile(`^v\d+\.\d+\.\d+(-[0-9A-Za-z.]+)?$`)

// ValidVersion reports whether v is a release tag kuso could publish.
func ValidVersion(v string) bool { return releaseVersionRe.MatchString(v) }

// verifiedAssetsBlock explains why an upgrade to m can't be applied
// fully verified, or returns "". Only assets the Job will apply count.
func verifiedAssetsBlock(m *Manifest, skipBundles bool) string {
	var missing []string
	if !skipBundles {
		if m.CRDs.URL != "" && m.CRDs.SHA256 == "" {
			missing = append(missing, "crds.yaml sha256")
		}
		if m.Manifests.URL != "" && m.Manifests.SHA256 == "" {
			missing = append(missing, "upgrade-manifests.yaml sha256")
		}
	}
	if len(missing) == 0 {
		return ""
	}
	return fmt.Sprintf("release %s has no %s in its signed release.json, so what it applies can't be verified; %s",
		m.Version, strings.Join(missing, " or "), allowUnverifiedHint)
}

// currentUpdaterImage is this server's own release updater image, by
// digest, read from the running version's signed release.json. A
// downgrade runs it (see StartUpdateWith); a tag would let a re-pushed
// :<version> image run under the kuso-server ServiceAccount.
func (s *Service) currentUpdaterImage(ctx context.Context) (string, error) {
	m, err := s.fetchVersion(ctx, s.Current)
	if err != nil {
		return "", fmt.Errorf("read the running release %s: %w", s.Current, err)
	}
	if m.Version != s.Current {
		return "", fmt.Errorf("the release.json attached to %s is for %s", s.Current, m.Version)
	}
	if !isDigestRef(m.Components.Updater.Image) {
		return "", fmt.Errorf("the running release %s does not pin its updater image by digest", s.Current)
	}
	return m.Components.Updater.Image, nil
}

// StartUpdateWith creates the kube Job that performs the upgrade. Returns
// the Job name; the caller polls /api/system/update/status to track
// progress (which reads the ConfigMap the Job writes to).
//
// targetVersion is "" for "latest" (the cached state from the
// background ticker) or "vX.Y.Z" to pin to a specific tag. When pinned
// we fetch the target release's manifest fresh — the cached state
// might be stale or pointing at a different version. We also relax the
// canAutoUpgrade gate when pinning, since the user is explicitly
// asking for that exact release (they've presumably read the notes).
// "Already on latest" is still enforced when no pin is given, unless the
// last update did not finish: then the running version is applied again.
func (s *Service) StartUpdateWith(ctx context.Context, targetVersion string, opts UpdateOptions) (string, error) {
	if s.Kube == nil {
		return "", errors.New("kube client unavailable")
	}
	// Hard kill switch. Set when an operator wants to freeze every
	// kuso instance in the org against a known-bad release. Beats
	// the canary gate (which is time-based) because it stops both
	// `latest` and pinned upgrades. Lifts the moment the env flips
	// back — the next manual /api/system/update call goes through.
	if killSwitchEngaged() {
		return "", errors.New("auto-update disabled (KUSO_UPDATE_KILL_SWITCH=true)")
	}
	// Two clicks (or a click racing the auto-updater) started two
	// updater Jobs rolling the same deployments at once.
	if !s.startMu.TryLock() {
		return "", errors.New("an update is already being started")
	}
	defer s.startMu.Unlock()
	// The status as it was before the checks: the "pending" write below only
	// lands if no other replica's update has written it since.
	statusRV, err := s.statusVersion(ctx)
	if err != nil {
		return "", fmt.Errorf("check for a running update: %w", err)
	}
	jobName, err := s.nextUpdateJobName(ctx)
	if err != nil {
		return "", fmt.Errorf("check for a running update: %w", err)
	}
	if active, err := s.activeUpdateJob(ctx); err != nil {
		return "", fmt.Errorf("check for a running update: %w", err)
	} else if active != nil && !s.reportedItsEnd(ctx, active) {
		return "", fmt.Errorf("an update is already running (job %s)", active.Name)
	}

	if targetVersion == "" {
		// The server rolls first, so an update that stopped after it leaves
		// the activator or operator behind a server that is on latest.
		if st := s.FreshState(ctx); !st.NeedsUpdate {
			if run, ok := s.Status(ctx); !ok || !unfinishedPhase(run.Phase) {
				if st.LastCheckError != "" {
					return "", fmt.Errorf("couldn't check for a newer release: %s", st.LastCheckError)
				}
				return "", errors.New("already on latest")
			}
			targetVersion = s.Current
		}
	}

	var m *Manifest
	if targetVersion != "" {
		// Pinned upgrade: download that specific release's manifest.
		// If the user is going from v0.7.12 → v0.7.13 (or even back to
		// v0.7.10) we trust the explicit target.
		fetched, err := s.fetchVersion(ctx, targetVersion)
		if err != nil {
			return "", fmt.Errorf("fetch %s: %w", targetVersion, err)
		}
		// The signature covers the manifest, not the tag it hangs off:
		// bind it to the version that was asked for.
		if fetched.Version != targetVersion && !opts.AllowUnverified {
			return "", fmt.Errorf("the release.json attached to %s is for %s; %s", targetVersion, fetched.Version, allowUnverifiedHint)
		}
		m = fetched
	} else {
		st := s.State()
		if !st.CanAutoUpgrade {
			return "", fmt.Errorf("auto-upgrade blocked: %s", st.BlockedReason)
		}
		m = st.Manifest
		if m == nil {
			return "", errors.New("no manifest cached — try ?version=vX.Y.Z to pin")
		}
	}

	// minServer gate: a release may declare the oldest server version
	// that can safely apply it (crds.minServer). If we're older than
	// that we refuse — a stale cluster jumping straight to a release
	// whose operator/CRD shape its running server can't reconcile is
	// exactly the "brick on upgrade" case this guards. Applies to both
	// pinned and latest paths; the pin doesn't excuse an impossible jump.
	if reason := s.minServerBlock(m); reason != "" {
		return "", errors.New(reason)
	}

	if reason, err := s.platformBlock(ctx, m); err != nil {
		return "", err
	} else if reason != "" {
		return "", errors.New(reason)
	}

	// Downgrade: the older release's CRDs lack the newer spec fields, and
	// the apiserver would prune them from every stored CR on its next
	// write — unrecoverable by upgrading again. Its upgrade-manifests
	// bundle may also predate the sha256 field, and re-applies older RBAC
	// over newer. The installed (newer) CRDs and manifests are a superset
	// the older server tolerates, so both stay. The older updater image
	// applies them unconditionally, so run this server's own updater,
	// which honours KUSO_SKIP_CRDS / KUSO_SKIP_MANIFESTS — by digest.
	downgrade := compareTags(m.Version, s.Current) < 0
	if downgrade && !opts.AllowDowngrade {
		return "", fmt.Errorf("%s is older than the running %s; re-run with `kuso upgrade --version %s --allow-downgrade` (API: {\"allowDowngrade\":true}, admin only) to roll back", m.Version, s.Current, m.Version)
	}
	updaterImg := m.Components.Updater.Image
	if updaterImg == "" {
		updaterImg = "ghcr.io/sislelabs/kuso-updater:" + m.Version
	}
	if downgrade {
		img, err := s.currentUpdaterImage(ctx)
		switch {
		case err == nil:
			updaterImg = img
		case opts.AllowUnverified:
			updaterImg = "ghcr.io/sislelabs/kuso-updater:" + s.Current
			s.Logger.Warn("updater: downgrade runs the updater by tag (--allow-unverified)", "image", updaterImg, "err", err)
		default:
			return "", fmt.Errorf("downgrade to %s: %v; %s", m.Version, err, allowUnverifiedHint)
		}
	} else if !isDigestRef(updaterImg) && !opts.AllowUnverified {
		return "", fmt.Errorf("release %s does not pin its updater image by digest; %s", m.Version, allowUnverifiedHint)
	}
	if reason := verifiedAssetsBlock(m, downgrade); reason != "" && !opts.AllowUnverified {
		return "", errors.New(reason)
	}
	if reason := unpinnedImagesBlock(m); reason != "" && !opts.AllowUnverified {
		return "", errors.New(reason)
	}

	// Reset / create the status ConfigMap so the UI doesn't see a
	// stale "done" from the previous run.
	if err := s.writeStatusIf(ctx, UpdateStatus{
		Phase:   "pending",
		Started: time.Now().UTC(),
		Updated: time.Now().UTC(),
	}, statusRV); apierrors.IsConflict(err) || apierrors.IsAlreadyExists(err) {
		return "", errors.New("an update is already being started: the update status changed meanwhile; check `kuso upgrade status` and try again")
	} else if err != nil {
		return "", fmt.Errorf("write status: %w", err)
	}

	// The Job runs an updater script that (1) applies the new CRDs,
	// (2) `kubectl set image` for both deployments, (3) waits for
	// rollout. It writes status to the ConfigMap at each step.
	// The image is pinned to the same tag as the target server
	// release so we always run the version we're upgrading TO,
	// avoiding "old updater can't apply new manifest" surprises.
	// Updater image resolution: prefer the manifest's value, then
	// the version-tagged default, then :latest. Old kuso instances
	// upgrading past this fix get the version-tagged path; if that
	// release predates the updater publish (e.g. someone re-runs an
	// old upgrade), :latest is still there as a safety net.
	env := map[string]string{
		"KUSO_TARGET_VERSION":   m.Version,
		"KUSO_SERVER_IMAGE":     m.Components.Server.Image,
		"KUSO_OPERATOR_IMAGE":   m.Components.Operator.Image,
		"KUSO_CRDS_URL":         m.CRDs.URL,
		"KUSO_CRDS_SHA256":      m.CRDs.SHA256,
		"KUSO_MANIFESTS_URL":    m.Manifests.URL,
		"KUSO_MANIFESTS_SHA256": m.Manifests.SHA256,
		"KUSO_NAMESPACE":        s.Namespace,
		"KUSO_STATUS_CONFIGMAP": updateConfigMapName,
	}
	if downgrade {
		env["KUSO_SKIP_CRDS"] = "1"
		env["KUSO_SKIP_MANIFESTS"] = "1"
	}
	if opts.AllowUnverified {
		env["KUSO_ALLOW_UNVERIFIED_ASSETS"] = "1"
	}
	job := &batchv1Job{
		Name:      jobName,
		Namespace: s.Namespace,
		Image:     updaterImg,
		Env:       env,
	}
	if err := s.applyJob(ctx, job); apierrors.IsAlreadyExists(err) {
		return "", fmt.Errorf("an update is already being started by another replica (job %s)", jobName)
	} else if err != nil {
		_ = s.writeStatus(ctx, UpdateStatus{Phase: "failed", Message: err.Error(), Updated: time.Now().UTC()})
		return "", err
	}
	// The operator health gate + rollback lives in the Job
	// (build/updater/entrypoint.sh), not here: the Job replaces this
	// server process before it touches the operator, so an in-process
	// watchdog died with the old pod on every real upgrade.
	return jobName, nil
}

// nextUpdateJobName derives the next Job's name from the ones that exist,
// so replicas that both see no running update pick the same name
// and only one create succeeds. Read before activeUpdateJob: a Job created
// after this read either shows up there or collides.
func (s *Service) nextUpdateJobName(ctx context.Context) (string, error) {
	jobs, err := s.Kube.Clientset.BatchV1().Jobs(s.Namespace).List(ctx, metav1.ListOptions{
		LabelSelector: "app.kubernetes.io/managed-by=kuso-server",
	})
	if err != nil {
		return "", err
	}
	var have []string
	for i := range jobs.Items {
		if j := &jobs.Items[i]; strings.HasPrefix(j.Name, "kuso-update-") {
			have = append(have, j.Name+"/"+string(j.UID))
		}
	}
	slices.Sort(have)
	sum := sha256.Sum256([]byte(strings.Join(have, ",")))
	return "kuso-update-" + hex.EncodeToString(sum[:5]), nil
}

// reportedItsEnd reports whether job wrote a final phase. Kubernetes marks the
// Job finished a few seconds later, and a retry doesn't have to wait for that.
// A phase older than the Job is the previous update's.
func (s *Service) reportedItsEnd(ctx context.Context, job *batchv1.Job) bool {
	st, ok := s.Status(ctx)
	return ok && terminalPhase(st.Phase) && st.Updated.After(job.CreationTimestamp.Time)
}

// activeUpdateJob returns the newest updater Job that hasn't finished yet, or
// nil.
func (s *Service) activeUpdateJob(ctx context.Context) (*batchv1.Job, error) {
	jobs, err := s.Kube.Clientset.BatchV1().Jobs(s.Namespace).List(ctx, metav1.ListOptions{
		LabelSelector: "app.kubernetes.io/managed-by=kuso-server",
	})
	if err != nil {
		return nil, err
	}
	var active *batchv1.Job
	for i := range jobs.Items {
		j := &jobs.Items[i]
		if !strings.HasPrefix(j.Name, "kuso-update-") || j.Status.Succeeded > 0 || j.Status.Failed > 0 {
			continue
		}
		// Past the deadline it is wedged, not running (and Jobs created
		// before ActiveDeadlineSeconds was set never time out at all).
		if ct := j.CreationTimestamp.Time; !ct.IsZero() && time.Since(ct) > updateJobDeadline+5*time.Minute {
			continue
		}
		done := false
		for _, c := range j.Status.Conditions {
			if (c.Type == batchv1.JobComplete || c.Type == batchv1.JobFailed) && c.Status == corev1.ConditionTrue {
				done = true
			}
		}
		if !done && (active == nil || j.CreationTimestamp.After(active.CreationTimestamp.Time)) {
			active = j
		}
	}
	return active, nil
}

// PhaseDelivering: every image is rolled and the updater Job only waits for
// kuso-server to deliver the platform manifests.
const PhaseDelivering = "delivering-manifests"

// RollingImages reports whether an updater Job may still change a platform
// Deployment.
func (s *Service) RollingImages(ctx context.Context) (bool, error) {
	job, err := s.activeUpdateJob(ctx)
	if err != nil || job == nil {
		return false, err
	}
	st, ok := s.Status(ctx)
	return !ok || st.Phase != PhaseDelivering && !terminalPhase(st.Phase), nil
}

// killSwitchEngaged returns true when the operator has set a hard
// stop on auto-updates. Reads on every gate check so flipping the
// switch takes effect on the next attempt without restarting the
// server. Operators flip this when they suspect a bad release is in
// the wild but don't want every cluster racing to apply it.
func killSwitchEngaged() bool {
	v := strings.ToLower(getenv("KUSO_UPDATE_KILL_SWITCH"))
	return v == "true" || v == "1" || v == "yes"
}

// Status reads the ConfigMap the updater Job is writing to. Returns
// (zero, false) when no update has ever run on this instance.
func (s *Service) Status(ctx context.Context) (UpdateStatus, bool) {
	if s.Kube == nil {
		return UpdateStatus{}, false
	}
	cm, err := s.Kube.Clientset.CoreV1().ConfigMaps(s.Namespace).Get(ctx, updateConfigMapName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return UpdateStatus{}, false
	}
	if err != nil {
		return UpdateStatus{}, false
	}
	raw := cm.Data["status"]
	if raw == "" {
		return UpdateStatus{}, false
	}
	var st UpdateStatus
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		return UpdateStatus{}, false
	}
	if !terminalPhase(st.Phase) {
		name, failed, found, err := s.latestUpdateJob(ctx)
		switch {
		case err == nil && found && !failed && st.Phase == "pending":
			if why, _ := s.updaterCantStart(ctx, name); why != "" {
				st.Message = why
			}
		case failed:
			st.Message = fmt.Sprintf("updater job %s failed while %q (%s) — see its pod logs", name, st.Phase, st.Message)
			st.Phase = "failed"
		case err == nil && !found && !st.Updated.IsZero() && time.Since(st.Updated) > updateJobDeadline+5*time.Minute:
			// The failed Job was reaped (TTL) or deleted by hand, so there is
			// no failed condition left to read, and an in-progress phase
			// nobody has written for longer than any Job may run is dead.
			st.Message = fmt.Sprintf("updater job is gone and its last report (%q: %s) is stale — the update did not finish", st.Phase, st.Message)
			st.Phase = "failed"
		}
	}
	return st, true
}

// updaterStartBudget is how long an updater Job may fail to pull its image
// before it is given up, so the update can be started again.
const updaterStartBudget = 5 * time.Minute

// updaterCantStart says why the pod of updater Job job can't start, "" when it
// runs or is only being created.
func (s *Service) updaterCantStart(ctx context.Context, job string) (string, error) {
	pods, err := s.Kube.Clientset.CoreV1().Pods(s.Namespace).List(ctx, metav1.ListOptions{LabelSelector: "job-name=" + job})
	if err != nil {
		return "", err
	}
	for i := range pods.Items {
		for _, cs := range pods.Items[i].Status.ContainerStatuses {
			w := cs.State.Waiting
			if w == nil {
				continue
			}
			switch w.Reason {
			case "ErrImagePull", "ImagePullBackOff", "InvalidImageName", "CreateContainerConfigError":
				return fmt.Sprintf("the updater can't start (%s: %s); nothing has been changed", w.Reason, w.Message), nil
			}
		}
	}
	return "", nil
}

// giveUpUnstartedUpdate ends an update whose Job never got to run. Nothing
// was changed yet, and while the Job exists no other update can start.
func (s *Service) giveUpUnstartedUpdate(ctx context.Context) error {
	st, ok := s.Status(ctx)
	if !ok || st.Phase != "pending" || time.Since(st.Started) < updaterStartBudget {
		return nil
	}
	job, err := s.activeUpdateJob(ctx)
	if err != nil || job == nil {
		return err
	}
	why, err := s.updaterCantStart(ctx, job.Name)
	if err != nil || why == "" {
		return err
	}
	bg := metav1.DeletePropagationBackground
	if err := s.Kube.Clientset.BatchV1().Jobs(s.Namespace).Delete(ctx, job.Name, metav1.DeleteOptions{PropagationPolicy: &bg}); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete updater job %s: %w", job.Name, err)
	}
	st.Phase, st.Message, st.Updated = "failed", why+". Start the update again once the image can be pulled.", time.Now().UTC()
	return s.writeStatus(ctx, st)
}

func terminalPhase(p string) bool { return p == "done" || unfinishedPhase(p) }

// unfinishedPhase: the last update stopped before it was done, so running it
// again has something to do even on the latest version.
func unfinishedPhase(p string) bool {
	switch p {
	case "failed", "rolled-back", "rollback-failed":
		return true
	}
	return false
}

// latestUpdateJob reports whether the most recent updater Job has
// failed. The entrypoint can exit without writing a terminal phase (a
// command failing under set -e, OOM, ActiveDeadlineSeconds), which used
// to leave the UI showing the update in progress forever.
//
// found is false when no updater Job exists at all.
func (s *Service) latestUpdateJob(ctx context.Context) (name string, failed, found bool, err error) {
	jobs, err := s.Kube.Clientset.BatchV1().Jobs(s.Namespace).List(ctx, metav1.ListOptions{
		LabelSelector: "app.kubernetes.io/managed-by=kuso-server",
	})
	if err != nil {
		return "", false, false, err
	}
	var latest *batchv1.Job
	for i := range jobs.Items {
		j := &jobs.Items[i]
		if !strings.HasPrefix(j.Name, "kuso-update-") {
			continue
		}
		if latest == nil || j.CreationTimestamp.After(latest.CreationTimestamp.Time) {
			latest = j
		}
	}
	if latest == nil {
		return "", false, false, nil
	}
	if latest.Status.Failed > 0 {
		return latest.Name, true, true, nil
	}
	for _, c := range latest.Status.Conditions {
		if c.Type == batchv1.JobFailed && c.Status == corev1.ConditionTrue {
			return latest.Name, true, true, nil
		}
	}
	return latest.Name, false, true, nil
}

func (s *Service) writeStatus(ctx context.Context, st UpdateStatus) error {
	return s.writeStatusIf(ctx, st, anyVersion)
}

const anyVersion = "*"

// statusVersion is the status ConfigMap's resourceVersion, "" when there is
// none.
func (s *Service) statusVersion(ctx context.Context) (string, error) {
	cm, err := s.Kube.Clientset.CoreV1().ConfigMaps(s.Namespace).Get(ctx, updateConfigMapName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if cm.ResourceVersion == "" {
		return anyVersion, nil // a fake without versions
	}
	return cm.ResourceVersion, nil
}

// writeStatusIf writes st only over resourceVersion rv: "" only if there is
// none yet, anyVersion over whatever is there.
func (s *Service) writeStatusIf(ctx context.Context, st UpdateStatus, rv string) error {
	body, _ := json.Marshal(st)
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      updateConfigMapName,
			Namespace: s.Namespace,
			Labels:    map[string]string{"app.kubernetes.io/managed-by": "kuso-server"},
		},
		Data: map[string]string{"status": string(body)},
	}
	cms := s.Kube.Clientset.CoreV1().ConfigMaps(s.Namespace)
	if rv != "" && rv != anyVersion {
		cm.ResourceVersion = rv
		_, err := cms.Update(ctx, cm, metav1.UpdateOptions{})
		return err
	}
	_, err := cms.Create(ctx, cm, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) && rv == anyVersion {
		_, err = cms.Update(ctx, cm, metav1.UpdateOptions{})
	}
	return err
}

// envOrDefault is a tiny helper so we don't duplicate the os.Getenv
// pattern with a fallback. Pulled inline so this package has no
// dependency on cmd/.
func envOrDefault(key, fallback string) string {
	if v := getenv(key); v != "" {
		return v
	}
	return fallback
}

// ErrUnsignedNoKey is the sentinel returned by verifyManifestSignature
// when neither a release.json.sig asset nor a configured public key
// exists. The callers special-case this to accept-with-warning even
// under KUSO_REQUIRE_SIGNATURES=true, because a fresh install can't
// have a key wired yet and refusing every update before key setup
// is a worse outcome than accepting unsigned.
var ErrUnsignedNoKey = errors.New("updater: no signature on release and no public key configured")

// requireSignatures returns true when the operator wants strict
// manifest verification — and that's the default. Releases without
// a valid signature are rejected; the updater logs a clear error
// and refuses to apply. To opt out (almost never the right answer;
// it disables the platform's supply-chain defence), set
// KUSO_REQUIRE_SIGNATURES=false explicitly.
//
// Trade-off: a fresh install without a wired public key can't auto-
// update. install.sh prints the keypair generation steps; users
// who skipped that step get a loud "configure
// KUSO_RELEASE_PUBLIC_KEY or set KUSO_REQUIRE_SIGNATURES=false"
// error rather than silently trusting whatever ghcr returns.
func requireSignatures() bool {
	v := getenv("KUSO_REQUIRE_SIGNATURES")
	return v != "false" && v != "0"
}

// synthAllowed decides whether it's safe to synthesize a manifest for a
// release that ships no release.json (and therefore no release.json.sig
// to verify). A synthesized manifest bypasses verifyManifestSignature
// entirely — it points the updater Job at hardcoded ghcr tags with no
// integrity check — so if this instance has a signing public key wired
// (embedded or via KUSO_RELEASE_PUBLIC_KEY) AND enforces signatures, we
// refuse: an unsigned/unverifiable upgrade must never be deployed on a
// signing-enabled install. Mirrors the ErrUnsignedNoKey wording so the
// two "we won't run this unsigned" paths read alike.
//
// Fail-open cases (return nil):
//   - no public key configured — a fresh install that hasn't run
//     hack/release-keygen.sh yet can still see/roll pre-signing
//     releases, same bootstrap allowance verifyManifestSignature makes.
//   - KUSO_REQUIRE_SIGNATURES=false — operator explicitly opted out of
//     the supply-chain gate.
func (s *Service) synthAllowed(tag string) error {
	if resolveReleasePubKey() != "" && requireSignatures() {
		return fmt.Errorf("%w: release %s has no release.json to verify but a release public key is configured — refusing to deploy an unsigned manifest (set KUSO_REQUIRE_SIGNATURES=false to opt out, or publish a signed release.json)", errRefused, tag)
	}
	return nil
}

// embeddedReleaseKey is the kuso project's Ed25519 release-signing
// public key, baked into the binary at build time. Distributing the
// key inside the artifact (rather than via env var) means an
// attacker who hijacks GH releases or DNS-poisons api.github.com
// can't also serve a "no key configured" path that the old env-var-
// only build silently accepted.
//
// The file is checked into the repo: a placeholder empty file in
// dev, the real key once an operator runs hack/release-keygen.sh
// and commits the output. Empty file = no embedded key, fall back
// to env-var behaviour (covers the bootstrap case before keygen has
// been run).
//
//go:embed releasekey.pub
var embeddedReleaseKey []byte

// resolveReleasePubKey returns the first trusted release pubkey, or ""
// when none is wired. See releasePubKeys.
func resolveReleasePubKey() string {
	if keys := releasePubKeys(); len(keys) > 0 {
		return keys[0]
	}
	return ""
}

// releasePubKeys lists the Ed25519 keys a release.json signature may
// verify under. The embedded keys (one a line in releasekey.pub: more than
// one, so that one can be dropped when it leaks) are authoritative and first.
// KUSO_RELEASE_PUBLIC_KEY lives in a Secret anyone with secret write in
// the kuso namespace can edit, so it never replaces the embedded key: it
// is trusted only when nothing is embedded (a dev build), or as an
// ADDITIONAL rotation key when KUSO_RELEASE_PUBLIC_KEY_ROTATION=true says
// so explicitly. Either way verifyManifestSignature logs loudly when a
// release verified under it.
func releasePubKeys() []string {
	keys := strings.Fields(string(embeddedReleaseKey))
	env := strings.TrimSpace(getenv("KUSO_RELEASE_PUBLIC_KEY"))
	if env == "" || slices.Contains(keys, env) {
		return keys
	}
	if len(keys) == 0 || getenv("KUSO_RELEASE_PUBLIC_KEY_ROTATION") == "true" {
		keys = append(keys, env)
	}
	return keys
}

// verifyManifestSignature looks for a `release.json.sig` asset on
// the GH release and verifies it against the configured public key.
// Returns nil when the signature checks out OR (in non-strict mode)
// when no signature is present. Returns an error when:
//   - signature exists but no public key configured
//   - public key configured but signature is missing
//   - signature exists but verification fails
//
// The public key is taken (in order) from the KUSO_RELEASE_PUBLIC_KEY
// env var (override path, useful for rotation) and an embedded copy
// baked into the binary at build time. Embedding inside the artifact
// closes the previous "no env var → accept anything" path: a
// compromised GH releases endpoint can no longer serve a malicious
// release.json without a real signature.
func (s *Service) verifyManifestSignature(ctx context.Context, assets []struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
}, manifestBody []byte) error {
	keys := releasePubKeys()
	pubB64 := ""
	if len(keys) > 0 {
		pubB64 = keys[0]
	}
	sigURL := ""
	for _, a := range assets {
		if a.Name == "release.json.sig" {
			sigURL = a.BrowserDownloadURL
			break
		}
	}
	if sigURL == "" && pubB64 == "" {
		// No signature, no key — treat as unsigned. Caller's
		// requireSignatures gate now logs+proceeds even when set,
		// because this state means no key has been wired yet (typical
		// for a fresh build before hack/release-keygen.sh has run).
		// Once releasekey.pub or the env var has a real key, a
		// missing signature becomes a real hard fail.
		return ErrUnsignedNoKey
	}
	if sigURL != "" && pubB64 == "" {
		return fmt.Errorf("%w: release is signed but no release public key configured", errRefused)
	}
	if sigURL == "" && pubB64 != "" {
		return fmt.Errorf("%w: public key configured but release.json.sig asset missing", errRefused)
	}
	sreq, _ := http.NewRequestWithContext(ctx, "GET", sigURL, nil)
	sresp, err := s.client.Do(sreq)
	if err != nil {
		return fmt.Errorf("fetch signature: %w", err)
	}
	defer sresp.Body.Close()
	if sresp.StatusCode != 200 {
		return fmt.Errorf("signature: status %d", sresp.StatusCode)
	}
	sigB64, err := io.ReadAll(io.LimitReader(sresp.Body, 1024))
	if err != nil {
		return fmt.Errorf("read signature: %w", err)
	}
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(sigB64)))
	if err != nil {
		return fmt.Errorf("%w: decode signature: %w", errRefused, err)
	}
	embedded := strings.Fields(string(embeddedReleaseKey))
	for _, k := range keys {
		pub, err := base64.StdEncoding.DecodeString(k)
		if err != nil {
			return fmt.Errorf("%w: decode public key: %w", errRefused, err)
		}
		if l := len(pub); l != ed25519.PublicKeySize {
			return fmt.Errorf("%w: public key wrong size: got %d want %d", errRefused, l, ed25519.PublicKeySize)
		}
		if ed25519.Verify(ed25519.PublicKey(pub), manifestBody, sig) {
			if !slices.Contains(embedded, k) && s.Logger != nil {
				s.Logger.Warn("updater: release verified under KUSO_RELEASE_PUBLIC_KEY, NOT the key built into this binary",
					"embedded", len(embedded) > 0)
			}
			return nil
		}
	}
	return fmt.Errorf("%w: signature does not match", errRefused)
}
