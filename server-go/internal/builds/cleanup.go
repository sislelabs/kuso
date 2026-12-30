// Background cleanup of finished KusoBuild CRs and the helm-release
// secrets they leave behind.
//
// Why this exists: helm-operator reconciles every KusoBuild CR every
// 60s, and "reconcile" means render the chart + run a `helm upgrade`
// dry-run + diff against the live release — not free. Without
// pruning, a cluster that's seen 50 builds since yesterday burns
// real CPU on dead work. The build-state=done watch selector
// (operator/watches.yaml) already short-circuits the reconcile, but
// we still want the CR/release records gone so they don't bloat the
// k3s SQLite datastore (etcd-equivalent) over time.
//
// Two passes per tick:
//   1. Delete KusoBuild CRs older than retention with
//      kuso.sislelabs.com/build-state=done. The owned helm release
//      secret goes with the CR via the helm-operator's uninstall
//      finalizer (which the existing finalizer-sweep clears if
//      stuck).
//   2. Sweep orphan sh.helm.release.v1.* Secrets — releases whose
//      owning CR is gone but whose helm release secret never got
//      uninstalled (typically because the operator was down or the
//      finalizer raced).

package builds

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"kuso/server/internal/kube"
)

// SweepFinishedBuilds deletes KusoBuild CRs in `namespace` whose
// build-state label is "done" and whose creation timestamp is older
// than `keepFor`. Returns the count deleted. Errors per-CR are
// logged to logFn but don't abort the sweep.
func SweepFinishedBuilds(ctx context.Context, kc *kube.Client, namespace string, keepFor time.Duration, logFn func(msg string, kv ...any)) (int, error) {
	cutoff := time.Now().Add(-keepFor)
	list, err := kc.ListKusoBuildsByLabels(ctx, namespace, map[string]string{
		"kuso.sislelabs.com/build-state": "done",
	})
	if err != nil {
		return 0, fmt.Errorf("list finished builds: %w", err)
	}
	deleted := 0
	for i := range list {
		item := &list[i]
		ts := item.CreationTimestamp
		if ts.IsZero() || ts.Time.After(cutoff) {
			continue
		}
		name := item.Name
		if err := kc.Dynamic.Resource(kube.GVRBuilds).Namespace(namespace).
			Delete(ctx, name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			if logFn != nil {
				logFn("delete finished build", "name", name, "err", err)
			}
			continue
		}
		deleted++
	}
	return deleted, nil
}

// CapBuildsPerService trims finished KusoBuild CRs so each service
// retains at most `max` of its most-recent done builds. Anything
// older is deleted regardless of age — guards against a hot-fix loop
// piling up 500 successful builds in an hour from outgrowing the
// daily SweepFinishedBuilds tick.
//
// Why this is a separate sweep from SweepFinishedBuilds (which is
// age-based): the leader-gated 24h tick can pause for a full day if
// the leader pod dies + lease takes a minute to re-elect + the next
// tick lands a day later. This cap-based sweep runs on every replica
// from the build poller's tick (every ~6min) so a busy cluster can't
// outgrow retention while the leader is unavailable.
//
// "Most recent" is by creationTimestamp. Errors per-CR are logged
// and counted but don't abort the sweep.
func CapBuildsPerService(ctx context.Context, kc *kube.Client, namespace string, max int, logFn func(msg string, kv ...any)) (int, error) {
	if max <= 0 {
		return 0, nil
	}
	list, err := kc.ListKusoBuildsByLabels(ctx, namespace, map[string]string{
		"kuso.sislelabs.com/build-state": "done",
	})
	if err != nil {
		return 0, fmt.Errorf("list finished builds: %w", err)
	}
	// Group by service label. Builds without the label (very old, pre
	// the labelling change) are skipped — they'll fall out via the
	// age-based SweepFinishedBuilds.
	type build struct {
		name string
		ts   time.Time
	}
	byService := map[string][]build{}
	for i := range list {
		item := &list[i]
		svc := item.Labels["kuso.sislelabs.com/service"]
		if svc == "" {
			continue
		}
		byService[svc] = append(byService[svc], build{name: item.Name, ts: item.CreationTimestamp.Time})
	}
	deleted := 0
	for svc, builds := range byService {
		if len(builds) <= max {
			continue
		}
		// Sort newest first; keep the first `max`, delete the rest.
		// Stable sort so two builds with identical timestamps (rare
		// but possible in a synthetic-ref redeploy burst) retain
		// their list order for deterministic behaviour.
		for i := 1; i < len(builds); i++ {
			j := i
			for j > 0 && builds[j].ts.After(builds[j-1].ts) {
				builds[j], builds[j-1] = builds[j-1], builds[j]
				j--
			}
		}
		for _, b := range builds[max:] {
			if err := kc.Dynamic.Resource(kube.GVRBuilds).Namespace(namespace).
				Delete(ctx, b.name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
				if logFn != nil {
					logFn("cap: delete build", "service", svc, "build", b.name, "err", err)
				}
				continue
			}
			deleted++
		}
	}
	return deleted, nil
}

