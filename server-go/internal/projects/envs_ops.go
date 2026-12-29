package projects

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"kuso/server/internal/backup"
	"kuso/server/internal/kube"
)

// ListEnvironments returns the environments in a project (label-filtered).
func (s *Service) ListEnvironments(ctx context.Context, project string) ([]kube.KusoEnvironment, error) {
	return s.listEnvsForProject(ctx, project)
}

// GetEnvironment loads one environment by name.
func (s *Service) GetEnvironment(ctx context.Context, project, env string) (*kube.KusoEnvironment, error) {
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return nil, err
	}
	e, err := s.Kube.GetKusoEnvironment(ctx, ns, env)
	if apierrors.IsNotFound(err) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if e.Spec.Project != project {
		// Don't leak cross-project envs even if the URL is guessed.
		return nil, ErrNotFound
	}
	return e, nil
}

// SweepExpiredPreviews scans every preview KusoEnvironment in the
// configured namespace and deletes any whose spec.ttl.expiresAt is in
// the past. Webhooks are the primary teardown mechanism; this is the
// safety net for missed close events / suspended Apps / past outages.
//
// When PreviewPROpen is wired, an expired env is only deleted after
// GitHub confirms its PR is no longer open. An OPEN PR gets its
// expiresAt re-stamped (project ttlDays) instead — the TTL alone is
// not evidence of abandonment, just of no pushes: gadgets PR 46 sat
// quietly for 7 days while still open and under review, and the sweep
// silently tore its preview down (2026-08-06). A check error keeps
// the env for this tick; the 5-minute ticker retries. Without the
// checker (nil, e.g. no GitHub App configured) the legacy
// delete-on-expiry behaviour is unchanged.
//
// Returns the number of envs deleted. Errors against individual envs
// are logged via the supplied callback (or swallowed when nil) so one
// flaky teardown doesn't stop the sweep.
//
// previewPRCheckGraceCap bounds how long a check-error can defer the
// delete: past this far beyond expiresAt the failure is treated as
// permanent (App uninstalled, repo transferred — it retries every 5
// minutes, so 14 days ≈ 4000 consecutive failures) and the env is
// deleted anyway. An open PR under active review re-stamps its TTL on
// every push, so a genuinely live preview doesn't sit weeks past
// expiry. Without the cap an uninstalled App leaked the preview env +
// DB clone + PVC forever.
const previewPRCheckGraceCap = 14 * 24 * time.Hour

func (s *Service) SweepExpiredPreviews(ctx context.Context, onErr func(name string, err error)) (int, error) {
	// Build the set of namespaces to scan: home + every distinct
	// spec.namespace declared by a KusoProject. Dedupe so we don't
	// double-sweep the home ns when a project is unset.
	projects, err := s.Kube.ListKusoProjects(ctx, s.Namespace)
	if err != nil {
		return 0, err
	}
	seen := map[string]bool{s.Namespace: true}
	nss := []string{s.Namespace}
	// ttlDaysByProject feeds the open-PR extension below — re-stamp
	// with the same TTL the dispatcher would use, not a hardcoded one.
	ttlDaysByProject := make(map[string]int, len(projects))
	for _, p := range projects {
		if p.Spec.Previews != nil && p.Spec.Previews.TTLDays > 0 {
			ttlDaysByProject[p.Name] = p.Spec.Previews.TTLDays
		}
		ns := p.Spec.Namespace
		if ns == "" || seen[ns] {
			continue
		}
		seen[ns] = true
		nss = append(nss, ns)
	}

	now := time.Now().UTC()
	deleted := 0
	for _, ns := range nss {
		envs, err := s.Kube.ListKusoEnvironments(ctx, ns)
		if err != nil {
			if onErr != nil {
				onErr("ns:"+ns, err)
			}
			continue
		}
		for _, e := range envs {
			if e.Spec.Kind != "preview" || e.Spec.TTL == nil || e.Spec.TTL.ExpiresAt == "" {
				continue
			}
			exp, err := time.Parse(time.RFC3339, e.Spec.TTL.ExpiresAt)
			if err != nil || !exp.Before(now) {
				continue
			}
			proj := e.Spec.Project
			if proj == "" {
				proj = e.Labels[kube.LabelProject]
			}
			// PR-state gate: an expired preview whose PR is still OPEN is
			// not abandoned — extend its TTL instead of deleting. Only a
			// confirmed closed/merged/vanished PR falls through to the
			// delete. Check errors keep the env for this tick (the ticker
			// retries in 5 minutes); deleting an active PR's preview on a
			// transient GitHub error is strictly worse than a short leak.
			if s.PreviewPROpen != nil && proj != "" {
				if prNum, ok := previewPRNumberFromEnv(&e); ok {
					open, cerr := s.PreviewPROpen(ctx, proj, prNum)
					if cerr != nil {
						// Transient failures keep the env (retry next tick).
						// But a PERMANENTLY failing check — GitHub App
						// uninstalled, repo transferred — must not leak the
						// preview forever: past the grace cap the env has
						// been expired AND unanswerable for so long that an
						// active PR would have re-stamped the TTL by pushing.
						// Fall through to the delete at that point.
						if now.Sub(exp) < previewPRCheckGraceCap {
							if onErr != nil {
								onErr(e.Name, fmt.Errorf("pr-state check: %w", cerr))
							}
							continue
						}
						if onErr != nil {
							onErr(e.Name, fmt.Errorf("pr-state check failing %s past expiry — grace cap exceeded, deleting: %w",
								now.Sub(exp).Round(time.Hour), cerr))
						}
					} else if open {
						ttlDays := ttlDaysByProject[proj]
						if ttlDays <= 0 {
							ttlDays = 7
						}
						newExp := now.Add(time.Duration(ttlDays) * 24 * time.Hour).Format(time.RFC3339)
						if _, uerr := s.Kube.UpdateKusoEnvironmentWithRetry(ctx, ns, e.Name, func(live *kube.KusoEnvironment) error {
							if live.Spec.TTL == nil {
								live.Spec.TTL = &kube.KusoTTL{}
							}
							live.Spec.TTL.ExpiresAt = newExp
							return nil
						}); uerr != nil && onErr != nil {
							onErr(e.Name, fmt.Errorf("extend ttl: %w", uerr))
						}
						continue
					}
				}
			}
			// Route through the full DeleteEnvironment rather than
			// DeleteKusoEnvironment. The bare CR delete leaves the per-env
			// Secret, the PR's addon clones (StatefulSet + data PVC) and
			// the cert-manager TLS Secrets behind — nothing GCs those, so
			// every preview that lapses by TTL instead of a PR-close
			// webhook orphaned its storage forever. TTL expiry is the
			// HIGHER-volume path (a PR opened and abandoned never fires a
			// close event), so this was the main orphan source.
			// DeleteEnvironment is documented idempotent and resumable, so
			// it is safe to call here and safe to retry on the next tick.
			if proj == "" {
				// Can't resolve the project — fall back to the bare CR
				// delete so an unlabelled env still expires rather than
				// lingering past its TTL forever.
				if err := s.Kube.DeleteKusoEnvironment(ctx, ns, e.Name); err != nil {
					if onErr != nil {
						onErr(e.Name, err)
					}
					continue
				}
				deleted++
				continue
			}
			if err := s.DeleteEnvironment(ctx, proj, e.Name); err != nil && !apierrors.IsNotFound(err) {
				if onErr != nil {
					onErr(e.Name, err)
				}
				continue
			}
			// No describe cache to invalidate: Describe's list calls are
			// informer-served (see the removed describeCache note on the
			// Service struct), so the deleted env drops out of the next
			// Describe as soon as the informer observes the delete on its
			// watch stream. The previous empty if-block here was a dead
			// no-op left from the cached-Describe era.
			deleted++
		}
	}
	return deleted, nil
}

