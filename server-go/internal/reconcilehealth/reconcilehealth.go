// Package reconcilehealth turns the operator's per-CR reconcile
// conditions into a first-class "is the platform actually OK" surface.
//
// Motivating incident: a single immutable-field change to the addon
// chart broke EVERY addon's helm upgrade cluster-wide, and nothing
// surfaced it until a user couldn't connect — the failure lived only in
// `status.conditions[].ReleaseFailed` on each CR, reachable only by SSH +
// kubectl. This package scans those conditions, classifies each issue,
// and — for the failure modes kuso recognises — names a concrete,
// data-safe remediation that the auto-remediator (internal/remediate) can
// apply on one click or, when opted in, automatically.
//
// Distinct from internal/health, which is the runtime watchdog (pod
// crashes, node disk pressure → notify events). This package is about
// the *control plane's* reconcile state, not the workloads' runtime.
//
// Scan is read-only: it never mutates a CR. The remediation it attaches
// is a recipe (what to do), not the doing.
package reconcilehealth

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/envisolation"
	"kuso/server/internal/kube"
	"kuso/server/internal/platformdrift"
	"kuso/server/internal/safego"
)

// Severity ranks an issue for sorting + UI emphasis.
type Severity string

const (
	SeverityCritical Severity = "critical" // serving traffic is (or will be) broken
	SeverityWarning  Severity = "warning"  // degraded / will break on next change
	SeverityInfo     Severity = "info"     // worth knowing, not urgent
)

// Kind enumerates the recognised reconcile-health problems. Stable
// strings (they cross the wire to CLI + web).
type Kind string

const (
	// KindReleaseFailed: the CR's helm release is in a failed/rollback
	// state. The deployed resources may be stale (new spec never applied).
	KindReleaseFailed Kind = "release_failed"
	// KindImmutableVCT: a release-failed addon whose StatefulSet
	// volumeClaimTemplates can't be patched — the specific, auto-
	// remediable case behind the cluster-wide outage. Data-safe fix:
	// orphan-recreate the StatefulSet.
	KindImmutableVCT Kind = "immutable_vct"
	// KindSpecMismatch: the CR spec drifted from the live topology in a
	// way that makes upgrades fail (e.g. ha=false on a CR running an HA
	// StatefulSet). Fix is to reconcile the CR back to reality.
	KindSpecMismatch Kind = "spec_mismatch"
	// KindBackupSecretMissing: the addon declares a backup schedule but
	// the kuso-backup-s3 Secret its CronJob mounts doesn't exist in the
	// execution namespace — every scheduled run no-ops (or, pre chart
	// fix, died in CreateContainerConfigError), so the addon LOOKS
	// backed up while having zero backups. Found live on fieldshop
	// (2026-08-12): 2+ days of failed runs, invisible to every kuso
	// surface.
	KindBackupSecretMissing Kind = "backup_secret_missing"
	// KindBackupUnrendered: a backup schedule is set on an addon shape
	// the chart deliberately renders NO CronJob for (instance-backed,
	// external non-postgres, or unsupported kinds), so it does nothing.
	KindBackupUnrendered Kind = "backup_unrendered"
	// KindImageMissingFromRegistry: a live env points at an image tag the
	// in-cluster registry no longer has. The pod keeps running only while its
	// node caches the layers; the next reschedule fails ImagePullBackOff.
	KindImageMissingFromRegistry Kind = "image_missing_from_registry"
	// KindEnvIsolationOff: the project's network policy doesn't separate
	// its envs, so PR previews and staging pods can open connections to
	// production pods and addons. Projects created before env isolation
	// keep this until an admin turns it on (ISO-5).
	KindEnvIsolationOff Kind = "env_isolation_off"
	// KindProjectNotInstalled: the operator never created the project's
	// helm release.
	KindProjectNotInstalled Kind = "project_not_installed"
	// KindDeletionStuck: a deleted CR still held by a finalizer past
	// deletionStuckAfter. Its pods may keep running and its host hangs.
	KindDeletionStuck Kind = "deletion_stuck"
	// KindArchUnpinned: the cluster has nodes of more than one CPU
	// architecture, and envs deployed before kuso recorded what their image
	// runs on can still be scheduled onto a node that can't run them.
	KindArchUnpinned Kind = "arch_unpinned"
)

// deletionStuckAfter is how long a deletion may wait on finalizers before
// it is reported.
const deletionStuckAfter = 10 * time.Minute

// Action is the machine-readable remediation the auto-remediator knows
// how to perform. The empty string means "no automated action — human
// follow-up only". Kept here so reconcilehealth + remediate share one
// vocabulary.
type Action string