// imageRetentionRecord is the internal shape the sweep reasons over.
// Live KusoBuild CRs and archived ArchivedImageRecords both project onto
// this so the window spans the full history, not just live CRs.
type imageRetentionRecord struct {
	buildName string
	project   string
	service   string // short name
	repo      string // "<project>/<name the image was pushed under>"
	imageTag  string
	createdAt time.Time
	succeeded bool
	branch    string
	// elsewhere: made for a pull request, another environment or a check,
	// so production can't be rolled back to it.
	elsewhere bool
}

// madeElsewhere reads a build's own record of what it was made for.
func madeElsewhere(previewEnv, targetEnv string, check bool) bool {
	return previewEnv != "" || check || (targetEnv != "" && targetEnv != "production")
}

// ArchivedImageRecord is the exported shape main.go's db adapter hands
// to the sweep for builds whose CR is already GC'd. (Mirror of
// db.ArchivedImage so the builds package doesn't import db.)
type ArchivedImageRecord struct {
	BuildName string
	Project   string
	Service   string
	BuiltAs   string // the service's name when the image was pushed
	ImageTag  string
	Status    string
	CreatedAt time.Time
	Branch    string
	// PreviewEnv, TargetEnv and BuildCheck say what the build was made for.
	PreviewEnv string
	TargetEnv  string
	BuildCheck bool
}

// ImageRecordLister supplies archived (CR-gone) build summaries for a
// namespace so the sweep can see builds whose CR is already deleted, and
// lets the sweep blank a record's imageTag once its registry image is
// pruned (so the UI stops offering rollback for it). Exported so main.go
// can wire a db-backed adapter.
type ImageRecordLister interface {
	ListArchivedImages(ctx context.Context, namespace string) ([]ArchivedImageRecord, error)
	ClearImageTag(ctx context.Context, project, buildName string) error
}