// previewPRNumberFromEnv extracts the PR number a preview env belongs to.
// Primary source is the env-group label (kuso.sislelabs.com/env =
// "preview-pr-N" — stamped by ensurePreviewEnv); fallback is the CR
// name's "-pr-N" suffix for hand-created / pre-label CRs. Returns
// ok=false when neither yields a number, in which case the sweep
// falls back to legacy delete-on-expiry.
func previewPRNumberFromEnv(e *kube.KusoEnvironment) (int, bool) {
	// A branch env has no PR, even when its slug reads "...-pr-12".
	if kube.IsBranchEnv(e) {
		return 0, false
	}
	if v, ok := strings.CutPrefix(e.Labels[kube.LabelEnv], "preview-pr-"); ok {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n, true
		}
	}
	if i := strings.LastIndex(e.Name, "-pr-"); i >= 0 {
		if n, err := strconv.Atoi(e.Name[i+len("-pr-"):]); err == nil && n > 0 {
			return n, true
		}
	}
	return 0, false
}

// DeleteEnvironment removes a preview env. Production envs cannot be
// deleted directly — service deletion handles those.
//
// We also wipe the per-env Secret (the helm-operator's finalizer tears
// down the helm release but leaves the underlying Secret CR), so
// repeated PR open/close cycles don't accumulate orphan
// <project>-<service>-<env>-secrets in the namespace.
//
// Resumable on partial failure: if a previous run deleted the env CR
// but errored before cleaning up addons/secrets, calling this again
// re-runs the orphan cleanup using label-based discovery instead of
// the (now-missing) env CR. The first thing every step does is
// idempotency-check; everything tolerates NotFound. Net effect: a
// caller can retry on any error without worrying about which phase
// failed.
func (s *Service) DeleteEnvironment(ctx context.Context, project, env string) error {
	return s.deleteEnvironment(ctx, project, env, false)
}

// deleteEnvironmentForce tears an env down INCLUDING a production env —
// used only by DeleteService, where deleting the whole service must also
// remove its production environment (the standalone DeleteEnvironment
// guard against deleting a lone production env doesn't apply). It performs
// the same secret / clone-PVC / volume-PVC / TLS reclaim.
func (s *Service) deleteEnvironmentForce(ctx context.Context, project, env string) error {
	return s.deleteEnvironment(ctx, project, env, true)
}

func (s *Service) deleteEnvironment(ctx context.Context, project, env string, force bool) error {
	return s.deleteEnvironmentWith(ctx, project, env, envDelete{force: force})
}