const (
	ActionNone           Action = ""
	ActionOrphanRecreate Action = "orphan_recreate_sts" // delete STS --cascade=orphan, let operator recreate
	ActionForceReconcile Action = "force_reconcile"     // bump a CR annotation to re-trigger reconcile
)

// Issue is one health problem on one resource.
type Issue struct {
	Resource  string   `json:"resource"`  // CR name, e.g. "acornshop-storage-staging"
	Namespace string   `json:"namespace"` // usually "kuso"
	Project   string   `json:"project"`   // owning project (label-derived)
	Type      string   `json:"type"`      // "addon" | "environment"
	AddonKind string   `json:"addonKind,omitempty"`
	Kind      Kind     `json:"kind"`
	Severity  Severity `json:"severity"`
	Summary   string   `json:"summary"`
	// Detail carries the underlying condition message (the raw helm error)
	// for the user who wants the full story.
	Detail string `json:"detail,omitempty"`
	// Action is the auto-remediation the remediator can apply. ActionNone
	// means surface-only. Safe indicates the action preserves data with
	// no downtime (the gate for unattended auto-remediation).
	Action Action `json:"action,omitempty"`
	Safe   bool   `json:"safe"`
	// Fix is a human-readable description of the remediation (shown next
	// to the one-click button). RunbookCmd, when set, is the exact manual
	// command for operators who'd rather run it themselves.
	Fix        string `json:"fix,omitempty"`
	RunbookCmd string `json:"runbookCmd,omitempty"`
	// Resolve lists the answers POST /api/system/update/resolve takes about
	// this platform object.
	Resolve *Resolve `json:"resolve,omitempty"`
}

// Resolve is a question only a person can answer.
type Resolve struct {
	Object  string                 `json:"object"`
	Answers []platformdrift.Answer `json:"answers"`
}

// Report is the cluster-wide rollup.
type Report struct {
	Issues   []Issue `json:"issues"`
	Healthy  int     `json:"healthy"`  // resources scanned with no issue
	Scanned  int     `json:"scanned"`  // total resources scanned
	Critical int     `json:"critical"` // count by severity (convenience for badges)
	Warning  int     `json:"warning"`
	Info     int     `json:"info"`
	// SkippedNamespaces lists project execution namespaces whose CR
	// lists failed mid-scan — their resources are absent from the
	// counts above. Non-empty means "all green" is not authoritative.
	SkippedNamespaces []string `json:"skippedNamespaces,omitempty"`
	// ScannedAt is when the scan behind this report started.
	ScannedAt string `json:"scannedAt,omitempty"`
}

// Scanner reads CRs and classifies their reconcile health. It depends
// only on the kube client's list methods, so it's cheaply testable.
type Scanner struct {
	Kube *kube.Client
	// Images probes the in-cluster registry for an env's image tag. nil
	// (tests, early boot) skips the check rather than guessing.
	Images ImageProber
	// RegistryHost is the in-cluster registry's host:port; only images there
	// are probed — a runtime=image service pulling from ghcr.io is the user's.
	RegistryHost string
	// Platform adds the platform-posture checks (platform.go), which read
	// this process's env; set on the instance that serves the report.
	Platform bool
	// Settings is read by the platform checks. nil = env only.
	Settings envisolation.SettingReader
}

// ImageProber is the slice of builds.ImageDeleter the scanner needs: a HEAD
// on the manifest. "" digest with nil error means the tag does not exist.
type ImageProber interface {
	ResolveTagDigest(ctx context.Context, repo, tag string) (string, error)
}