// SweepImagesPastWindow keeps the `keep` most-recent SUCCEEDED builds of
// each service's production branch, and as many of all its other builds
// together (by createdAt, across live CRs + archived records), and deletes the registry image TAG of every older succeeded build, so the
// registry doesn't grow unbounded. The DB record is left intact — the
// Deployments tab still lists the build; it just can't be rolled back to
// once its image is gone, and the next weekly registry GC reclaims the
// now-untagged blobs.
//
// Only the default in-cluster registry is pruned (the caller passes a
// del that no-ops for external registries). Untagging is idempotent
// (404 → nil), so a re-run is safe. Mirrors CapBuildsPerService's
// namespace-listing shape. Errors per-image are logged and counted but
// don't abort the sweep.
func SweepImagesPastWindow(
	ctx context.Context,
	kc *kube.Client,
	namespace string,
	lister ImageRecordLister,
	del ImageDeleter,
	keep int,
	logFn func(msg string, kv ...any),
) (int, error) {
	if keep <= 0 || del == nil {
		return 0, nil
	}
	list, err := kc.ListKusoBuildsByLabels(ctx, namespace, map[string]string{
		"kuso.sislelabs.com/build-state": "done",
	})
	if err != nil {
		return 0, fmt.Errorf("image-sweep list builds: %w", err)
	}

	// Group succeeded, image-bearing builds by (project, service). A live
	// CR wins over an archived record of the same build name.
	byKey := map[svcKey][]imageRetentionRecord{}
	seen := map[string]bool{}
	add := func(project string, r imageRetentionRecord) {
		if r.imageTag == "" || seen[r.buildName] {
			return
		}
		seen[r.buildName] = true
		byKey[svcKey{project, r.service}] = append(byKey[svcKey{project, r.service}], r)
	}
	for i := range list {
		b := &list[i]
		if b.Spec.DryRun {
			// Pushed nothing: no slot in the window, and its archived
			// row (which may carry a tag) must not take one either.
			seen[b.Name] = true
			continue
		}
		ph := buildPhase(b)
		if b.Spec.Image == nil || !imageBearingPhase(ph) {
			continue
		}
		add(b.Spec.Project, imageRetentionRecord{
			buildName: b.Name,
			service:   strings.TrimPrefix(b.Spec.Service, b.Spec.Project+"-"),
			repo:      b.Spec.Project + "/" + builtAs(b),
			imageTag:  b.Spec.Image.Tag,
			createdAt: b.CreationTimestamp.Time,
			succeeded: ph == "succeeded",
			branch:    b.Spec.Branch,
			elsewhere: madeElsewhere(b.Annotations[AnnPreviewEnv], b.Annotations[AnnTargetEnv], isBuildCheck(b)),
		})
	}
	// Projects that actually live in THIS namespace. Archived rows are
	// keyed by project, and the DB has no namespace column, so this is
	// what scopes them to the namespace being swept.
	//
	// Load-bearing: `protected` below is built from
	// ListKusoEnvironments(namespace) — namespace-scoped. If archived rows
	// from OTHER namespaces are merged in, their (project, service) groups
	// contain no live CRs and nothing protects them, so the sweep untags
	// images that another namespace is actively running. That is the exact
	// ImagePullBackOff outage the protection block above exists to prevent.
	nsProjects := map[string]bool{}
	for i := range list {
		nsProjects[list[i].Spec.Project] = true
	}
	if envs, eerr := kc.ListKusoEnvironments(ctx, namespace); eerr == nil {
		for i := range envs {
			if p := envs[i].Spec.Project; p != "" {
				nsProjects[p] = true
			}
		}
	}
	if lister != nil {
		archived, lerr := lister.ListArchivedImages(ctx, namespace)
		if lerr != nil {
			if logFn != nil {
				logFn("image-sweep: list archived", "ns", namespace, "err", lerr)
			}
		} else {
			skipped := 0
			for _, a := range archived {
				if !nsProjects[a.Project] {
					skipped++
					continue // belongs to another namespace; not ours to sweep
				}
				if !imageBearingPhase(a.Status) {
					continue
				}
				add(a.Project, imageRetentionRecord{
					buildName: a.BuildName,
					project:   a.Project,
					service:   a.Service,
					repo:      a.Project + "/" + cmp.Or(a.BuiltAs, a.Service),
					imageTag:  a.ImageTag,
					createdAt: a.CreatedAt,
					succeeded: a.Status == "succeeded",
					branch:    a.Branch,
					elsewhere: madeElsewhere(a.PreviewEnv, a.TargetEnv, a.BuildCheck),
				})
			}
			// Expected on every sweep of every namespace: archived rows
			// carry no namespace, so each sweep skips the others' rows.
			// At Warn this was 1,680 lines a day of normal operation.
			if skipped > 0 {
				slog.Default().Debug("image-sweep: skipped archived rows from other namespaces",
					"ns", namespace, "skipped", skipped)
			}
		}
	}

	// Never untag an image a live env is currently running. Envs that
	// rarely rebuild (staging branches, long-lived previews) fall out of
	// the newest-N window while other envs keep building; sweeping their
	// tag turns the next pod restart into a permanent ImagePullBackOff.
	//
	// Envs, crons and runs are read live, not from the informer cache: a
	// rollback that just re-pointed an env at an old tag may not have
	// reached the cache yet, and untagging it then turns the rollback
	// into ImagePullBackOff (BLOB-9).
	protected := map[string]bool{}
	live := protectedImages{tags: map[string]bool{}, digests: map[string]bool{}, repos: map[string]bool{}}
	if envs, eerr := liveList[kube.KusoEnvironment](ctx, kc, kube.GVREnvironments, namespace); eerr != nil {
		// Fail CLOSED: without the live-env view we can't know which
		// tags are load-bearing, and a skipped sweep is recoverable
		// while an over-eager one is not.
		return 0, fmt.Errorf("image-sweep list envs: %w", eerr)
	} else {
		markNonProduction(byKey, envs)
		for i := range envs {
			// PendingImage is a held rollout (approval/promotion): nothing
			// runs it yet, but approving it pulls it.
			for _, img := range []*kube.KusoImage{envs[i].Spec.Image, envs[i].Spec.PendingImage} {
				live.addKuso(img)
				if img == nil || img.Tag == "" {
					continue
				}
				// Env repositories are "<registry-host>/<project>/<service>";
				// untag targets are "<project>/<service>". Strip the host.
				repo := img.Repository
				if idx := strings.Index(repo, "/"); idx >= 0 {
					repo = repo[idx+1:]
				}
				protected[repo+":"+img.Tag] = true
			}
		}
	}
	// Same protection for crons. A KusoCron carries its own copy of an
	// image tag, and a PINNED cron deliberately sits still while its
	// service keeps building — so it falls out of the newest-N window
	// faster than anything else and its tag gets swept. That is exactly
	// how acornshop-internal-system-daily-sweeps broke: the sweep
	// untagged 9bca1d03de79 while the cron still referenced it, and
	// every subsequent fire was an unrecoverable ImagePullBackOff.
	//
	// Fail CLOSED like the env lookup above: without the cron view we
	// cannot know which tags are load-bearing, and a skipped sweep is
	// recoverable while an over-eager one is not.
	if crons, cerr := liveList[kube.KusoCron](ctx, kc, kube.GVRCrons, namespace); cerr != nil {
		return 0, fmt.Errorf("image-sweep list crons: %w", cerr)
	} else {
		for i := range crons {
			img := crons[i].Spec.Image
			if img == nil || img.Tag == "" {
				continue
			}
			repo := img.Repository
			if idx := strings.Index(repo, "/"); idx >= 0 {
				repo = repo[idx+1:]
			}
			protected[repo+":"+img.Tag] = true
		}
	}

	// Runs and live pods too. A wedged rollout keeps the OLD ReplicaSet
	// serving an image no env references any more (each crashlooping
	// push already re-pointed spec.image); untagging it means the next
	// eviction of those pods has no good image to pull. Same pod-aware
	// view the orphan sweep uses. Fail closed like the lists above.
	runs, rerr := liveList[kube.KusoRun](ctx, kc, kube.GVRRuns, namespace)
	if rerr != nil {
		return 0, fmt.Errorf("image-sweep list runs: %w", rerr)
	}
	for i := range runs {
		live.addKuso(runs[i].Spec.Image)
	}
	pods, perr := kc.Clientset.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{})
	if perr != nil {
		return 0, fmt.Errorf("image-sweep list pods: %w", perr)
	}
	for i := range pods.Items {
		live.addPod(&pods.Items[i])
	}
	// ReplicaSets kept for rollback (revisionHistoryLimit) too: a slept or
	// stopped env has no pods, and the last image that actually served
	// sits on an old ReplicaSet behind a wedged newer one.
	rss, rserr := kc.Clientset.AppsV1().ReplicaSets(namespace).List(ctx, metav1.ListOptions{})
	if rserr != nil {
		return 0, fmt.Errorf("image-sweep list replicasets: %w", rserr)
	}
	for i := range rss.Items {
		live.addPod(&corev1.Pod{Spec: rss.Items[i].Spec.Template.Spec})
	}
	for k := range live.tags {
		protected[k] = true
	}

	targets := imagesToUntag(byKey, keep, protected)

	// Digest-level protection. The tag-string check above is necessary
	// but NOT sufficient: registry deletion is by manifest DIGEST, and
	// deleting a digest removes it for every tag pointing at it. Two
	// byte-identical builds (same commit rebuilt, a retag) share one
	// digest, so untagging an aged-out unprotected tag could kill the
	// manifest a protected live tag (env or cron image) depends on —
	// the next pod restart is then an unrecoverable ImagePullBackOff.
	// Resolve every protected tag's digest (only for repos that
	// actually have untag targets) and refuse to delete any manifest
	// whose digest a protected tag references. Fail CLOSED on resolve
	// errors, matching the env/cron list behaviour above: a skipped
	// sweep is recoverable, an over-eager one is not.
	reposWithTargets := map[string]bool{}
	for _, t := range targets {
		reposWithTargets[t.repo] = true
	}
	protectedDigests := map[string]bool{} // "<repo>@<digest>"
	for k := range live.digests {
		protectedDigests[k] = true
	}
	// Every tag the sweep keeps is load-bearing at the digest level too:
	// a rollback target in the keep window (or a failed build still in
	// its grace) shares a manifest with an aged-out rebuild of the same
	// commit just as a live env tag can (BLOB-12).
	digestGuarded := maps.Clone(protected)
	targetTags := map[string]bool{}
	for _, t := range targets {
		targetTags[t.repo+":"+t.tag] = true
	}
	for _, recs := range byKey {
		for _, r := range recs {
			if key := r.repo + ":" + r.imageTag; !targetTags[key] {
				digestGuarded[key] = true
			}
		}
	}
	for pt := range digestGuarded {
		idx := strings.LastIndex(pt, ":")
		if idx < 0 {
			continue
		}
		repo, tag := pt[:idx], pt[idx+1:]
		if !reposWithTargets[repo] {
			continue
		}
		dg, derr := del.ResolveTagDigest(ctx, repo, tag)
		if derr != nil {
			return 0, fmt.Errorf("image-sweep resolve protected digest %s: %w", pt, derr)
		}
		if dg != "" {
			protectedDigests[repo+"@"+dg] = true
		}
	}

	deleted := 0
	for _, t := range targets {
		// The views above are minutes old by the last delete: a rollback
		// or cron pinned to an aged-out tag since must not lose its image.
		if used, uerr := tagInUseNow(ctx, kc, namespace, t); uerr != nil || used {
			if logFn != nil {
				logFn("image-sweep: tag in use now, or unreadable — skipped", "repo", t.repo, "tag", t.tag, "err", uerr)
			}
			continue
		}
		if len(protectedDigests) > 0 {
			dg, derr := del.ResolveTagDigest(ctx, t.repo, t.tag)
			if derr != nil {
				// Can't prove this manifest isn't shared with a
				// protected tag → skip it (fail closed, per-target).
				if logFn != nil {
					logFn("image-sweep: resolve target digest", "repo", t.repo, "tag", t.tag, "err", derr)
				}
				continue
			}
			if dg != "" && protectedDigests[t.repo+"@"+dg] {
				// Shares a manifest with a live env/cron tag. Leave the
				// tag AND its DB record alone — the image still exists,
				// so rollback to this build remains valid.
				if logFn != nil {
					logFn("image-sweep: tag shares digest with a protected image — skipped", "repo", t.repo, "tag", t.tag, "digest", dg)
				}
				continue
			}
		}
		if err := del.DeleteImageTag(ctx, t.repo, t.tag); err != nil {
			if logFn != nil {
				logFn("image-sweep: delete tag", "repo", t.repo, "tag", t.tag, "err", err)
			}
			continue
		}
		deleted++
		// Blank the archived record's imageTag so the Deployments tab
		// stops offering rollback for it (the image is gone). Best-effort
		// — on failure the rollback handler still rejects the pruned
		// image with a clear error, so the UI is just slightly stale.
		if lister != nil {
			if err := lister.ClearImageTag(ctx, t.project, t.buildName); err != nil && logFn != nil {
				logFn("image-sweep: clear record tag", "project", t.project, "build", t.buildName, "err", err)
			}
		}
	}
	return deleted, nil
}