// envDelete tunes deleteEnvironmentWith. keepSecrets leaves the env's
// variable Secret, resourceVersion refuses an env that changed since
// (both for a rename).
type envDelete struct {
	force, keepSecrets bool
	resourceVersion    string
}

func (s *Service) deleteEnvironmentWith(ctx context.Context, project, env string, opts envDelete) error {
	force := opts.force
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return err
	}

	ctx, done, err := s.lockEnv(ctx, ns, env, "environment delete")
	if err != nil {
		return err
	}
	defer done()

	// Phase 1: resolve the env CR (if it still exists) so we can pull
	// the service FQN out of its spec. On a resumed delete the CR is
	// already gone — fall back to parsing the env name. Both paths feed
	// into the same downstream cleanup.
	var (
		serviceFQN    string
		envKind       string
		envScopeLabel string
	)
	// GetOwnedEnv, not GetEnvironment: GetEnvironment folds "owned by
	// another project" into ErrNotFound, and the not-found branch below
	// deletes by raw name. In the shared namespace that tore down another
	// project's env, PVCs and TLS Secrets, skipping the production guard.
	// It also sent a legacy env without spec.project down that branch.
	e, gerr := s.Kube.GetOwnedEnv(ctx, ns, project, "", env)
	switch {
	case errors.Is(gerr, kube.ErrNotOwned):
		return fmt.Errorf("%w: environment %s", ErrNotFound, env)
	case gerr == nil:
		// Protect the TRUE production env-GROUP only. spec.kind is chart
		// semantics and is "production" on staging clones too; guarding
		// on it would wrongly make a deletable staging clone undeletable.
		// Label-first, with a spec.kind FALLBACK for legacy/hand-created
		// production envs that predate the env label — dropping the
		// fallback would make a label-less prod env wrongly deletable
		// (mirrors the web isProductionGroup helper).
		grp := e.Labels[kube.LabelEnv]
		if grp == "" {
			grp = e.Spec.Kind
		}
		if grp == "production" && !force {
			return fmt.Errorf("%w: cannot delete production environment %s", ErrInvalid, env)
		}
		serviceFQN = e.Spec.Service
		envKind = e.Spec.Kind
		envScopeLabel = e.Labels[kube.LabelEnv]
	case apierrors.IsNotFound(gerr):
		// CR is gone. Two very different situations reach here:
		//
		//  1. A RESUMED delete — a prior run got past phase 2 but failed
		//     during cleanup, leaving orphaned addons/PVCs/Secrets behind.
		//     Proceeding is correct and is the whole reason this branch
		//     exists.
		//  2. A name that was never an env CR at all — most commonly an
		//     env GROUP name ("preview-pr-52", which spans one CR per
		//     service: gadgets-api-pr-52, gadgets-worker-pr-52, …). That
		//     belongs to DeleteEnvGroup.
		//
		// Case 2 used to fall through here and report SUCCESS while
		// deleting no env CR whatsoever — a false success on a destructive
		// command. Worse, it still ran the label-based addon cascade, so
		// `kuso project env delete gadgets preview-pr-52` tore down the
		// per-PR DATABASE (matched by the preview-pr label) while leaving
		// all four env CRs running, then printed "deleted" (2026-09-03).
		//
		// Tell them apart by asking whether this name is an env GROUP: a
		// group has one env CR PER SERVICE, all carrying the group's name
		// in the env label. If a LIVE list finds any, the caller wants
		// DeleteEnvGroup and this function would delete none of them while
		// still cascading the addons — so refuse and say where to go.
		//
		// Name-shape heuristics are NOT enough here and were tried first:
		// inferServiceFQNFromEnv("preview-pr-52") returns "preview" (a
		// plausible-looking but nonexistent service), while a genuine
		// resumed delete of "gadgets-api-staging" returns "" because the
		// scope isn't a recognised suffix. Both directions are wrong. The
		// label list is the only authority.
		groupSel := kube.LabelSelector(map[string]string{
			kube.LabelProject: project,
			kube.LabelEnv:     env,
		})
		grp, lerr := s.Kube.Dynamic.Resource(kube.GVREnvironments).Namespace(ns).
			List(ctx, metav1.ListOptions{LabelSelector: groupSel})
		if lerr != nil {
			// Can't rule out a group, and the cascade below is destructive.
			return fmt.Errorf("probe env group %q: %w", env, lerr)
		}
		if len(grp.Items) > 0 {
			names := make([]string, 0, len(grp.Items))
			for i := range grp.Items {
				names = append(names, grp.Items[i].GetName())
			}
			return fmt.Errorf("%w: %q is an env GROUP spanning %d environments (%s) — delete it as a group, not as a single environment",
				ErrInvalid, env, len(names), strings.Join(names, ", "))
		}
		// Every env CR this project can own is named "<project>-…"; any
		// other name can only be another project's leftovers.
		if !strings.HasPrefix(env, project+"-") {
			return fmt.Errorf("%w: environment %s", ErrNotFound, env)
		}
		serviceFQN = inferServiceFQNFromEnv(env)
		scope, svcFQN, serr := s.leftoverScope(ctx, ns, project, env)
		if serr != nil {
			return serr
		}
		if scope != "" {
			envScopeLabel, serviceFQN = scope, svcFQN
		}
	default:
		return gerr
	}

	// Phase 2: delete the env CR itself. Idempotent — NotFound is OK
	// because either we just observed it missing above, or it was
	// raced away by another caller.
	del := metav1.DeleteOptions{}
	if opts.resourceVersion != "" {
		del.Preconditions = &metav1.Preconditions{ResourceVersion: &opts.resourceVersion}
	}
	if err := s.Kube.Dynamic.Resource(kube.GVREnvironments).Namespace(ns).Delete(ctx, env, del); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete env: %w", err)
	}
	if s.PreviewRemoved != nil && strings.HasPrefix(envScopeLabel, "preview-") {
		if err := s.PreviewRemoved(ctx, project, envScopeLabel, []string{strings.TrimPrefix(serviceFQN, project+"-")}); err != nil {
			slog.Warn("env delete: could not close the preview's problems", "project", project, "env", env, "err", err)
		}
	}

	// Cleanup-failure collection. The env CR is already gone by phase 3,
	// so a swallowed failure below is a FALSE SUCCESS that orphans a
	// PVC/Secret/addon invisibly — the exact class behind the v0.21.6
	// preview-PVC leak. Contract: NotFound stays ignored (deletes are
	// idempotent/resumable), any other failure is logged with enough
	// context to find the orphan AND collected; the cascade keeps going
	// past it, and the join is returned at the end.
	var cleanupErrs []error
	cleanupFail := func(kind, name string, err error) {
		slog.Warn("env delete: cleanup step failed; resource may be orphaned",
			"project", project, "env", env, "ns", ns, "kind", kind, "name", name, "err", err)
		cleanupErrs = append(cleanupErrs, fmt.Errorf("%s %s/%s: %w", kind, ns, name, err))
	}

	// Phase 3: tear down preview-DB clones tied to this PR. Label-based
	// discovery doesn't require the env CR to exist any more. Without
	// this, 100 PRs/day × occasional missed close-webhook = compounding
	// orphan StatefulSets + PVCs forever. Per-addon failures don't abort
	// the cascade, but they are collected — see cleanupFail above.
	// DESTRUCTIVE-CASCADE ENUMERATION — both branches issue a LIVE LIST
	// (raw dynamic client), never the informer cache: an addon created
	// seconds before the delete may not have reached the cache yet, and a
	// cold/degraded informer returns empty-but-ok — either silently skips
	// the reclaim and orphans a StatefulSet+PVC+live credentials (the
	// v0.21.6/v0.21.7 leak class). Cached helpers stay on READ paths only.
	var deletedCloneAddons []string
	var cloneSel map[string]string
	var cloneScope string
	if pr := previewPRNumberOf(e, env, serviceFQN); pr != "" {
		cloneScope = "preview-pr-" + pr
		cloneSel = map[string]string{
			kube.LabelProject:               project,
			"kuso.sislelabs.com/preview-pr": pr,
		}
	} else if scope := cmp.Or(envScopeLabel, envScopeForDelete(e, env, project, serviceFQN)); scope != "" && scope != "production" {
		// Named env (staging/qa/...): its OWN DB/redis/s3 carry the canonical
		// env label. Never "production": an addon labelled env=production is
		// the project's own data, not a clone, and must survive a service
		// delete.
		cloneScope = scope
		cloneSel = map[string]string{
			kube.LabelProject: project,
			kube.LabelEnv:     scope,
		}
	}
	if cloneSel != nil {
		// Clones belong to the env SCOPE, not to this one service: every
		// service's staging (or PR-N) env mounts the same <project>-db-staging.
		// Reclaim them only when no other live env still sits in the scope.
		// If that can't be established, keep them — a leak is recoverable,
		// a dropped DB is not.
		users, uerr := s.liveEnvsInScope(ctx, ns, project, cloneScope, env)
		selector := kube.LabelSelector(cloneSel)
		switch {
		case uerr != nil:
			cleanupFail("KusoEnvironmentList", cloneScope, uerr)
		case len(users) > 0:
			slog.Info("env delete: keeping env-scoped addons still used by sibling envs",
				"project", project, "env", env, "scope", cloneScope, "users", strings.Join(users, ","))
		default:
			if addonList, lerr := s.Kube.Dynamic.Resource(kube.GVRAddons).Namespace(ns).List(ctx, metav1.ListOptions{
				LabelSelector: selector,
			}); lerr != nil {
				cleanupFail("KusoAddonList", selector, lerr)
			} else {
				for i := range addonList.Items {
					name := addonList.Items[i].GetName()
					inst, _, _ := unstructured.NestedString(addonList.Items[i].Object, "spec", "useInstanceAddon")
					cerr := s.cleanupInstanceClone(ctx, project, name, addonList.Items[i].GetLabels(), inst)
					if cerr != nil {
						cleanupFail("InstanceAddon", name, cerr)
					}
					if derr := s.Kube.DeleteKusoAddon(ctx, ns, name); derr != nil && !apierrors.IsNotFound(derr) {
						cleanupFail("KusoAddon", name, derr)
					} else if cerr == nil {
						// A database left on the shared server keeps the conn
						// Secret that leads to it.
						deletedCloneAddons = append(deletedCloneAddons, name)
					}
				}
			}
		}
	}

	// Purge the clone addons' retained data PVCs. The addon helm chart
	// stamps `helm.sh/resource-policy: keep` on the data PVC to protect
	// the PROJECT's production data on delete — but an env-scoped clone
	// (staging/qa's own throwaway DB, or a preview's per-PR DB) is meant
	// to be removed with the env. Worse, leaving the PVC behind while the
	// conn Secret is NOT retained means a same-named env recreate reuses
	// the old pgdata (old password baked into initdb) against a freshly-
	// generated conn password → SASL auth crashloop.
	//
	// This applies to previews as much as to named envs: preview clone
	// names are deterministic (`<base>-pr-<N>`), so a retained PVC from
	// PR #42 is mounted verbatim by the NEXT PR #42 in the same repo —
	// one PR's database silently readable by another. This reclaim used
	// to live inside the named-env branch only, which is exactly how
	// gadgets accumulated 11 orphaned pr-* volumes still holding data.
	// Best-effort: a still-mounted PVC stamps a deletionTimestamp and
	// GCs once the StatefulSet unmounts.
	if s.Kube.Clientset != nil {
		s.awaitAddonsGone(ctx, ns, deletedCloneAddons, 5*time.Second)
		for _, addonFQN := range deletedCloneAddons {
			for _, rerr := range s.reclaimCloneAddonData(ctx, ns, addonFQN) {
				slog.Warn("env delete: clone addon reclaim failed; resource may be orphaned",
					"project", project, "env", env, "ns", ns, "addon", addonFQN, "err", rerr)
				cleanupErrs = append(cleanupErrs, rerr)
			}
		}

		// Reclaim the env's SERVICE volume PVCs (spec.volumes). They carry
		// helm.sh/resource-policy=keep so that REMOVING a volume from
		// spec.volumes doesn't nuke its data — but a full env DELETE should
		// reclaim them, else a same-named env recreate in the shared
		// namespace silently inherits the dead env's files (HIGH-6c). They
		// carry app.kubernetes.io/instance=<envFQN> + the volume marker
		// label; select on both so we never touch another env's disks.
		envFQN := env
		if e != nil {
			envFQN = e.Name
		}
		volPVCs, lerr := s.Kube.Clientset.CoreV1().PersistentVolumeClaims(ns).List(ctx, metav1.ListOptions{
			LabelSelector: "app.kubernetes.io/instance=" + envFQN + ",kuso.sislelabs.com/volume," + kube.LabelProject + "=" + project,
		})
		if lerr != nil {
			cleanupFail("PersistentVolumeClaimList", "app.kubernetes.io/instance="+envFQN, lerr)
		} else {
			for i := range volPVCs.Items {
				if derr := s.Kube.Clientset.CoreV1().PersistentVolumeClaims(ns).Delete(ctx, volPVCs.Items[i].Name, metav1.DeleteOptions{}); derr != nil && !apierrors.IsNotFound(derr) {
					cleanupFail("PersistentVolumeClaim", volPVCs.Items[i].Name, derr)
				}
			}
		}
	}

	// Phase 4: wipe per-env Secret. Tolerant of NotFound; the secrets
	// service handles re-entry on its own. Suppressing the error here
	// is the existing behaviour and intentional — leaving an orphan
	// Secret is preferable to surfacing an error the operator can do
	// nothing about.
	listedOwn := false
	if e != nil {
		_, listedOwn = e.Annotations[kube.AnnManagedSecrets]
	}
	if listedOwn && !opts.keepSecrets && s.Kube.Clientset != nil {
		for _, name := range kube.EnvOwnSecrets(project, e) {
			if derr := s.Kube.DeleteOwnedSecret(ctx, ns, project, name); derr != nil {
				cleanupFail("Secret", name, derr)
			}
		}
	}
	if s.SecretsCleanupForEnv != nil && serviceFQN != "" && !opts.keepSecrets && !listedOwn {
		svcShort := strings.TrimPrefix(serviceFQN, project+"-")
		if svcShort == "" {
			svcShort = serviceFQN
		}
		envShort := strings.TrimPrefix(env, serviceFQN+"-")
		if envShort == env {
			envShort = env
		}
		// An env-group clone (<p>-<svc>-<group>-production) mounts the
		// secret scoped by its env label, not by its name suffix.
		if envShort == "production" && envScopeLabel != "" && envScopeLabel != "production" {
			envShort = envScopeLabel
		}
		if cerr := s.SecretsCleanupForEnv(ctx, project, svcShort, envShort); cerr != nil {
			// Deliberately tolerated (not collected): per the contract above,
			// an orphan per-env Secret is preferable to failing the delete —
			// but it must at least be visible in the logs.
			slog.Warn("env delete: per-env secret cleanup failed (tolerated)",
				"project", project, "env", env, "service", svcShort, "err", cerr)
		}
	}
	// The env's own ingress password. Its owner reference covers deletes
	// that bypass this cascade.
	auth, aerr := s.ownIngressAuthSecret(ctx, ns, project, env)
	if aerr == nil {
		aerr = s.deleteIngressAuthSecret(ctx, auth)
	}
	if aerr != nil {
		cleanupFail("Secret", kube.IngressAuthSecretName(env), aerr)
	}
	// Phase 5: delete the cert-manager TLS Secrets for this env. The
	// kusoenvironment Ingress only carries the cert-manager.io/cluster-issuer
	// annotation — cert-manager (not helm) creates the backing Certificate
	// CRs and the "<env>-tls" / "<env>-tls-extra-<host>" Secrets. They are
	// NOT part of the helm release, so the uninstall does not remove them and
	// (since the populated Secret has no ownerReference) nothing GCs them
	// either. Left unchecked, every env — especially every PR preview — leaks
	// a TLS Secret forever. cert-manager removes its Certificate CR on Ingress
	// teardown but leaves the Secret behind; we reclaim it here.
	if s.Kube.Clientset != nil {
		s.deleteEnvTLSSecrets(ctx, ns, env, cleanupFail)
	}

	// envKind is referenced for the production-env guard above; keep
	// the variable live so future cleanup phases that need to vary by
	// kind don't have to re-fetch.
	_ = envKind
	// Surface collected cleanup failures. The env CR itself is gone (the
	// delete is resumable — re-running takes the CR-already-gone path and
	// re-attempts this cleanup), so the error is "deleted with orphans",
	// not "delete failed".
	if len(cleanupErrs) > 0 {
		return fmt.Errorf("%w: env %s deleted, but cleanup left orphans: %w", errEnvCleanupOrphans, env, errors.Join(cleanupErrs...))
	}
	return nil
}