// Scan walks every addon + environment in the home namespace AND every
// project execution namespace (spec.namespace — custom-namespace
// projects keep their addon/env CRs there, so a home-only scan was
// blind to exactly those projects) and returns a Report. Empty
// namespace scans "kuso". Read-only.
func (s *Scanner) Scan(ctx context.Context, namespace string) (*Report, error) {
	if namespace == "" {
		namespace = "kuso"
	}
	rep := &Report{ScannedAt: time.Now().UTC().Format(time.RFC3339)}

	// Home + distinct project execution namespaces. A project-list
	// failure degrades to the home-only scan rather than failing the
	// report (the projects themselves live in home).
	namespaces := []string{namespace}
	seenNS := map[string]bool{namespace: true}
	if projects, perr := s.Kube.ListKusoProjects(ctx, namespace); perr == nil {
		for i := range projects {
			if pns := projects[i].Spec.Namespace; pns != "" && !seenNS[pns] {
				seenNS[pns] = true
				namespaces = append(namespaces, pns)
			}
			rep.Scanned++
			if iss, ok := ClassifyStuckDeletion("project", projects[i].Name, &projects[i].ObjectMeta, time.Now()); ok {
				rep.Issues = append(rep.Issues, iss)
			} else if iss, ok := ClassifyProject(&projects[i]); ok {
				rep.Issues = append(rep.Issues, iss)
			} else if iss, ok := ClassifyProjectInstall(&projects[i], time.Now()); ok {
				rep.Issues = append(rep.Issues, iss)
			} else if iss, ok := ClassifyProjectIsolation(&projects[i]); ok {
				rep.Issues = append(rep.Issues, iss)
			} else {
				rep.Healthy++
			}
		}
	}

	if len(namespaces) > 1 {
		if iss, ok := s.traefikNoExternalName(ctx); ok {
			rep.Scanned++
			rep.Issues = append(rep.Issues, iss)
		}
	}

	for _, ns := range s.leftoverNamespaces(ctx) {
		if !seenNS[ns] {
			seenNS[ns] = true
			namespaces = append(namespaces, ns)
			if iss, ok := s.orphanNamespaceIssue(ctx, namespace, ns); ok {
				rep.Issues = append(rep.Issues, iss)
			}
		}
	}

	if iss, ok := s.registryAuthOff(ctx, namespace); ok {
		rep.Scanned++
		rep.Issues = append(rep.Issues, iss)
	}

	mixedArch := s.mixedArch(ctx)
	var unpinned []string
	backupCheck := s.newBackupSecretCheck(ctx, namespace)
	pvcsByNS, pvcsOK := s.addonPVCs(ctx)
	now := time.Now()
	var stalled []string
	var probes ImageProber
	if s.Images != nil {
		probes = &imageProbes{ImageProber: s.Images, timeout: imageProbeTimeout}
	}
	for _, ns := range namespaces {
		addons, err := s.Kube.ListKusoAddons(ctx, ns)
		if err != nil {
			if ns == namespace {
				return nil, fmt.Errorf("list addons: %w", err)
			}
			// Exec-ns list failure: skip that project's resources but
			// SAY so — an all-green report with a whole namespace
			// missing would read as authoritative.
			rep.SkippedNamespaces = append(rep.SkippedNamespaces, ns)
			continue
		}
		liveAddons := make(map[string]bool, len(addons))
		for i := range addons {
			liveAddons[addons[i].Name] = true
			rep.Scanned++
			if untouched(addons[i].ObjectMeta, addons[i].Status, now) {
				stalled = append(stalled, ns+"/"+addons[i].Name)
			}
			issued := true
			if a := &addons[i]; a.Spec.External == nil {
				if iss, ok := s.podsDown("addon", a.Labels["kuso.sislelabs.com/project"], a.Labels["kuso.sislelabs.com/addon-kind"], ns, a.Name); ok {
					rep.Issues = append(rep.Issues, iss)
				}
			}
			if iss, ok := ClassifyStuckDeletion("addon", addons[i].Labels["kuso.sislelabs.com/project"], &addons[i].ObjectMeta, now); ok {
				rep.Issues = append(rep.Issues, iss)
			} else if iss, ok := ClassifyAddon(&addons[i]); ok {
				rep.Issues = append(rep.Issues, iss)
			} else if iss, ok := backupCheck(ctx, &addons[i]); ok {
				rep.Issues = append(rep.Issues, iss)
			} else {
				issued = false
			}
			if iss, ok := s.s3ConnHoldsRoot(ctx, &addons[i]); ok {
				rep.Issues = append(rep.Issues, iss)
				issued = true
			}
			if iss, ok := ClassifyPostgresSuperuser(&addons[i]); ok {
				rep.Issues = append(rep.Issues, iss) // still counts as healthy
			}
			if iss, ok := ClassifyS3PublicTCP(&addons[i]); ok {
				rep.Issues = append(rep.Issues, iss)
				issued = true
			}
			if !issued {
				rep.Healthy++
			}
		}

		// Leaked-addon sweep: a "<addon>-conn" Secret whose CR is gone.
		// Deleting an addon used to leave both the Secret and (for an
		// instance-pg addon) its logical database behind, and the
		// surviving Secret made the database look referenced — 16 of
		// them accumulated unnoticed. Surface-only: reclaiming data is
		// an operator decision, never unattended.
		if secs, ok := s.connSecrets(ctx, ns); ok {
			rep.Issues = append(rep.Issues, detectOrphanConnSecrets(secs, liveAddons)...)
			rep.Issues = append(rep.Issues, detectOrphanS3Secrets(secs, liveAddons)...)
		}
		if pvcsOK {
			rep.Issues = append(rep.Issues, detectOrphanAddonPVCs(pvcsByNS[ns], liveAddons)...)
		}

		envs, err := s.Kube.ListKusoEnvironments(ctx, ns)
		if err != nil {
			if ns == namespace {
				return nil, fmt.Errorf("list environments: %w", err)
			}
			rep.SkippedNamespaces = append(rep.SkippedNamespaces, ns+" (environments)")
			continue
		}
		if secs, ok := s.Kube.Cache.ListSecrets(ns); ok {
			rep.Issues = append(rep.Issues, detectLostVariableSecrets(envs, secs)...)
		}
		imageIssues := s.classifyEnvImages(ctx, probes, envs)
		for i := range envs {
			rep.Scanned++
			if mixedArch && envs[i].Spec.Image != nil && envs[i].Spec.Image.Tag != "" && envs[i].Spec.Image.RunsOn() == nil {
				unpinned = append(unpinned, envs[i].Name)
			}
			if untouched(envs[i].ObjectMeta, envs[i].Status, now) {
				stalled = append(stalled, ns+"/"+envs[i].Name)
			}
			if iss, ok := ClassifyStuckDeletion("environment", envs[i].Spec.Project, &envs[i].ObjectMeta, now); ok {
				rep.Issues = append(rep.Issues, iss)
			} else if iss, ok := ClassifyEnv(&envs[i]); ok {
				rep.Issues = append(rep.Issues, iss)
			} else if iss, ok := s.workloadMissing(ctx, &envs[i]); ok {
				rep.Issues = append(rep.Issues, iss)
			} else if iss, ok := s.podsDown("env", envs[i].Spec.Project, "", ns, envs[i].Name); ok {
				rep.Issues = append(rep.Issues, iss)
			} else if iss := imageIssues[i]; iss != nil {
				rep.Issues = append(rep.Issues, *iss)
			} else {
				rep.Healthy++
			}
		}
	}

	if len(unpinned) > 0 {
		rep.Issues = append(rep.Issues, archUnpinnedIssue(namespace, unpinned))
	}
	if iss, ok := operatorStalledIssue(stalled); ok {
		rep.Issues = append(rep.Issues, iss)
	}
	if s.Kube.Clientset != nil {
		rep.Issues = append(rep.Issues, s.s3InitIssues(ctx)...)
	}
	rep.Issues = append(rep.Issues, s.nodeIssues(ctx)...)
	if s.Platform {
		rep.Issues = append(rep.Issues, s.platformIssues(ctx, namespace)...)
	}

	for _, iss := range rep.Issues {
		switch iss.Severity {
		case SeverityCritical:
			rep.Critical++
		case SeverityWarning:
			rep.Warning++
		case SeverityInfo:
			rep.Info++
		}
	}
	sort.SliceStable(rep.Issues, func(a, b int) bool {
		ra, rb := sevRank(rep.Issues[a].Severity), sevRank(rep.Issues[b].Severity)
		if ra != rb {
			return ra < rb
		}
		return rep.Issues[a].Resource < rep.Issues[b].Resource
	})
	return rep, nil
}