// tagInUseNow reports whether an env or cron of the target's project
// references its tag, read live.
func tagInUseNow(ctx context.Context, kc *kube.Client, namespace string, t untagTarget) (bool, error) {
	project, _, _ := strings.Cut(t.repo, "/")
	uses := func(img *kube.KusoImage) bool {
		if img == nil || img.Tag != t.tag {
			return false
		}
		_, repo, _ := strings.Cut(img.Repository, "/")
		return repo == t.repo
	}
	envs, err := kube.LiveProjectList[kube.KusoEnvironment](ctx, kc, kube.GVREnvironments, namespace, project)
	if err != nil {
		return false, err
	}
	for i := range envs {
		if uses(envs[i].Spec.Image) || uses(envs[i].Spec.PendingImage) {
			return true, nil
		}
	}
	crons, err := kube.LiveProjectList[kube.KusoCron](ctx, kc, kube.GVRCrons, namespace, project)
	if err != nil {
		return false, err
	}
	for i := range crons {
		if uses(crons[i].Spec.Image) {
			return true, nil
		}
	}
	return false, nil
}

// svcKey groups builds by project + service short-name.
type svcKey struct{ project, service string }

// untagTarget is one image the sweep should delete + the record to clear.
type untagTarget struct {
	repo      string
	tag       string
	project   string
	buildName string
}