// errEnvCleanupOrphans marks a delete whose env CR is gone but whose
// cleanup left something behind, so a group delete can carry on with the
// remaining envs and report the orphans at the end.
var errEnvCleanupOrphans = errors.New("env cleanup left orphans")

// reclaimCloneAddonData removes what an env-scoped clone addon leaves
// after its CR is deleted: the data PVCs and the <addon>-conn Secret.
// The chart marks both helm.sh/resource-policy=keep so a PROJECT addon's
// data and password survive a delete; a clone is meant to go with its
// env. Leaving the PVC lets a same-named env recreate mount the old data;
// leaving the Secret keeps live credentials for a database that no
// longer exists. Only ever call this for env-scoped clones.
func (s *Service) reclaimCloneAddonData(ctx context.Context, ns, addonFQN string) []error {
	if s.Kube.Clientset == nil {
		return nil
	}
	var errs []error
	byInstance := metav1.ListOptions{LabelSelector: "app.kubernetes.io/instance=" + addonFQN}
	pvcs, lerr := s.Kube.Clientset.CoreV1().PersistentVolumeClaims(ns).List(ctx, byInstance)
	if lerr != nil {
		errs = append(errs, fmt.Errorf("list PVCs of %s/%s: %w", ns, addonFQN, lerr))
	} else {
		for i := range pvcs.Items {
			if derr := s.Kube.Clientset.CoreV1().PersistentVolumeClaims(ns).Delete(ctx, pvcs.Items[i].Name, metav1.DeleteOptions{}); derr != nil && !apierrors.IsNotFound(derr) {
				errs = append(errs, fmt.Errorf("delete PVC %s/%s: %w", ns, pvcs.Items[i].Name, derr))
			}
		}
	}
	// Kept Secrets beyond -conn (s3's -root and -readonly) carry only the
	// instance label. The backup key stays: the clone's dumps outlive it in
	// the bucket (until retention or an orphan purge) and are unreadable
	// without it.
	secs, lerr := s.Kube.Clientset.CoreV1().Secrets(ns).List(ctx, metav1.ListOptions{
		LabelSelector: byInstance.LabelSelector + "," + backup.KeyRoleLabel + "!=" + backup.KeyRoleValue,
	})
	if lerr != nil {
		errs = append(errs, fmt.Errorf("list Secrets of %s/%s: %w", ns, addonFQN, lerr))
	} else {
		for i := range secs.Items {
			if derr := s.Kube.Clientset.CoreV1().Secrets(ns).Delete(ctx, secs.Items[i].Name, metav1.DeleteOptions{}); derr != nil && !apierrors.IsNotFound(derr) {
				errs = append(errs, fmt.Errorf("delete Secret %s/%s: %w", ns, secs.Items[i].Name, derr))
			}
		}
	}
	conn := addonFQN + "-conn"
	if derr := s.Kube.Clientset.CoreV1().Secrets(ns).Delete(ctx, conn, metav1.DeleteOptions{}); derr != nil && !apierrors.IsNotFound(derr) {
		errs = append(errs, fmt.Errorf("delete Secret %s/%s: %w", ns, conn, derr))
	}
	return errs
}