// connSecrets returns the "-conn" Secrets in ns for the orphan sweep. It
// needs only metadata, so it reads the data-stripped informer cache; the
// live fallback (cache not yet synced) skips helm release Secrets, which
// are most of the namespace's bytes and never named "-conn".
func (s *Scanner) connSecrets(ctx context.Context, ns string) ([]corev1.Secret, bool) {
	if s.Kube == nil {
		return nil, false
	}
	var out []corev1.Secret
	if cached, ok := s.Kube.Cache.ListSecrets(ns); ok {
		for _, sec := range cached {
			if strings.HasSuffix(sec.Name, connSecretSuffix) || isS3CredentialSecret(sec) {
				out = append(out, *sec)
			}
		}
		sort.Slice(out, func(a, b int) bool { return out[a].Name < out[b].Name })
		return out, true
	}
	if s.Kube.Clientset == nil {
		return nil, false
	}
	secs, err := s.Kube.Clientset.CoreV1().Secrets(ns).List(ctx, metav1.ListOptions{FieldSelector: "type!=helm.sh/release.v1"})
	if err != nil {
		return nil, false
	}
	return secs.Items, true
}

// imageProbeConcurrency bounds the parallel registry HEADs per namespace.
const imageProbeConcurrency = 8

// classifyEnvImages runs ClassifyEnvImage for every env that ClassifyEnv
// passes, in parallel. Result i belongs to envs[i]; nil means no issue.
func (s *Scanner) classifyEnvImages(ctx context.Context, probes ImageProber, envs []kube.KusoEnvironment) []*Issue {
	out := make([]*Issue, len(envs))
	if probes == nil || s.RegistryHost == "" {
		return out
	}
	sem := make(chan struct{}, imageProbeConcurrency)
	var wg sync.WaitGroup
	for i := range envs {
		if _, ok := ClassifyEnv(&envs[i]); ok {
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		safego.Go(nil, "reconcilehealth-image-probe", func() {
			defer wg.Done()
			defer func() { <-sem }()
			if iss, ok := ClassifyEnvImage(ctx, probes, s.RegistryHost, &envs[i]); ok {
				out[i] = &iss
			}
		})
	}
	wg.Wait()
	return out
}

// imageProbes bounds what a registry that doesn't answer costs one scan:
// each probe is short, and after a few failures the rest are skipped. The
// registry itself is reported by platformDown.
type imageProbes struct {
	ImageProber
	timeout time.Duration
	failed  atomic.Int32
}

const (
	imageProbeTimeout  = 3 * time.Second
	imageProbeFailures = 3
)

var errProbesOff = errors.New("registry not answering")

func (p *imageProbes) ResolveTagDigest(ctx context.Context, repo, tag string) (string, error) {
	if p.failed.Load() >= imageProbeFailures {
		return "", errProbesOff
	}
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	digest, err := p.ImageProber.ResolveTagDigest(ctx, repo, tag)
	if err != nil {
		p.failed.Add(1)
	}
	return digest, err
}

func sevRank(s Severity) int {
	switch s {
	case SeverityCritical:
		return 0
	case SeverityWarning:
		return 1
	default:
		return 2
	}
}

// ClassifyAddon inspects one addon CR. Returns (issue, true) when it has
// a reconcile-health problem, (zero, false) when healthy. Exported so
// the remediator can re-classify a single CR before acting on it.
func ClassifyAddon(a *kube.KusoAddon) (Issue, bool) {
	rf, rfMsg := conditionStatus(a.Status, "ReleaseFailed")
	if !truthy(rf) {
		return Issue{}, false
	}
	iss := Issue{
		Resource:  a.Name,
		Namespace: a.Namespace,
		Project:   a.Labels["kuso.sislelabs.com/project"],
		Type:      "addon",
		AddonKind: a.Labels["kuso.sislelabs.com/addon-kind"],
		Kind:      KindReleaseFailed,
		Severity:  SeverityWarning, // a failed UPGRADE leaves the last-good release running; not serving-down by itself
		Summary:   "Addon helm upgrade is failing — spec changes won't apply until this clears.",
		Detail:    rfMsg,
	}

	// Recognise the immutable-VCT trap (the cluster-wide outage). The
	// helm error is unmistakable; the fix is data-safe orphan-recreate.
	if isImmutableVCTError(rfMsg) {
		iss.Kind = KindImmutableVCT
		iss.Summary = "Addon StatefulSet can't be upgraded (immutable volumeClaimTemplates). Its data PVC is safe, but spec changes are blocked."
		iss.Action = ActionOrphanRecreate
		iss.Safe = isExplicitVCTError(rfMsg)
		iss.Fix = "Recreate the StatefulSet keeping its pods + data (delete --cascade=orphan; the operator recreates it clean)."
		iss.RunbookCmd = fmt.Sprintf("kubectl delete sts %s -n %s --cascade=orphan && kubectl annotate kusoaddon %s -n %s kuso.sislelabs.com/force-reconcile=$(date +%%s) --overwrite", a.Name, a.Namespace, a.Name, a.Namespace)
		return iss, true
	}

	// Recognise the "service not found during rollback" spec/reality
	// mismatch (e.g. ha toggled away from the live topology).
	if isServiceNotFoundRollback(rfMsg) {
		iss.Kind = KindSpecMismatch
		iss.Summary = "Addon spec drifted from its live topology (a rollback referenced a resource that doesn't exist for the current spec)."
		iss.Action = ActionForceReconcile
		iss.Safe = false // needs a human to confirm which way the drift should resolve
		iss.Fix = "Reconcile the CR spec back to the live topology (e.g. set ha back to match the running StatefulSet), then re-reconcile."
		return iss, true
	}

	// Generic failed release: a force-reconcile is a safe first attempt —
	// it just re-runs helm upgrade, which now succeeds if the cause was
	// transient or already fixed upstream.
	iss.Action = ActionForceReconcile
	iss.Safe = true
	iss.Fix = "Re-run the helm upgrade (force a reconcile). Safe to retry; if it keeps failing the detail above is the root cause."
	return iss, true
}

// newBackupSecretCheck returns a per-addon check for the silent-backup
// failure mode: spec.backup.schedule set, but the kuso-backup-s3 Secret
// the chart-rendered backup CronJob mounts is absent from the addon's
// EXECUTION namespace (project spec.namespace, else the scanned ns).
// Every scheduled run then dies in CreateContainerConfigError — the
// addon looks backed up while producing zero backups, and neither the
// CR conditions nor `backup health` (control-plane CronJob only)
// surfaces it. Found live on fieldshop: 2+ days of ~13s-interval
// failures visible only via kubectl.
//
// The project list and per-namespace Secret lookups are resolved
// lazily and memoised — a cluster with no backup schedules pays
// nothing. Lookup failures fail SILENT-HEALTHY (skip the check, not
// the scan): this scanner is read-only advisory, and a flaky Secrets
// GET must not paint 45 healthy addons red. Requires Clientset (nil in
// some unit-test fixtures → check disabled).
func (s *Scanner) newBackupSecretCheck(ctx context.Context, namespace string) func(context.Context, *kube.KusoAddon) (Issue, bool) {
	disabled := s.Kube == nil || s.Kube.Clientset == nil
	var execNS map[string]string // project → execution ns, nil until loaded
	secretPresent := map[string]bool{}
	return func(ctx context.Context, a *kube.KusoAddon) (Issue, bool) {
		if disabled || a.Spec.Backup == nil || a.Spec.Backup.Schedule == "" {
			return Issue{}, false
		}
		if !kube.AddonBackupCronJobRendered(a) {
			// The chart renders no CronJob for this shape — a missing
			// Secret is irrelevant, but the schedule is inert.
			return Issue{
				Resource:  a.Name,
				Namespace: a.Namespace,
				Project:   a.Labels["kuso.sislelabs.com/project"],
				Type:      "addon",
				AddonKind: a.Labels["kuso.sislelabs.com/addon-kind"],
				Kind:      KindBackupUnrendered,
				Severity:  SeverityInfo,
				Summary:   "Backup schedule is set but this addon shape gets no backup CronJob — the schedule is inert.",
				Fix:       "Remove the schedule, or move backups to a supported shape.",
			}, true
		}
		if execNS == nil {
			execNS = map[string]string{}
			projects, perr := s.Kube.ListKusoProjects(ctx, namespace)
			if perr != nil {
				disabled = true
				return Issue{}, false
			}
			for i := range projects {
				if pns := projects[i].Spec.Namespace; pns != "" {
					execNS[projects[i].Name] = pns
				}
			}
		}
		project := a.Labels["kuso.sislelabs.com/project"]
		ns := execNS[project]
		if ns == "" {
			// The addon CR lives where its workloads render — for a
			// custom-namespace addon reached via the multi-ns scan,
			// that's its own namespace, not the home one.
			ns = a.Namespace
		}
		if ns == "" {
			ns = namespace
		}
		present, seen := secretPresent[ns+"/"+project]
		if !seen {
			// The shared copy, or a scoped project's own Secret.
			var gerr error
			present, gerr = s.Kube.BackupSecretPresent(ctx, ns, project)
			if gerr != nil {
				return Issue{}, false // transient lookup failure — skip, don't flag
			}
			secretPresent[ns+"/"+project] = present
		}
		if present {
			return Issue{}, false
		}
		return Issue{
			Resource:  a.Name,
			Namespace: a.Namespace,
			Project:   project,
			Type:      "addon",
			AddonKind: a.Labels["kuso.sislelabs.com/addon-kind"],
			Kind:      KindBackupSecretMissing,
			Severity:  SeverityCritical, // "backed up" that isn't is a data-loss trap, not a degradation
			Summary:   "Scheduled backups are configured but the kuso-backup-s3 Secret is missing — every run produces nothing; this addon has NO backups.",
			Detail:    fmt.Sprintf("spec.backup.schedule=%q but Secret kuso-backup-s3 does not exist in namespace %s; every scheduled run no-ops (on pre-fix charts it fails CreateContainerConfigError).", a.Spec.Backup.Schedule, ns),
			Fix:       "Configure the instance backup S3 target (Settings → Backups, or `kuso backup settings set`) — or remove this addon's backup schedule if backups are not wanted.",
		}, true
	}
}

// ClassifyEnv inspects one environment CR for a failed rollout.
func ClassifyEnv(e *kube.KusoEnvironment) (Issue, bool) {
	rf, rfMsg := conditionStatus(e.Status, "ReleaseFailed")
	if truthy(rf) {
		return Issue{
			Resource:  e.Name,
			Namespace: e.Namespace,
			Project:   e.Labels["kuso.sislelabs.com/project"],
			Type:      "environment",
			Kind:      KindReleaseFailed,
			Severity:  SeverityCritical, // an env release failing can mean the deployed app is broken
			Summary:   "Environment rollout failed — the deployed app may be running stale or broken.",
			Detail:    rfMsg,
			Action:    ActionForceReconcile,
			Safe:      true,
			Fix:       "Force a reconcile to retry the rollout. If it persists, roll back to the last good build from Deployments.",
		}, true
	}
	return Issue{}, false
}

// ClassifyStuckDeletion flags a CR deleted more than deletionStuckAfter ago
// that finalizers still hold. Surface-only: removing another controller's
// finalizer skips whatever cleanup it guards.
func ClassifyStuckDeletion(typ, project string, m *metav1.ObjectMeta, now time.Time) (Issue, bool) {
	if m.DeletionTimestamp == nil || len(m.Finalizers) == 0 || now.Sub(m.DeletionTimestamp.Time) < deletionStuckAfter {
		return Issue{}, false
	}
	return Issue{
		Resource:  m.Name,
		Namespace: m.Namespace,
		Project:   project,
		Type:      typ,
		Kind:      KindDeletionStuck,
		Severity:  SeverityWarning,
		Summary: fmt.Sprintf("Deleted %s ago but still held by finalizer %s, so it is not gone.",
			now.Sub(m.DeletionTimestamp.Time).Truncate(time.Minute), strings.Join(m.Finalizers, ", ")),
		Fix: "Find the controller that owns the finalizer and let it finish (its logs say why it can't). Removing the finalizer by hand skips that cleanup.",
	}, true
}

// ClassifyProject inspects one project CR for a failed release. The
// project chart renders the namespace-level plumbing (network policy,
// shared secrets), so a broken chart there silently freezes those for
// every service in the project. Surface-only: the remediator's reconcile
// bump only knows addon and environment CRs.
func ClassifyProject(p *kube.KusoProject) (Issue, bool) {
	for _, ct := range []string{"ReleaseFailed", "Irreconcilable"} {
		st, msg := conditionStatus(p.Status, ct)
		if !truthy(st) {
			continue
		}
		return Issue{
			Resource:  p.Name,
			Namespace: p.Namespace,
			Project:   p.Name,
			Type:      "project",
			Kind:      KindReleaseFailed,
			Severity:  SeverityWarning,
			Summary:   "Project helm release is failing (" + ct + ") — project-level resources won't update until this clears.",
			Detail:    msg,
			Fix:       "Read the helm error in Detail and fix the project spec or chart; the operator retries on its next reconcile.",
		}, true
	}
	return Issue{}, false
}

// projectInstallGrace is how long the operator may take to install a new
// project before its missing release counts as a failure.
const projectInstallGrace = 15 * time.Minute

// ClassifyProjectInstall flags a project the operator never installed.
// helm-operator sets no condition when it can't create the release at all
// (a release of that name already exists), so the failure conditions above
// stay absent while the project's pods run without its NetworkPolicies.
func ClassifyProjectInstall(p *kube.KusoProject, now time.Time) (Issue, bool) {
	if p.DeletionTimestamp != nil || p.CreationTimestamp.IsZero() || now.Sub(p.CreationTimestamp.Time) < projectInstallGrace {
		return Issue{}, false
	}
	if conds, _ := p.Status["conditions"].([]any); len(conds) > 0 {
		return Issue{}, false
	}
	return Issue{
		Resource:  p.Name,
		Namespace: p.Namespace,
		Project:   p.Name,
		Type:      "project",
		Kind:      KindProjectNotInstalled,
		Severity:  SeverityCritical,
		Summary:   "The operator never installed this project's helm release, so it has no NetworkPolicies or quota.",
		Detail:    "The usual cause is another kuso resource in the home namespace with the same name as the project (the operator logs \"duplicate release name\").",
		Fix:       "Rename or delete the service, environment, addon or cron that shares the project's name, or recreate the project under another name.",
	}, true
}

// ClassifyProjectIsolation flags a project whose network policy is on but
// doesn't isolate its envs (envIsolation off), or isolates them from
// production only (isolateNonProdEnvs off). Surface-only: enabling rolls
// env pods once, so it stays an operator decision.
func ClassifyProjectIsolation(p *kube.KusoProject) (Issue, bool) {
	np := p.Spec.NetworkPolicy
	if np != nil && np.Enabled != nil && !*np.Enabled {
		return Issue{}, false
	}
	on := func(b *bool) bool { return b != nil && *b }
	iss := Issue{
		Resource:   p.Name,
		Namespace:  p.Namespace,
		Project:    p.Name,
		Type:       "project",
		Kind:       KindEnvIsolationOff,
		Fix:        "Stamp the envs, wait for their pods to roll, then turn isolation on. The command does all three and refuses while any env pod is unlabelled.",
		RunbookCmd: "kuso project isolation enable " + p.Name,
	}
	switch {
	case np == nil || !on(np.EnvIsolation):
		iss.Severity = SeverityWarning
		iss.Summary = "Env isolation is off: PR previews, env groups and named envs can open connections to production pods and addons."
	case !on(np.IsolateNonProdEnvs):
		iss.Severity = SeverityInfo
		iss.Summary = "Non-production envs aren't isolated from each other: a PR preview can reach staging's pods."
	default:
		return Issue{}, false
	}
	return iss, true
}

// isImmutableVCTError matches the helm error emitted when a StatefulSet's
// volumeClaimTemplates (or another immutable spec field) is patched —
// the signature of the cluster-wide addon outage.
func isImmutableVCTError(msg string) bool {
	m := strings.ToLower(msg)
	return strings.Contains(m, "updates to statefulset spec for fields other than") ||
		isExplicitVCTError(m)
}

// isExplicitVCTError reports whether the error names volumeClaimTemplates.
// The generic "fields other than" message is identical for a selector or
// serviceName change, where the recreated StatefulSet would not adopt the
// orphaned pod — only an explicit VCT error is safe to fix unattended.
func isExplicitVCTError(msg string) bool {
	m := strings.ToLower(msg)
	return strings.Contains(m, "statefulset") && strings.Contains(m, "forbidden") && strings.Contains(m, "volumeclaimtemplates")
}

// isServiceNotFoundRollback matches the helm rollback failure where a
// resource the rollback wants doesn't exist for the current spec — the
// signature of a spec/topology drift (e.g. ha-toggle on a live cluster).
func isServiceNotFoundRollback(msg string) bool {
	m := strings.ToLower(msg)
	return strings.Contains(m, "rollback") && strings.Contains(m, "no service with the name")
}

// conditionStatus pulls one condition's (status, message) out of the
// unstructured status.conditions[] array. Returns ("","") when absent.
func conditionStatus(status map[string]any, condType string) (statusVal, message string) {
	if status == nil {
		return "", ""
	}
	conds, ok := status["conditions"].([]any)
	if !ok {
		return "", ""
	}
	for _, c := range conds {
		cm, ok := c.(map[string]any)
		if !ok {
			continue
		}
		if asString(cm["type"]) == condType {
			return asString(cm["status"]), asString(cm["message"])
		}
	}
	return "", ""
}

func asString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

// truthy reports whether a k8s condition status string is True.
func truthy(s string) bool { return strings.EqualFold(s, "True") }

// ClassifyEnvImage asks the registry whether the image a live env runs still
// exists. CR conditions can't tell: five staging envs ran for weeks on tags
// the sweep had removed, kept alive only by node-local layer caches, while
// health reported them fine. The first reschedule failed ImagePullBackOff.
//
// Only the in-cluster registry is probed (RegistryHost prefix); a probe error
// is a transient, not evidence, and nil prober is a no-op.
func ClassifyEnvImage(ctx context.Context, prober ImageProber, registryHost string, e *kube.KusoEnvironment) (Issue, bool) {
	if prober == nil || registryHost == "" || e == nil || e.Spec.Image == nil || e.Spec.Image.Tag == "" {
		return Issue{}, false
	}
	repo := e.Spec.Image.Repository
	if !strings.HasPrefix(repo, registryHost+"/") {
		return Issue{}, false
	}
	repo = strings.TrimPrefix(repo, registryHost+"/")
	digest, err := prober.ResolveTagDigest(ctx, repo, e.Spec.Image.Tag)
	if err != nil || digest != "" {
		return Issue{}, false
	}
	project := e.Spec.Project
	if project == "" {
		project = e.Labels["kuso.sislelabs.com/project"]
	}
	service := strings.TrimPrefix(e.Spec.Service, project+"-")
	fix := fmt.Sprintf("kuso redeploy %s %s", project, service)
	if e.Spec.Branch != "" {
		fix += " --branch " + e.Spec.Branch
	}
	return Issue{
		Resource:  e.Name,
		Namespace: e.Namespace,
		Project:   project,
		Type:      "environment",
		Kind:      KindImageMissingFromRegistry,
		Severity:  SeverityCritical,
		Summary:   "This environment's image no longer exists in the registry — it keeps running only while its node still caches the layers; the next reschedule fails ImagePullBackOff.",
		Detail:    fmt.Sprintf("spec.image %s:%s is not in %s (HEAD manifest 404). The image was most likely removed by build/image retention after the env stopped rebuilding.", repo, e.Spec.Image.Tag, registryHost),
		Fix:       fix + "  — rebuilds the image and promotes it to this environment",
	}, true
}