// markNonProduction marks the records built from a branch the service's
// production env doesn't deploy. A service whose production env (or its
// branch) is unknown keeps the marks its builds carry themselves.
func markNonProduction(byKey map[svcKey][]imageRetentionRecord, envs []kube.KusoEnvironment) {
	branches := map[svcKey]string{}
	for i := range envs {
		e := &envs[i]
		if kube.IsPreviewEnv(e) || (kube.EnvScope(e) != "production" && !kube.IsLegacyCopyEnv(e)) {
			continue
		}
		branches[svcKey{e.Spec.Project, strings.TrimPrefix(e.Spec.Service, e.Spec.Project+"-")}] = e.Spec.Branch
	}
	for k, recs := range byKey {
		home := branches[k]
		if home == "" {
			continue
		}
		for i := range recs {
			if recs[i].branch != "" && recs[i].branch != home {
				recs[i].elsewhere = true
			}
		}
	}
}

// imagesToUntag is the pure decision: per (project, service) group, keep
// the `keep` newest production records and the `keep` newest others, and
// return the untag targets for every older one. One shared window let five
// pull request builds take every image production could roll back to. Extracted from SweepImagesPastWindow so the windowing logic is
// unit-testable without a cluster or registry.
//
// protected is a "<project>/<service>:<tag>" set of images a live
// KusoEnvironment currently runs — those are NEVER untagged regardless
// of window position. A service whose env rarely rebuilds (a staging
// branch, a long-lived preview) otherwise falls out of the window while
// other envs keep building, and its next pod restart is an unrecoverable
// ImagePullBackOff.
func imagesToUntag(byKey map[svcKey][]imageRetentionRecord, keep int, protected map[string]bool) []untagTarget {
	var out []untagTarget
	now := nowFn()
	for k, all := range byKey {
		var recs, other []imageRetentionRecord
		for _, r := range all {
			r.repo = cmp.Or(r.repo, k.project+"/"+k.service)
			if r.succeeded {
				recs = append(recs, r)
			} else {
				other = append(other, r)
			}
		}
		sortRecordsNewestFirst(recs)
		// Rebuilds of one commit share a tag; an aged-out record must not
		// untag what a kept record still points at.
		kept := map[string]bool{}
		var past []imageRetentionRecord
		taken := map[bool]int{}
		for _, r := range recs {
			if taken[r.elsewhere] < keep {
				taken[r.elsewhere]++
				kept[r.repo+":"+r.imageTag] = true
			} else {
				past = append(past, r)
			}
		}
		for _, r := range past {
			if protected[r.repo+":"+r.imageTag] || kept[r.repo+":"+r.imageTag] {
				continue
			}
			out = append(out, untagTarget{repo: r.repo, tag: r.imageTag, project: k.project, buildName: r.buildName})
		}
		// B-29: a build that pushed but never went live (release hook
		// failed, hold expired, cancelled after push) never counted
		// toward the window, so its image was kept forever. It takes no
		// window slot; it goes once a later build succeeded and it is
		// old enough that a release retry is no longer plausible.
		if len(recs) == 0 {
			continue
		}
		newestOK := recs[0].createdAt
		for _, r := range other {
			if !r.createdAt.Before(newestOK) || now.Sub(r.createdAt) < failedImageGrace {
				continue
			}
			if protected[r.repo+":"+r.imageTag] || kept[r.repo+":"+r.imageTag] {
				continue
			}
			out = append(out, untagTarget{repo: r.repo, tag: r.imageTag, project: k.project, buildName: r.buildName})
		}
	}
	return out
}