// envScopeClones lists the addons made for the named env, from the apiserver.
func (s *Service) envScopeClones(ctx context.Context, ns, project, scope string) ([]unstructured.Unstructured, error) {
	list, err := s.Kube.Dynamic.Resource(kube.GVRAddons).Namespace(ns).List(ctx, metav1.ListOptions{
		LabelSelector: kube.LabelSelector(map[string]string{kube.LabelProject: project, kube.LabelEnv: scope}),
	})
	if err != nil {
		return nil, err
	}
	return list.Items, nil
}

// awaitAddonsGone waits, at most d, for the operator to finish uninstalling
// deleted addons. Until then an install or upgrade under way can still make
// the disk and the Secrets that outlive the release.
func (s *Service) awaitAddonsGone(ctx context.Context, ns string, names []string, d time.Duration) {
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	for _, name := range names {
		poll(ctx, func() bool {
			_, err := s.Kube.Dynamic.Resource(kube.GVRAddons).Namespace(ns).Get(ctx, name, metav1.GetOptions{})
			return apierrors.IsNotFound(err)
		})
	}
}

// undoClaimWait is how long undoEnvClones waits for the operator to pick up an
// addon it is about to delete.
var undoClaimWait = 8 * time.Second

// undoEnvClones removes the addons a failed AddEnvironment made for an env
// that had none before. They stay when an environment sits in the scope after
// all: another service got the same env meanwhile, or the create went through
// and only its answer was lost.
func (s *Service) undoEnvClones(ctx context.Context, ns, project, scope string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 25*time.Second)
	defer cancel()
	log := slog.With("project", project, "env", scope)
	clones, err := s.envScopeClones(ctx, ns, project, scope)
	if err != nil {
		log.Warn("create env: could not undo the env's addons", "err", err)
		return
	}
	// Deleted before the operator put its finalizer on, an addon is gone at
	// once and installed all the same, with nothing left to uninstall it.
	claimed, stop := context.WithTimeout(ctx, undoClaimWait)
	defer stop()
	for i := range clones {
		poll(claimed, func() bool {
			a, err := s.Kube.Dynamic.Resource(kube.GVRAddons).Namespace(ns).Get(claimed, clones[i].GetName(), metav1.GetOptions{})
			return apierrors.IsNotFound(err) || err == nil && len(a.GetFinalizers()) > 0
		})
	}
	var deleted []string
	for i := range clones {
		// Asked for each one, after the wait: a sibling service's env may have
		// come into the scope meanwhile, and it uses the same addons.
		users, err := s.liveEnvsInScope(ctx, ns, project, scope, "")
		if err != nil {
			log.Warn("create env: could not undo the env's addons", "err", err)
			break
		}
		if len(users) > 0 {
			break
		}
		name := clones[i].GetName()
		instance, _, _ := unstructured.NestedString(clones[i].Object, "spec", "useInstanceAddon")
		err = s.cleanupInstanceClone(ctx, project, name, clones[i].GetLabels(), instance)
		if derr := s.Kube.DeleteKusoAddon(ctx, ns, name); derr != nil && !apierrors.IsNotFound(derr) {
			err = errors.Join(err, derr)
		}
		if err != nil {
			log.Warn("create env: an addon of the env stays behind", "addon", name, "err", err)
			continue
		}
		deleted = append(deleted, name)
	}
	s.awaitAddonsGone(ctx, ns, deleted, 12*time.Second)
	for _, name := range deleted {
		if err := errors.Join(s.reclaimCloneAddonData(ctx, ns, name)...); err != nil {
			log.Warn("create env: data of an addon of the env stays behind", "addon", name, "err", err)
		}
	}
}

// inferServiceFQNFromEnv reconstructs the service FQN when the env CR
// is already gone. Convention: env names are "<service-fqn>-<suffix>"
// where suffix is either "production" or "pr-<N>". Strip the suffix
// to get the FQN. Returns "" if neither suffix matches — in that case
// downstream label-based cleanup is a no-op (no preview-pr label to
// match) and the per-env Secret cleanup skips.
func inferServiceFQNFromEnv(env string) string {
	if i := strings.LastIndex(env, "-pr-"); i > 0 {
		return env[:i]
	}
	if strings.HasSuffix(env, "-production") {
		return strings.TrimSuffix(env, "-production")
	}
	return ""
}

// leftoverScope finds the named environment and the service of an env CR that
// is gone, from the addons a failed delete left behind.
func (s *Service) leftoverScope(ctx context.Context, ns, project, env string) (scope, serviceFQN string, err error) {
	left, err := s.Kube.ListKusoAddonsLive(ctx, ns, map[string]string{kube.LabelProject: project})
	if err != nil {
		return "", "", fmt.Errorf("list addons: %w", err)
	}
	for i := range left {
		l := left[i].Labels[kube.LabelEnv]
		if len(l) <= len(scope) || l == "production" || strings.HasPrefix(l, "preview-") {
			continue
		}
		if svc, ok := strings.CutSuffix(env, "-"+l); ok && strings.HasPrefix(svc, project+"-") {
			scope, serviceFQN = l, svc
		} else if svc, ok := strings.CutSuffix(env, "-"+l+"-production"); ok && strings.HasPrefix(svc, project+"-") {
			// The group's copy of the service, <svc>-<group>.
			scope, serviceFQN = l, svc+"-"+l
		}
	}
	return scope, serviceFQN, nil
}