// failedImageGrace keeps a never-promoted image around long enough for a
// release retry or a hold re-approval to still find it.
const failedImageGrace = 72 * time.Hour

var nowFn = time.Now

// imageBearingPhase reports whether a terminal build phase may have
// pushed an image. Only these feed the image-retention sweep.
func imageBearingPhase(phase string) bool {
	switch phase {
	case "succeeded", "release-failed", "failed", "cancelled":
		return true
	}
	return false
}

func sortRecordsNewestFirst(recs []imageRetentionRecord) {
	for i := 1; i < len(recs); i++ {
		j := i
		for j > 0 && recs[j].createdAt.After(recs[j-1].createdAt) {
			recs[j], recs[j-1] = recs[j-1], recs[j]
			j--
		}
	}
}

// helmReleaseOwnerGVRs are the kinds whose CRs own a helm release: every
// kind in operator/watches.yaml (a test keeps the two in sync).
var helmReleaseOwnerGVRs = []schema.GroupVersionResource{
	kube.GVRProjects,
	kube.GVRServices,
	kube.GVREnvironments,
	kube.GVRAddons,
	kube.GVRCrons,
	kube.GVRRuns,
}

// SweepOrphanHelmReleases removes Secrets named
// sh.helm.release.v1.<release>.v<rev> whose corresponding kuso CR no
// longer exists in the namespace. Only releases of the operator's own
// charts are swept, so a chart someone installed by hand into a kuso
// namespace keeps its record.
//
// Helm release secrets carry label `owner=helm` and `name=<release>`
// — we use the latter to identify the release. The version suffix
// is the secret's `version` label (or parsed from the name).
func SweepOrphanHelmReleases(ctx context.Context, kc *kube.Client, namespace string, logFn func(msg string, kv ...any)) (int, error) {
	secs, err := kc.Clientset.CoreV1().Secrets(namespace).List(ctx, metav1.ListOptions{
		LabelSelector: "owner=helm",
	})
	if err != nil {
		return 0, fmt.Errorf("list helm release secrets: %w", err)
	}

	// Collect every kuso CR name in the namespace across our known
	// GVRs into a single set. We can be conservative — anything we
	// don't recognise is left alone.
	live := map[string]struct{}{}
	for _, g := range helmReleaseOwnerGVRs {
		l, err := kc.Dynamic.Resource(g).Namespace(namespace).List(ctx, metav1.ListOptions{})
		if err != nil {
			// An unknown owner set would mark every release of this kind
			// orphaned; skip the sweep until the next tick instead.
			return 0, fmt.Errorf("list %s for orphan sweep: %w", g.Resource, err)
		}
		for i := range l.Items {
			live[l.Items[i].GetName()] = struct{}{}
		}
	}

	deleted := 0
	for i := range secs.Items {
		sec := &secs.Items[i]
		release := sec.Labels["name"]
		if release == "" {
			// Older helm versions stored the release name only in the
			// secret's own name `sh.helm.release.v1.<release>.v<rev>`.
			// We parse it back out.
			n := sec.Name
			if !strings.HasPrefix(n, "sh.helm.release.v1.") {
				continue
			}
			rest := strings.TrimPrefix(n, "sh.helm.release.v1.")
			// rest = "<release>.v<rev>" — strip the trailing .v<digits>.
			if i := strings.LastIndex(rest, ".v"); i > 0 {
				release = rest[:i]
			}
		}
		if release == "" {
			continue
		}
		if _, isLive := live[release]; isLive {
			continue
		}
		// A release of any other chart is someone's own install.
		if !kusoCharts[helmReleaseChart(sec)] {
			continue
		}
		if err := kc.Clientset.CoreV1().Secrets(namespace).Delete(ctx, sec.Name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			if logFn != nil {
				logFn("delete orphan helm release", "name", sec.Name, "err", err)
			}
			continue
		}
		deleted++
	}
	return deleted, nil
}