// EnvScopeAddons are the addons deleting env would reclaim: the ones made for
// its named environment (staging's own database), when no other environment
// outside the recycle bin sits in it. Previews and production have none.
func (s *Service) EnvScopeAddons(ctx context.Context, project, env string) ([]kube.KusoAddon, error) {
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return nil, err
	}
	e, err := s.Kube.GetOwnedEnv(ctx, ns, project, "", env)
	if err != nil {
		return nil, err
	}
	scope := envScopeForDelete(e, env, project, e.Spec.Service)
	if scope == "" || scope == "production" || previewPRNumberOf(e, env, e.Spec.Service) != "" {
		return nil, nil
	}
	users, err := s.liveEnvsInScope(ctx, ns, project, scope, env)
	if err != nil {
		return nil, err
	}
	for _, name := range users {
		other, err := s.Kube.GetKusoEnvironment(ctx, ns, name)
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !kube.InBin(other.Annotations) {
			return nil, nil
		}
	}
	return s.Kube.ListKusoAddonsLive(ctx, ns, map[string]string{kube.LabelProject: project, kube.LabelEnv: scope})
}

// envScopeForDelete returns the env's kuso.sislelabs.com/env scope value (the env
// short name, e.g. "staging") used to find its per-env addon clones on delete.
// Prefers the CR's own env label when present; otherwise derives it from the env
// CR name ("<service-fqn>-<scope>"). Returns "" when it can't be determined (the
// addon sweep is then skipped — orphan-tolerant, like the rest of the cleanup).
func envScopeForDelete(e *kube.KusoEnvironment, env, project, serviceFQN string) string {
	if e != nil {
		if scope := e.Labels[kube.LabelEnv]; scope != "" {
			return scope
		}
	}
	if serviceFQN != "" {
		suffix := strings.TrimPrefix(env, serviceFQN+"-")
		if suffix != env && suffix != "production" {
			return suffix
		}
	}
	return ""
}