// kusoCharts are the charts the operator installs, one per CRD kind.
var kusoCharts = map[string]bool{
	"kusoproject": true, "kusoservice": true, "kusoenvironment": true,
	"kusoaddon": true, "kusocron": true, "kusorun": true,
}

// maxHelmRelease bounds a decompressed release record; Helm's own limit on
// the Secret is 1 MiB compressed.
const maxHelmRelease = 64 << 20

// helmReleaseChart returns the name of the chart a Helm release Secret
// records, "" when it can't be read. The "release" value is the release as
// JSON, gzipped and base64 encoded.
func helmReleaseChart(sec *corev1.Secret) string {
	raw, err := base64.StdEncoding.DecodeString(string(sec.Data["release"]))
	if err != nil {
		return ""
	}
	var body io.Reader = bytes.NewReader(raw)
	if bytes.HasPrefix(raw, []byte{0x1f, 0x8b}) {
		zr, err := gzip.NewReader(body)
		if err != nil {
			return ""
		}
		defer zr.Close()
		body = zr
	}
	var rel struct {
		Chart struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
		} `json:"chart"`
	}
	if err := json.NewDecoder(io.LimitReader(body, maxHelmRelease)).Decode(&rel); err != nil {
		return ""
	}
	return rel.Chart.Metadata.Name
}

// LogAdapter wraps a *slog.Logger as a (msg, kv...) callback for the
// sweep functions above. Tiny shim — the sweep functions accept a
// plain `func(msg string, kv ...any)` so they don't pull slog into
// the public API.
func LogAdapter(l *slog.Logger) func(msg string, kv ...any) {
	return func(msg string, kv ...any) { l.Warn(msg, kv...) }
}