// previewPRNumberOf is the PR number of the env being deleted: from the
// pre-read CR's env label when it still exists, else from its name.
func previewPRNumberOf(e *kube.KusoEnvironment, env, serviceFQN string) string {
	if e != nil {
		if g := e.Labels[kube.LabelEnv]; g != "" {
			pr, _ := strings.CutPrefix(g, "preview-pr-")
			if pr == g {
				return ""
			}
			return pr
		}
	}
	return previewPRNumber(env, serviceFQN)
}

// previewPRNumber extracts the PR number from a preview env CR name.
// Convention: env name = "<service-fqn>-pr-<N>". Returns "" when
// the env isn't a preview (production envs end in "-production").
func previewPRNumber(env, serviceFQN string) string {
	suffix := strings.TrimPrefix(env, serviceFQN+"-")
	if suffix == env {
		// no service prefix on the env name; can't tell.
		return ""
	}
	if !strings.HasPrefix(suffix, "pr-") {
		return ""
	}
	return strings.TrimPrefix(suffix, "pr-")
}

// liveEnvsInScope returns the other env CRs in project that sit in the env
// scope (staging, preview-pr-N), read with a LIVE list. self and envs
// already terminating don't count. Envs without the env label (legacy) are
// matched by their name-derived scope so they still count as users.
func (s *Service) liveEnvsInScope(ctx context.Context, ns, project, scope, self string) ([]string, error) {
	// Every env created with the label is in the first list; the second looks
	// for the ones that have none.
	list, err := s.Kube.Dynamic.Resource(kube.GVREnvironments).Namespace(ns).List(ctx, metav1.ListOptions{
		LabelSelector: kube.LabelSelector(map[string]string{kube.LabelProject: project, kube.LabelEnv: scope}),
	})
	if err != nil {
		return nil, err
	}
	in := make([]*unstructured.Unstructured, 0, len(list.Items))
	for i := range list.Items {
		in = append(in, &list.Items[i])
	}
	if err := s.Kube.EachCR(ctx, kube.GVREnvironments, ns, func(u *unstructured.Unstructured) {
		if l := u.GetLabels(); l[kube.LabelProject] == project && l[kube.LabelEnv] == "" {
			in = append(in, u)
		}
	}); err != nil {
		return nil, err
	}
	var users []string
	for _, it := range in {
		if it.GetName() == self || it.GetDeletionTimestamp() != nil {
			continue
		}
		got := it.GetLabels()[kube.LabelEnv]
		if got == "" {
			svc, _, _ := unstructured.NestedString(it.Object, "spec", "service")
			if pr := previewPRNumber(it.GetName(), svc); pr != "" {
				got = "preview-pr-" + pr
			} else {
				got = envScopeForDelete(nil, it.GetName(), project, svc)
			}
		}
		if got == scope {
			users = append(users, it.GetName())
		}
	}
	return users, nil
}

// isEnvClone reports whether addon labels mark it as a per-env or per-PR
// clone rather than the project's own addon (which includes env=production).
func isEnvClone(labels map[string]string) bool {
	if labels["kuso.sislelabs.com/preview-pr"] != "" {
		return true
	}
	env := labels[kube.LabelEnv]
	return env != "" && env != "production"
}

// cleanupInstanceClone drops an instance-pg clone's database, role and conn
// Secret on the shared server. Deleting the CR alone reclaims none of them.
// Must run while the CR still exists: CleanupInstanceAddon reads its
// spec.useInstanceAddon. A project's own addon is never dropped here.
func (s *Service) cleanupInstanceClone(ctx context.Context, project, name string, labels map[string]string, instance string) error {
	if s.CleanupInstanceAddon == nil || instance == "" || !isEnvClone(labels) {
		return nil
	}
	short := strings.TrimPrefix(name, project+"-")
	if short == "" {
		short = name
	}
	return s.CleanupInstanceAddon(ctx, project, short)
}
