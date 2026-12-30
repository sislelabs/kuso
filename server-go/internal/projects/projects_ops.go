package projects

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"kuso/server/internal/addons"
	"kuso/server/internal/backup"
	"kuso/server/internal/builds"
	"kuso/server/internal/kube"
	"kuso/server/internal/rollout"
)

// List returns every KusoProject in the configured namespace, except the
// ones in the recycle bin.
func (s *Service) List(ctx context.Context) ([]kube.KusoProject, error) {
	out, err := s.Kube.ListKusoProjects(ctx, s.Namespace)
	return slices.DeleteFunc(out, func(p kube.KusoProject) bool { return kube.InBin(p.Annotations) }), err
}

// Get returns a single project by name, or ErrNotFound.
func (s *Service) Get(ctx context.Context, name string) (*kube.KusoProject, error) {
	p, err := s.Kube.GetKusoProject(ctx, s.Namespace, name)
	if apierrors.IsNotFound(err) {
		return nil, ErrNotFound
	}
	return p, err
}

// Describe returns the project + all its services + envs (preview-cleanup
// hook surface). Phase 3 ships project + services + envs only; addons
// land in Phase 5+.
type DescribeResponse struct {
	Project      *kube.KusoProject      `json:"project"`
	Services     []kube.KusoService     `json:"services"`
	Environments []kube.KusoEnvironment `json:"environments"`
}

// Describe rolls up project + services + envs filtered by label.
//
// Hot path: the projects index page calls this once per card every 15s.
// One scalability behaviour matters here: services are fetched once
// per call and threaded through the env populate loop so
// populateLiveStatus does NOT re-Get the service CR per env
// (was N×E kube calls; now N).
//
// The previous version also kept a 5s describeCache, but the three
// list calls below all go through the cached list[T] helper in
// kube/crds.go (informer-served), so the cache only saved every 3rd
// poll worth of slice-filter cost — not worth the explicit
// invalidateDescribe() contract at ~10 call sites that has to be
// kept in sync as new mutators land.
func (s *Service) Describe(ctx context.Context, name string) (*DescribeResponse, error) {
	p, err := s.getForRead(ctx, name)
	if err != nil {
		return nil, err
	}
	return s.DescribeProject(ctx, p)
}

// getForRead is Get served from the informer when it holds the project.
// Describe is polled per open canvas and per dashboard card, and the
// live GET it paid was the only apiserver call left on that path. A
// cache miss (cold informer, or a project created a moment ago) still
// goes live. Not for read-modify-write paths: those keep Get.
func (s *Service) getForRead(ctx context.Context, name string) (*kube.KusoProject, error) {
	if s.Kube != nil {
		if p, ok := s.Kube.Cache.GetKusoProject(s.Namespace, name); ok {
			return p, nil
		}
	}
	return s.Get(ctx, name)
}

// DescribeProject is Describe for a project the caller already holds
// (the dashboard summary lists them first), skipping the project read.
func (s *Service) DescribeProject(ctx context.Context, p *kube.KusoProject) (*DescribeResponse, error) {
	name := p.Name
	services, err := s.listServicesForProject(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("list services: %w", err)
	}
	// Index services by their canonical FQN (`<project>-<service>`) so
	// populateLiveStatus can look up the autoscale ceiling without a
	// fresh kube round-trip per env.
	svcByName := make(map[string]*kube.KusoService, len(services))
	for i := range services {
		svcByName[services[i].Name] = &services[i]
	}
	envs, err := s.listEnvsForProjectWithServices(ctx, name, svcByName)
	if err != nil {
		return nil, fmt.Errorf("list envs: %w", err)
	}
	return &DescribeResponse{Project: p, Services: services, Environments: envs}, nil
}

// reservedRouteNames are web-route path segments the SPA owns. The
// static export ships literal routes like /projects/new, and the
// dynamic-param parser (web/src/lib/dynamic-params.ts) unconditionally
// skips the segments listed in its STATIC_SEGMENTS set when extracting
// [project]/[service] values from the pathname. A project or service
// with one of these names would therefore create a resource whose page
// is unreachable (or renders the wrong thing), so we refuse the names
// at creation time. Keep in lockstep with STATIC_SEGMENTS + the static
// route table under web/src/app/(app)/.
var reservedRouteNames = map[string]bool{
	"new":      true,
	"projects": true,
	"services": true,
	"addons":   true,
	"envs":     true,
	"logs":     true,
	"settings": true,
	"invite":   true,
}

// reservedAPIProjectNames are the static segments the API mounts beside
// /api/projects/{project}. chi resolves a static segment before a parameter,
// so a project of that name has its own route shadowed.
// TestStaticRouteSegmentsAreReservedNames fails when the router has one that
// isn't listed here.
var reservedAPIProjectNames = map[string]bool{
	"summary": true,
	"pulse":   true,
	"import":  true,
}

// rfc1123Label is the constraint kube enforces on a resource name (a
// project name becomes the CR name and a namespace). Validating it at the
// domain boundary turns an apiserver 422 (which our handlers map to a bare
// 500) into an actionable ErrInvalid -> 400. Project names also prefix
// addon CR names ("<project>-<addon>"), so we cap length with headroom.
var rfc1123Label = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

// CheckReservedProjectName refuses the names kuso keeps for itself.
func CheckReservedProjectName(name string) error {
	if reservedRouteNames[name] {
		return fmt.Errorf("%w: %q is reserved — it collides with a web route segment (new, projects, services, addons, envs, logs, settings, invite)", ErrInvalid, name)
	}
	if reservedAPIProjectNames[name] {
		return fmt.Errorf("%w: %q is reserved: kuso's API uses it as a path under /api/projects", ErrInvalid, name)
	}
	// The "kuso-" prefix is reserved for kuso-internal resources (the
	// cluster-PG addon uses the synthetic project "kuso-instance"). Reject
	// it so a user project can never produce an addon CR ("<project>-<addon>")
	// that collides with an internal one, and so the prefix stays available
	// for future internal use.
	if name == "kuso" || strings.HasPrefix(name, "kuso-") {
		return fmt.Errorf("%w: \"kuso\" and project names starting with \"kuso-\" are reserved for kuso-internal resources", ErrInvalid)
	}
	return nil
}

// minServiceNameRoom is the service name length every new project leaves
// room for. Projects made before the cap may be up to 40 characters.
const minServiceNameRoom = 10

const maxProjectName = kube.MaxReleaseNameLen - len(longestEnvSuffix) - 1 - minServiceNameRoom

// validateProjectName rejects names kube would reject, before the CR/namespace
// write. Returns ErrInvalid so the HTTP layer maps it to 400.
func validateProjectName(name string) error {
	if len(name) > maxProjectName {
		return fmt.Errorf("%w: name is %d characters, the most is %d: an environment is named <project>-<service>-production and that has to fit in %d", ErrInvalid, len(name), maxProjectName, kube.MaxReleaseNameLen)
	}
	if !rfc1123Label.MatchString(name) {
		return fmt.Errorf("%w: name must be lowercase alphanumeric or '-', and start/end alphanumeric (RFC 1123)", ErrInvalid)
	}
	// Service names derived from the project (<project>-<svc>) must be
	// DNS-1035 labels, which can't start with a digit.
	if name[0] >= '0' && name[0] <= '9' {
		return fmt.Errorf("%w: name must start with a letter", ErrInvalid)
	}
	return nil
}

// derivedProjectNamespace returns the per-project execution namespace a
// project gets when the caller doesn't pin one explicitly (HIGH-7).
// "kuso-<name>" — the "kuso-" prefix is reserved (user project names
// can't start with it), so this never collides with a user namespace,
// and project names are ≤40 chars (31 for new ones) so the result is a valid ≤63-char
// RFC 1123 namespace label.
func derivedProjectNamespace(name string) string {
	return "kuso-" + name
}

// DefaultNamespace is derivedProjectNamespace for an import that renames.
func DefaultNamespace(name string) string { return derivedProjectNamespace(name) }

// Create validates input, refuses duplicates, and persists a new project.
//
// As of v0.3.5 a project is just a container — defaultRepo is no longer
// required. Each service brings its own repo. Old "create with repo"
// callers still work (the field round-trips), but the bare-name path
// is now valid for the new wizard.
func (s *Service) Create(ctx context.Context, req CreateProjectRequest) (*kube.KusoProject, error) {
	if req.Name == "" {
		return nil, fmt.Errorf("%w: name is required", ErrInvalid)
	}
	if err := validateProjectName(req.Name); err != nil {
		return nil, err
	}
	if err := CheckReservedProjectName(req.Name); err != nil {
		return nil, err
	}
	req.BaseDomain = strings.TrimSpace(req.BaseDomain)
	if req.BaseDomain != "" && !isPublicFQDN(req.BaseDomain) {
		return nil, fmt.Errorf("%w: baseDomain %q is not a public FQDN — needs at least one dot and a real TLD (e.g. example.com), Let's Encrypt can't issue certs for it otherwise", ErrInvalid, req.BaseDomain)
	}
	if err := validateBaseDomain(req.Name, req.BaseDomain); err != nil {
		return nil, err
	}

	if existing, err := s.Kube.GetKusoProject(ctx, s.Namespace, req.Name); err == nil && existing != nil {
		return nil, fmt.Errorf("%w: project %q already exists", ErrConflict, req.Name)
	} else if err != nil && !apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("preflight: %w", err)
	}
	// The project CR's own helm release lives in the home namespace, next to
	// the services, envs, addons and crons of projects without a namespace
	// of their own. Sharing a name with one would leave this project without
	// its NetworkPolicies.
	if err := s.checkReleaseNameFree(ctx, s.Namespace, req.Name); errors.Is(err, ErrConflict) {
		return nil, fmt.Errorf("%w: project name %q is taken by a service, environment, addon or cron of another project", ErrConflict, req.Name)
	} else if err != nil {
		return nil, fmt.Errorf("preflight: %w", err)
	}

	previewsEnabled := false
	previewsTTL := 7
	var branchEnvs *kube.KusoBranchEnvsSpec
	var reclaimDays *int
	if req.Previews != nil {
		previewsEnabled = req.Previews.Enabled
		if req.Previews.TTLDays > 0 {
			previewsTTL = req.Previews.TTLDays
		}
		var err error
		if branchEnvs, err = validateBranchEnvs(req.Previews.BranchEnvs); err != nil {
			return nil, err
		}
		if reclaimDays, err = validateReclaimDays(req.Previews.ReclaimAfterDays); err != nil {
			return nil, err
		}
	}
	var ghSpec *kube.KusoProjectGithubSpec
	if req.GitHub != nil && req.GitHub.InstallationID != 0 {
		ghSpec = &kube.KusoProjectGithubSpec{InstallationID: req.GitHub.InstallationID}
	}

	// HIGH-7: isolate each NEW project in its own namespace by default.
	// Previously an empty spec.namespace meant "run in the home (kuso)
	// namespace", co-resident with kuso-server, the control-plane
	// Postgres, the registry, and buildkitd — a namespace that CANNOT
	// carry PodSecurity=restricted (the registry needs runAsRoot), so
	// tenant workloads there had no PSA backstop and quota was unusable.
	// Deriving "kuso-<project>" (EnsureNamespace stamps PSS=restricted)
	// restores admission enforcement and makes ResourceQuota per-project.
	//
	// Only applies when the caller didn't pin a namespace explicitly.
	// Project names are DNS-1123 and cannot start with "kuso-" (rejected
	// above), so "kuso-<name>" is collision-free with the reserved prefix.
	// EXISTING projects created with an empty spec.namespace are NOT
	// affected: this only sets the field on newly-created CRs, so their
	// live pods never move. Migrating an already-running project to its
	// own namespace recreates every pod and rebinds PVCs, so it's a
	// deliberate operator action (back up, recreate) rather than something
	// this path does implicitly.
	if req.Namespace == "" {
		req.Namespace = derivedProjectNamespace(req.Name)
	}
	if err := s.validateProjectNamespace(ctx, req.Name, req.Namespace); err != nil {
		return nil, err
	}
	// DefaultRepo is now optional; pass nil through when omitted so
	// the CR doesn't carry an empty repo struct.
	var defaultRepo *kube.KusoRepoRef
	if req.DefaultRepo != nil && req.DefaultRepo.URL != "" {
		branch := req.DefaultRepo.DefaultBranch
		if branch == "" {
			branch = "main"
		}
		// Path (monorepo subdir) was silently dropped here before —
		// the public DTO exposes defaultRepo.path but only URL +
		// branch made it onto the CR. Validate like the service-level
		// repo.path (it flows into the same shell contexts).
		if req.DefaultRepo.Path != "" {
			if err := validateRepoPath(req.DefaultRepo.Path); err != nil {
				return nil, err
			}
		}
		defaultRepo = &kube.KusoRepoRef{
			URL:           req.DefaultRepo.URL,
			DefaultBranch: branch,
			Path:          req.DefaultRepo.Path,
		}
	}

	p := &kube.KusoProject{
		ObjectMeta: metav1.ObjectMeta{
			Name:   req.Name,
			Labels: map[string]string{labelProject: req.Name},
		},
		Spec: kube.KusoProjectSpec{
			Description: req.Description,
			BaseDomain:  req.BaseDomain,
			Namespace:   req.Namespace,
			DefaultRepo: defaultRepo,
			GitHub:      ghSpec,
			Previews: &kube.KusoPreviewsSpec{
				Enabled:          previewsEnabled,
				TTLDays:          previewsTTL,
				BranchEnvs:       branchEnvs,
				ReclaimAfterDays: reclaimDays,
			},
			// A new project has no env pod without its env label, so the
			// readiness check that gates turning isolation on for older
			// projects is trivially met (ISO-2, ISO-4). Its instance-addon
			// subscribers reach the shared Postgres through the per-addon
			// rule, so the legacy project-wide egress stays off (ISO-11).
			NetworkPolicy: &kube.KusoProjectNetworkPolicy{
				EnvIsolation:       new(true),
				IsolateNonProdEnvs: new(true),
				InstanceDBEgress:   new(false),
			},
		},
	}
	// Ensure the execution namespace exists with PSA labels + the
	// kuso-server RoleBinding, BEFORE the project CR is created so a
	// failure leaves nothing behind. This is NOT best-effort: a custom
	// namespace without the kuso-server RoleBinding is a broken project —
	// children can't be managed there and `project delete` 500s on the
	// first forbidden secret op (the exact failure the orchid report
	// hit). EnsureNamespace already retries the binding stamp internally;
	// if it still fails, abort the create with a clear error rather than
	// leaving a half-provisioned project the user can neither use nor
	// delete. (Home-namespace projects skip this — the home binding ships
	// in the static deploy bundle.)
	if req.Namespace != "" && req.Namespace != s.Namespace {
		if err := s.Kube.EnsureNamespace(ctx, req.Namespace); err != nil {
			if apierrors.IsForbidden(err) || apierrors.IsInvalid(err) || apierrors.IsBadRequest(err) {
				return nil, fmt.Errorf("%w: prepare namespace %q (create the namespace + kuso-server RBAC): %s", ErrInvalid, req.Namespace, err.Error())
			}
			return nil, fmt.Errorf("prepare namespace %q: %w", req.Namespace, err)
		}
		if err := s.restoreArchivedBackupKeys(ctx, req.Namespace); err != nil {
			slog.Warn("project create: backup keys of an earlier project in this namespace not restored; its dumps need them imported by hand",
				"project", req.Name, "ns", req.Namespace, "err", err)
		}
	}
	// The preflight above proved no project holds this name, so any build
	// history still filed under it belongs to a deleted one.
	if s.BuildHistoryCleanupForProject != nil {
		if herr := s.BuildHistoryCleanupForProject(ctx, req.Name); herr != nil {
			slog.Warn("project create: dropping leftover build history failed", "project", req.Name, "err", herr)
		}
	}
	out, err := s.Kube.CreateKusoProject(ctx, s.Namespace, p)
	if apierrors.IsAlreadyExists(err) {
		return nil, fmt.Errorf("%w: project %s already exists", ErrConflict, req.Name)
	}
	if err != nil {
		return nil, err
	}
	s.invalidateNamespace(req.Name)
	return out, nil
}

var previewAuthSecretRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)

// validatePreviewAuthSecret mirrors the CRD rule on previews.basicAuthSecret
// so a bad name is a 400, not an apiserver 422. "" clears it.
func validatePreviewAuthSecret(name string) error {
	if name == "" {
		return nil
	}
	if len(name) > 253 || !previewAuthSecretRE.MatchString(name) || strings.HasPrefix(name, "kuso-") {
		return fmt.Errorf("%w: previews basicAuthSecret %q must be a Secret name in the project's namespace (not kuso-*)", ErrInvalid, name)
	}
	if kube.IsIngressAuthSecretName(name) {
		return fmt.Errorf("%w: previews basicAuthSecret %q is an environment's own password; create a separate Secret", ErrInvalid, name)
	}
	return nil
}

func validateProjectQuota(q *kube.KusoProjectQuota) error {
	if q == nil {
		return nil
	}
	for name, v := range map[string]string{
		"cpu": q.CPU, "memory": q.Memory, "pods": q.Pods, "pvcs": q.PVCs, "services": q.Services,
		"defaultPodCPURequest": q.DefaultPodCPURequest, "defaultPodMemoryRequest": q.DefaultPodMemoryRequest,
		"defaultPodCPULimit": q.DefaultPodCPULimit, "defaultPodMemoryLimit": q.DefaultPodMemoryLimit,
	} {
		if v == "" {
			continue
		}
		// The chart renders these unquoted, so nothing but a quantity may pass.
		if n, err := resource.ParseQuantity(v); err != nil || n.Sign() < 0 {
			return fmt.Errorf("%w: quota.%s %q is not a valid quantity (e.g. 4, 500m, 8Gi)", ErrInvalid, name, v)
		}
	}
	// What is left out takes the kusoproject chart's default.
	for _, d := range []struct{ kind, request, limit string }{
		{"CPU", cmp.Or(q.DefaultPodCPURequest, "50m"), cmp.Or(q.DefaultPodCPULimit, "1")},
		{"Memory", cmp.Or(q.DefaultPodMemoryRequest, "128Mi"), cmp.Or(q.DefaultPodMemoryLimit, "1Gi")},
	} {
		request, limit := resource.MustParse(d.request), resource.MustParse(d.limit)
		if request.Cmp(limit) > 0 {
			return fmt.Errorf("%w: quota.defaultPod%sRequest (%s) is above quota.defaultPod%sLimit (%s); lower the request or raise the limit", ErrInvalid, d.kind, d.request, d.kind, d.limit)
		}
	}
	return nil
}

func checkNewBaseDomain(project, v string) error {
	if v != "" && !isPublicFQDN(v) {
		return fmt.Errorf("%w: baseDomain %q is not a public FQDN — needs at least one dot and a real TLD (e.g. example.com), Let's Encrypt can't issue certs for it otherwise", ErrInvalid, v)
	}
	return validateBaseDomain(project, v)
}

// CheckUpdate reports what Update would refuse req for, without writing.
func (s *Service) CheckUpdate(ctx context.Context, name string, req UpdateProjectRequest) error {
	if err := CheckProjectUpdate(req); err != nil {
		return err
	}
	if req.BaseDomain != nil {
		cur, err := s.Get(ctx, name)
		if err != nil {
			return err
		}
		if v := strings.TrimSpace(*req.BaseDomain); v != cur.Spec.BaseDomain {
			if err := checkNewBaseDomain(name, v); err != nil {
				return err
			}
		}
	}
	return s.validatePlacement(ctx, (*kube.KusoPlacement)(req.Placement))
}

// CheckProjectUpdate is the part of Update's checks that needs only the
// request.
func CheckProjectUpdate(req UpdateProjectRequest) error {
	if err := validateRequestLimits(req.RequestLimits); err != nil {
		return err
	}
	if err := validateDependencyUpdates(req.DependencyUpdates); err != nil {
		return err
	}
	if err := validateProjectQuota((*kube.KusoProjectQuota)(req.Quota)); err != nil {
		return err
	}
	pv := req.Previews
	if pv == nil {
		return nil
	}
	if pv.BasicAuthSecret != nil {
		if err := validatePreviewAuthSecret(strings.TrimSpace(*pv.BasicAuthSecret)); err != nil {
			return err
		}
	}
	if pv.RequireLabel != nil {
		if _, err := validatePreviewLabel(*pv.RequireLabel); err != nil {
			return err
		}
	}
	if pv.BranchEnvs != nil {
		if _, err := validateBranchEnvs(pv.BranchEnvs); err != nil {
			return err
		}
	}
	_, err := validateReclaimDays(pv.ReclaimAfterDays)
	return err
}

// Update applies a partial spec patch to an existing KusoProject. Only
// the fields present in the request are touched; nil/zero values leave
// the existing spec alone. This is what PATCH /api/projects/{name}
// drives, and it's how callers flip previews.enabled, change the
// default branch, or rotate the bound GitHub App installation.
func (s *Service) Update(ctx context.Context, name string, req UpdateProjectRequest) (*kube.KusoProject, error) {
	if err := CheckProjectUpdate(req); err != nil {
		return nil, err
	}
	if err := s.validatePlacement(ctx, (*kube.KusoPlacement)(req.Placement)); err != nil {
		return nil, err
	}
	requestLimitsChanged, placementChanged := false, false
	// Ensure the project exists up front so a missing CR returns the
	// same not-found error as before the WithRetry migration.
	existing, err := s.Get(ctx, name)
	if err != nil {
		return nil, err
	}
	// Only turning previews on is gated, so a project that already has
	// them on keeps saving its other settings.
	if req.Previews != nil && req.Previews.Enabled != nil && *req.Previews.Enabled &&
		(existing.Spec.Previews == nil || !existing.Spec.Previews.Enabled) {
		if err := s.requirePreviewBaseEnv(ctx, existing); err != nil {
			return nil, err
		}
	}
	// Read before the save: once the new branch is stored, saving it again
	// restamps nothing.
	if r := req.DefaultRepo; r != nil && r.DefaultBranch != "" && existing.Spec.DefaultRepo != nil && r.DefaultBranch != existing.Spec.DefaultRepo.DefaultBranch {
		ns, err := s.namespaceFor(ctx, name)
		if err != nil {
			return nil, err
		}
		if _, err := s.branchPinnedServices(ctx, ns, name); err != nil {
			return nil, err
		}
	}
	// RMW under optimistic concurrency: mutate the freshly-fetched CR so
	// a concurrent settings edit on another replica (or a mid-flight
	// operator status patch) can't clobber this write. prevBaseDomain is
	// captured from the object as it was just before this write so the
	// post-update baseDomain-change propagation below is accurate.
	var prevBaseDomain, prevDefaultBranch string
	// An explicit flag, or a defaultRepo with every field empty
	// ({"url":""}), clears it; otherwise empty fields mean "leave alone".
	if req.DefaultRepo != nil && req.DefaultRepo.URL == "" && req.DefaultRepo.DefaultBranch == "" && req.DefaultRepo.Path == "" {
		req.ClearDefaultRepo = true
	}
	out, err := s.Kube.UpdateKusoProjectWithRetry(ctx, s.Namespace, name, func(cur *kube.KusoProject) error {
		if req.Description != nil {
			cur.Spec.Description = *req.Description
		}
		prevBaseDomain = cur.Spec.BaseDomain
		prevDefaultBranch = ""
		if cur.Spec.DefaultRepo != nil {
			prevDefaultBranch = cur.Spec.DefaultRepo.DefaultBranch
		}
		if req.BaseDomain != nil {
			v := strings.TrimSpace(*req.BaseDomain)
			if v != "" && !isPublicFQDN(v) {
				return fmt.Errorf("%w: baseDomain %q is not a public FQDN — needs at least one dot and a real TLD (e.g. example.com), Let's Encrypt can't issue certs for it otherwise", ErrInvalid, v)
			}
			// Unchanged values re-save fine, so a project that already
			// carries a now-refused baseDomain keeps saving its settings.
			if v != cur.Spec.BaseDomain {
				if err := validateBaseDomain(name, v); err != nil {
					return err
				}
			}
			cur.Spec.BaseDomain = v
		}
		if req.ClearDefaultRepo {
			cur.Spec.DefaultRepo = nil
		} else if req.DefaultRepo != nil {
			if cur.Spec.DefaultRepo == nil {
				cur.Spec.DefaultRepo = &kube.KusoRepoRef{}
			}
			before := *cur.Spec.DefaultRepo
			if req.DefaultRepo.URL != "" {
				// Round-trip credential preservation: API reads redact
				// the userinfo from deploy-token URLs, so an edit that
				// saves the redacted form back (same repo, no creds)
				// must NOT clobber the stored credentials. Only an URL
				// that differs beyond its userinfo replaces them.
				stored := cur.Spec.DefaultRepo.URL
				if !kube.RepoURLHasCredentials(req.DefaultRepo.URL) &&
					kube.RepoURLEchoesRedacted(stored, req.DefaultRepo.URL) {
					// Redacted echo (current OR legacy redaction form) —
					// keep the stored URL, userinfo intact.
				} else {
					cur.Spec.DefaultRepo.URL = req.DefaultRepo.URL
				}
			}
			if req.DefaultRepo.DefaultBranch != "" {
				cur.Spec.DefaultRepo.DefaultBranch = req.DefaultRepo.DefaultBranch
			}
			// Same empty-means-leave-alone semantics as URL/branch.
			// Path was previously dropped on update, matching the
			// create-path gap (finding: defaultRepo.path discarded).
			if req.DefaultRepo.Path != "" {
				if err := validateRepoPath(req.DefaultRepo.Path); err != nil {
					return err
				}
				cur.Spec.DefaultRepo.Path = req.DefaultRepo.Path
			}
			if req.DefaultRepo.URL != "" && !editsSameRepo(&before, cur.Spec.DefaultRepo, false) {
				delete(cur.Annotations, kube.AnnotationGithubRepo)
			}
		}
		if req.GitHub != nil {
			// installationId=0 explicitly clears the binding; non-zero sets it.
			if req.GitHub.InstallationID == 0 {
				cur.Spec.GitHub = nil
			} else {
				cur.Spec.GitHub = &kube.KusoProjectGithubSpec{InstallationID: req.GitHub.InstallationID}
			}
		}
		if req.Previews != nil {
			if cur.Spec.Previews == nil {
				cur.Spec.Previews = &kube.KusoPreviewsSpec{TTLDays: 7}
			}
			if req.Previews.Enabled != nil {
				cur.Spec.Previews.Enabled = *req.Previews.Enabled
			}
			if req.Previews.TTLDays != nil {
				if *req.Previews.TTLDays < 1 {
					return fmt.Errorf("%w: previews.ttlDays must be at least 1 (leave it out to keep the current value)", ErrInvalid)
				}
				cur.Spec.Previews.TTLDays = *req.Previews.TTLDays
			}
			if req.Previews.BaseDomain != nil {
				v := strings.TrimSpace(*req.Previews.BaseDomain)
				if v != cur.Spec.Previews.BaseDomain {
					if v != "" && !isPublicFQDN(v) {
						return fmt.Errorf("%w: previews.baseDomain %q is not a public FQDN", ErrInvalid, v)
					}
					if err := validateBaseDomain(name, v); err != nil {
						return err
					}
				}
				cur.Spec.Previews.BaseDomain = v
			}
			if req.Previews.BasicAuthSecret != nil {
				cur.Spec.Previews.BasicAuthSecret = strings.TrimSpace(*req.Previews.BasicAuthSecret)
			}
			if req.Previews.SkipDrafts != nil {
				cur.Spec.Previews.SkipDrafts = *req.Previews.SkipDrafts
			}
			if req.Previews.RequireLabel != nil {
				label, err := validatePreviewLabel(*req.Previews.RequireLabel)
				if err != nil {
					return err
				}
				cur.Spec.Previews.RequireLabel = label
			}
			if req.Previews.BranchEnvs != nil {
				b, err := validateBranchEnvs(req.Previews.BranchEnvs)
				if err != nil {
					return err
				}
				cur.Spec.Previews.BranchEnvs = b
			}
			if req.Previews.ReclaimAfterDays != nil {
				days, err := validateReclaimDays(req.Previews.ReclaimAfterDays)
				if err != nil {
					return err
				}
				cur.Spec.Previews.ReclaimAfterDays = days
			}
		}
		if req.DependencyUpdates != nil {
			cur.Spec.DependencyUpdates = applyDependencyUpdates(cur.Spec.DependencyUpdates, req.DependencyUpdates)
		}
		if req.AlwaysOn != nil {
			cur.Spec.AlwaysOn = *req.AlwaysOn
		}
		if req.IncidentMonitoring != nil {
			cur.Spec.IncidentMonitoring = *req.IncidentMonitoring
		}
		if c := req.ConfigAsCode; c != nil && (c.Enabled != nil || c.AllowPrune != nil) {
			if cur.Spec.ConfigAsCode == nil {
				cur.Spec.ConfigAsCode = &kube.KusoConfigAsCode{Enabled: true}
			}
			if c.Enabled != nil {
				cur.Spec.ConfigAsCode.Enabled = *c.Enabled
			}
			if c.AllowPrune != nil {
				cur.Spec.ConfigAsCode.AllowPrune = *c.AllowPrune
			}
		}
		if req.Uptime != nil && req.Uptime.Disabled != nil {
			if *req.Uptime.Disabled {
				cur.Spec.Uptime = &kube.KusoProjectUptime{Disabled: true}
			} else {
				cur.Spec.Uptime = nil
			}
		}
		if req.RequestLimits != nil {
			next := applyRequestLimits(cur.Spec.RequestLimits, req.RequestLimits)
			requestLimitsChanged = !reflect.DeepEqual(next, cur.Spec.RequestLimits)
			cur.Spec.RequestLimits = next
		}
		if p := (*kube.KusoPlacement)(req.Placement); p != nil {
			if len(p.Labels) == 0 && len(p.Nodes) == 0 {
				p = nil
			}
			placementChanged = !reflect.DeepEqual(p, cur.Spec.Placement)
			cur.Spec.Placement = p
		}
		if q := (*kube.KusoProjectQuota)(req.Quota); q != nil {
			if *q == (kube.KusoProjectQuota{}) {
				q = nil
			}
			cur.Spec.Quota = q
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.invalidateNamespace(name)
	// The env CR carries the project default resolved with the service's
	// own block, so a new default has to be restamped on every env.
	// A failure is owed to the repair loop and reported at the end.
	var pending []error
	if requestLimitsChanged {
		if perr := s.propagateProjectRequestLimits(ctx, name); perr != nil {
			slog.Warn("propagate requestLimits failed; some envs may still carry the old project default",
				"project", name, "err", perr)
			pending = append(pending, perr)
		}
	}
	if placementChanged {
		if perr := s.propagateProjectPlacement(ctx, name); perr != nil {
			slog.Warn("propagate placement failed; some envs may still carry the old project default",
				"project", name, "err", perr)
			pending = append(pending, perr)
		}
	}
	// Propagate a baseDomain change to every owned env. Without this
	// the user changes the project setting, the project CR happily
	// updates, and every existing service keeps the OLD host on its
	// ingress — the most common confusion ("I changed it but nothing
	// happened"). Only auto-rewrite hosts that match the OLD default
	// pattern; user-customised hosts (added via the Networking tab
	// or via `kuso domains add`) stay put. Best-effort: a partial
	// failure logs but doesn't fail the project update.
	// What a failed earlier change left is owed too: saving the same value
	// again retries it.
	if req.BaseDomain != nil {
		from := owedBaseDomains(out)
		if prevBaseDomain != out.Spec.BaseDomain {
			from = append(from, prevBaseDomain)
		}
		if perr := s.levelBaseDomain(ctx, name, from, out.Spec.BaseDomain); perr != nil {
			slog.Warn("propagate baseDomain failed; some envs still carry the old host, the repair loop retries",
				"project", name, "from", from, "to", out.Spec.BaseDomain, "err", perr)
			pending = append(pending, perr)
		}
	}
	// Propagate a default-branch change to envs still tracking the old
	// branch. Build promotion filters on env.Spec.Branch, so skipping
	// this leaves every existing env deploying nothing, silently.
	if !req.ClearDefaultRepo && req.DefaultRepo != nil && req.DefaultRepo.DefaultBranch != "" {
		newBranch := ""
		if out.Spec.DefaultRepo != nil {
			newBranch = out.Spec.DefaultRepo.DefaultBranch
		}
		if perr := s.propagateDefaultBranch(ctx, name, prevDefaultBranch, newBranch); perr != nil {
			// A partial failure here is the willow failure mode: envs
			// left on the old branch promote nothing, silently, because
			// build promotion filters on env.Spec.Branch. Surface it at
			// warn with both branches so the operator can see which envs
			// to re-stamp.
			slog.Warn("propagate defaultBranch failed; some envs may still track the old branch and will not promote builds",
				"project", name, "from", prevDefaultBranch, "to", newBranch, "err", perr)
			pending = append(pending, perr)
		}
	}
	if len(pending) > 0 {
		return out, fmt.Errorf("%w: %w", ErrPropagationPending, errors.Join(pending...))
	}
	return out, nil
}

// propagateBaseDomain lives in propagate.go — the project-level
// analogue of propagateChangedToEnvs, kept next to its sibling.

// Delete cascades every owned CR: envs, services, addons, builds, and
// finally the project itself. Without enumerating addons + builds the
// helm-operator-owned StatefulSets and PVCs would survive the project
// delete and a same-named project recreated later would collide with
// stranded `<addon>-conn` Secrets / data PVCs holding the previous
// tenant's bytes. ownerReferences would be the right structural fix;
// until those land, hand-rolled enumeration is the gate.
//
// Child resources may live in a different namespace than the project
// CR (KusoProject.spec.namespace) so we resolve once and route every
// listing + delete through that.
func (s *Service) Delete(ctx context.Context, name string) error {
	return s.DeleteWithOptions(ctx, name, DeleteProjectOptions{})
}

// DeleteProjectOptions controls Delete behavior. PurgeData additionally
// wipes every PVC labeled with the project — addons set
// helm.sh/resource-policy: keep on their PVCs to protect against
// accidental data loss, but that means a delete+recreate cycle
// inherits the OLD postgres data dir AND the OLD password from disk,
// while the new addon spec generates a new password. The pod
// crashloops with SASL auth failure that looks like "the new addon
// is broken" but is actually "old data, new credentials, no match."
// PurgeData = explicit opt-in to the destructive wipe, which is
// what's wanted for "delete this project and start fresh".
type DeleteProjectOptions struct {
	PurgeData bool
	// Replace: the project is recreated under this name right away (an
	// import over it). What only a project gone for good loses stays: the
	// data of env clones, certificates (issuing them again counts against
	// the CA's limits), build history, and the clone tokens and deploy
	// hooks an archive does not hold.
	Replace bool
	// Returning are the CR names of the services Replace brings back. The
	// others lose their credentials and history as on any delete.
	Returning []string
}

// DeleteWithOptions is the configurable variant of Delete. Plain
// Delete keeps the addon PVCs around (safe default); pass
// PurgeData=true when the caller really wants the data gone too.
func (s *Service) DeleteWithOptions(ctx context.Context, name string, opts DeleteProjectOptions) error {
	if _, err := s.Get(ctx, name); err != nil {
		return err
	}
	defer s.invalidateNamespace(name)
	ns, err := s.namespaceFor(ctx, name)
	if err != nil {
		return err
	}
	release, err := s.markDeleting(ctx, ns, name)
	if err != nil {
		return err
	}
	defer release()
	// Best-effort cleanup steps (TLS Secrets etc.) must not abort the
	// cascade — the project is going away either way — but their failures
	// must not be swallowed either (the v0.21.6 leak class: `_ =` on a
	// child delete = invisible orphan). NotFound stays ignored; anything
	// else is logged with locator context and collected, and the join is
	// surfaced at the end.
	ctx = withSecretNameList(ctx)
	var cleanupErrs []error
	cleanupFail := func(kind, resName string, err error) {
		slog.Warn("project delete: cleanup step failed; resource may be orphaned",
			"project", name, "ns", ns, "kind", kind, "name", resName, "err", err)
		cleanupErrs = append(cleanupErrs, fmt.Errorf("%s %s/%s: %w", kind, ns, resName, err))
	}
	// Live: an object created just before the mark is not in the informer
	// yet.
	envs, err := kube.LiveProjectList[kube.KusoEnvironment](ctx, s.Kube, kube.GVREnvironments, ns, name)
	if err != nil {
		return fmt.Errorf("list envs: %w", err)
	}
	for _, e := range envs {
		if err := s.Kube.DeleteKusoEnvironment(ctx, ns, e.Name); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("delete env %s: %w", e.Name, err)
		}
		// Reclaim the cert-manager TLS Secrets for this env. cert-manager
		// (not helm) creates "<env>-tls" / "<env>-tls-extra-<host>"; they
		// carry no ownerReference and aren't in the helm release, so neither
		// the uninstall nor kube GC removes them. Project delete deletes the
		// env CR directly (not via DeleteEnvironment), so mirror that path's
		// Phase-5 TLS cleanup here to avoid leaking a Secret per env/preview.
		if s.Kube.Clientset != nil && !opts.Replace {
			s.deleteEnvTLSSecrets(ctx, ns, e.Name, cleanupFail)
		}
	}
	services, err := kube.LiveProjectList[kube.KusoService](ctx, s.Kube, kube.GVRServices, ns, name)
	if err != nil {
		return fmt.Errorf("list services: %w", err)
	}
	// Secrets the label sweep below leaves.
	kept := map[string]bool{}
	for _, svc := range services {
		if err := s.Kube.DeleteKusoService(ctx, ns, svc.Name); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("delete service %s: %w", svc.Name, err)
		}
		if opts.Replace && slices.Contains(opts.Returning, svc.Name) {
			short := shortServiceName(name, svc.Name)
			kept[repoTokenSecretName(name, short)] = true
			kept[builds.DeployHookSecretName(name, short)] = true
			continue
		}
		if s.BuildHistoryCleanupForService != nil {
			if herr := s.BuildHistoryCleanupForService(ctx, name, shortServiceName(name, svc.Name)); herr != nil {
				cleanupFail("BuildHistory", svc.Name, herr)
			}
		}
		if derr := s.deleteRepoTokenSecret(ctx, ns, name, shortServiceName(name, svc.Name)); derr != nil {
			cleanupFail("Secret", repoTokenSecretName(name, shortServiceName(name, svc.Name)), derr)
		}
		if derr := s.deleteDeployHookSecret(ctx, ns, name, shortServiceName(name, svc.Name)); derr != nil {
			cleanupFail("Secret", builds.DeployHookSecretName(name, shortServiceName(name, svc.Name)), derr)
		}
	}
	// Addons — operator owns the StatefulSet + PVC + connection Secret
	// behind each KusoAddon CR; deleting the CR triggers the helm
	// release uninstall which cascades all three. Without this, a
	// project delete leaves zombie postgres/redis pods + their PVCs.
	//
	// Capture the addon FQNs (deletedAddons) while we have them — the
	// PurgeData PVC sweep below uses them as label-selector hints
	// (app.kubernetes.io/instance=<addonFQN>) because the addon helm
	// chart's volumeClaimTemplates don't carry the project label, so
	// a project-label-only PVC list would miss every StatefulSet
	// data PVC.
	var deletedAddons, deletedPostgres []string
	keptConns := map[string]bool{}
	if addonsList, lerr := kube.LiveProjectList[kube.KusoAddon](ctx, s.Kube, kube.GVRAddons, ns, name); lerr != nil {
		return fmt.Errorf("list addons: %w", lerr)
	} else {
		for _, a := range addonsList {
			if a.Labels["kuso.sislelabs.com/project"] != name {
				continue
			}
			deletedAddons = append(deletedAddons, a.Name)
			if a.Spec.Kind == "postgres" {
				deletedPostgres = append(deletedPostgres, a.Name)
			}
			clone := isEnvClone(a.Labels) && !opts.Replace
			if clone {
				if cerr := s.cleanupInstanceClone(ctx, name, a.Name, a.Labels, a.Spec.UseInstanceAddon); cerr != nil {
					cleanupFail("InstanceAddon", a.Name, cerr)
					keptConns[a.Name+"-conn"] = true
				}
			}
			if a.Spec.HA && a.Spec.Kind == "postgres" && !opts.PurgeData && !isEnvClone(a.Labels) {
				if herr := addons.HibernateHAPostgres(ctx, s.Kube, ns, a.Name); errors.Is(herr, addons.ErrConflict) {
					return fmt.Errorf("%w: %w", ErrConflict, herr)
				} else if herr != nil {
					return herr
				}
			}
			switch {
			case isEnvClone(a.Labels):
			case !opts.PurgeData && s.KeepAddonData != nil:
				s.KeepAddonData(ctx, ns, name, &a)
			case opts.PurgeData && s.DropInstanceDatabase != nil:
				if derr := s.DropInstanceDatabase(ctx, ns, name, &a); derr != nil {
					// Its conn Secret leads an operator to the database.
					keptConns[a.Name+"-conn"] = true
					cleanupFail("InstanceDatabase", a.Name, derr)
				}
			}
			if derr := s.Kube.DeleteKusoAddon(ctx, ns, a.Name); derr != nil && !apierrors.IsNotFound(derr) {
				return fmt.Errorf("delete addon %s: %w", a.Name, derr)
			}
			// A clone goes with its env even without PurgeData: a recreated
			// project's same-named env group would otherwise mount the old
			// clone's PVC with its kept, matching password.
			if clone && !keptConns[a.Name+"-conn"] {
				for _, rerr := range s.reclaimCloneAddonData(ctx, ns, a.Name) {
					cleanupFail("CloneAddonData", a.Name, rerr)
				}
			}
			if a.Spec.External != nil && a.Spec.External.SecretName != "" {
				s.deleteExternalAddonSecrets(ctx, ns, a.Name, a.Spec.External.SecretName, cleanupFail)
			}
		}
	}
	// Builds — every KusoBuild for any service in this project. The
	// helm-operator's release Secret survives the Job's TTL reaper,
	// so without this delete the next reconcile re-renders the build
	// pod and the project-delete cleanup races against a half-built
	// image push.
	if err := s.deleteProjectCRs(ctx, kube.GVRBuilds, ns, name); err != nil {
		return err
	}
	// Runs + crons. KusoRuns carry no ownerReference, so nothing else
	// reaps them: each one kept its CR and helm release Secret alive
	// after the project was gone. Crons do have an ownerRef to the
	// service CR, but that GC is async and skipped when the ref is
	// missing on older CRs, so delete them explicitly too.
	if err := s.deleteProjectCRs(ctx, kube.GVRRuns, ns, name); err != nil {
		return err
	}
	if err := s.deleteProjectCRs(ctx, kube.GVRCrons, ns, name); err != nil {
		return err
	}
	// Data of addons deleted earlier: only their kept conn Secrets, which
	// the sweep below removes, say whose it is.
	var retained retainedAddonData
	if opts.PurgeData {
		var rerr error
		if retained, rerr = s.retainedAddonData(ctx, name, ns, deletedAddons, cleanupFail); rerr != nil {
			return fmt.Errorf("purge-data: %w", rerr)
		}
		if s.PurgeRetainedDatabases != nil {
			if derr := s.PurgeRetainedDatabases(ctx, ns, name); derr != nil {
				cleanupFail("InstanceDatabase", "of addons deleted earlier", derr)
			}
		}
	}
	// Project-scoped Secrets created imperatively by kuso-server (NOT by
	// any helm chart, so the operator's CR-delete cascade never reaches
	// them). Left behind, they orphan in the shared `kuso` namespace and
	// — because every project shares that namespace — a same-named
	// project recreated later silently inherits the dead project's stale
	// values (this is exactly how a deleted `gadgets` re-seeded a fresh
	// one with a placeholder JWT_SECRET + old email settings). Clean them
	// up before the project CR goes:
	//   - <project>-shared            (project shared secrets; project-labelled)
	//   - <project>-<svc>-secrets     (service-scoped `kuso secret set`)
	//   - <project>-<svc>-<env>-secrets (env-scoped secrets / preview overrides)
	// The first is label-swept; the per-service/env ones carry no label,
	// so derive their deterministic names from the service + env lists we
	// already fetched above. NotFound is fine (never created).
	if s.Kube.Clientset != nil {
		// The <project>-shared secret has a deterministic name; delete it
		// explicitly (not just via the label sweep below) so cleanup is
		// robust even if the label is ever missing.
		if derr := s.Kube.Clientset.CoreV1().Secrets(ns).
			Delete(ctx, name+"-shared", metav1.DeleteOptions{}); derr != nil && !apierrors.IsNotFound(derr) {
			return fmt.Errorf("delete project-shared secret: %w", derr)
		}
		// Label sweep: catches any other secret that carries the project
		// label (belt-and-braces for future project-scoped secrets).
		// List + delete-each rather than DeleteCollection: the kuso-server
		// ServiceAccount is granted `list` + `delete` on secrets but NOT
		// `deletecollection`, so a DeleteCollection 403s and fails the whole
		// project delete. Per-name delete uses the verbs we actually have.
		if labelled, lerr := s.Kube.Clientset.CoreV1().Secrets(ns).List(ctx, metav1.ListOptions{
			LabelSelector: labelSelector(map[string]string{labelProject: name}),
		}); lerr != nil {
			return fmt.Errorf("list project-scoped secrets: %w", lerr)
		} else {
			for i := range labelled.Items {
				sec := &labelled.Items[i]
				// Skip helm-owned conn/tls Secrets. The kusoaddon chart
				// annotates `<addon>-conn` / `<addon>-tls` with
				// `helm.sh/resource-policy: keep` so the data survives a
				// delete+recreate at the same name (the surviving pgdata PVC
				// must keep matching the surviving password). Sweeping them
				// here mints a fresh password on the next `addon add`, which
				// then fails to auth against the old data — silent DB outage.
				// The helm-uninstall triggered by the addon-CR cascade already
				// respects the keep policy and leaves these behind on purpose;
				// this sweep must do the same.
				//
				// PurgeData is the exception: the PVCs are deleted below, so
				// the kept Secret no longer guards any data and would only
				// linger as a live credential for a database that's gone.
				if sec.Annotations["helm.sh/resource-policy"] == "keep" && !opts.PurgeData {
					continue
				}
				if keptConns[sec.Name] || kept[sec.Name] {
					continue
				}
				// Backup keys survive even a purge: --purge-data removes the
				// cluster's copy of the data, not the dumps already in the
				// bucket, and those are unreadable without their key.
				if sec.Labels[backup.KeyRoleLabel] == backup.KeyRoleValue {
					continue
				}
				if derr := s.Kube.Clientset.CoreV1().Secrets(ns).
					Delete(ctx, sec.Name, metav1.DeleteOptions{}); derr != nil && !apierrors.IsNotFound(derr) {
					return fmt.Errorf("delete project-scoped secret %s: %w", sec.Name, derr)
				}
			}
		}
		// Name-derived backstop for the conn Secrets of the addons we just
		// deleted, in case one lost its project label.
		if opts.PurgeData {
			for _, a := range deletedAddons {
				if keptConns[a+"-conn"] {
					continue
				}
				if derr := s.Kube.Clientset.CoreV1().Secrets(ns).
					Delete(ctx, a+"-conn", metav1.DeleteOptions{}); derr != nil && !apierrors.IsNotFound(derr) {
					return fmt.Errorf("delete addon conn secret %s-conn: %w", a, derr)
				}
			}
		}
		// Name-derived deletes for the unlabelled per-service / per-env
		// secrets.
		for _, svc := range services {
			short := shortServiceName(name, svc.Name)
			if derr := s.Kube.DeleteOwnedSecret(ctx, ns, name, kube.ServiceSecretName(name, short)); derr != nil {
				return fmt.Errorf("delete service secret for %s: %w", svc.Name, derr)
			}
			for _, e := range envs {
				if e.Spec.Service != svc.Name {
					continue
				}
				// Prefer the env-GROUP label — that's the true group a
				// clone belongs to. spec.kind is chart semantics and is
				// "production" on staging clones too, which would target
				// the wrong <...>-production-secrets on cleanup.
				envKind := e.Labels[kube.LabelEnv]
				if envKind == "" {
					envKind = e.Spec.Kind
				}
				if envKind == "" {
					continue
				}
				if derr := s.Kube.DeleteOwnedSecret(ctx, ns, name, kube.EnvSecretName(name, short, envKind)); derr != nil {
					return fmt.Errorf("delete env secret for %s/%s: %w", svc.Name, envKind, derr)
				}
			}
		}
	}
	// The project goes last, and only with nothing of it left: its CR is
	// what a retry of this delete starts from.
	if left, err := s.liveProjectChildren(ctx, ns, name); err != nil {
		return err
	} else if len(left) > 0 {
		return fmt.Errorf("%w: %s appeared while project %s was being deleted; delete it again", ErrConflict, strings.Join(left, ", "), name)
	}
	if err := s.Kube.DeleteKusoProject(ctx, s.Namespace, name); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete project: %w", err)
	}
	// Optional destructive PVC sweep. Two passes because the kusoaddon
	// helm chart's volumeClaimTemplates don't propagate the project
	// label — StatefulSet-generated PVCs only carry app.kubernetes.io/
	// instance=<addon-fqn>. So a single LabelSelector by project would
	// miss every postgres/redis/nats data PVC (chart bug, deferred to
	// a chart fix that requires an operator roll). The pass-by-instance
	// fallback catches the StatefulSet PVCs by walking the addon list
	// snapshot we captured before the project CRs were deleted.
	//
	// Both passes run AFTER the addon CRs (and their cascading helm
	// releases) are gone so the helm uninstall doesn't try to mount a
	// PVC that's in deletion. NotFound is fine (PVC was never created,
	// or the finalizer-removal sweep beat us to it).
	if opts.PurgeData {
		if s.Kube.Clientset == nil {
			return fmt.Errorf("purge-data: typed kube client not wired")
		}
		// HA Postgres replica PVCs belong to the kept CNPG Cluster and
		// carry neither label swept below; deleting the Cluster cascades them.
		for _, addonFQN := range append(deletedPostgres, retained.addons...) {
			if err := addons.PurgeHAPostgres(ctx, s.Kube, ns, addonFQN); err != nil {
				cleanupFail("CNPGCluster", addonFQN, err)
			}
		}
		seen := map[string]bool{}
		for _, pvc := range retained.pvcs {
			seen[pvc] = true
		}
		// Pass 1: project-label sweep. Catches non-StatefulSet PVCs
		// (chart Deployments + future addons that DO propagate the
		// project label).
		pvcs, err := s.Kube.Clientset.CoreV1().PersistentVolumeClaims(ns).List(ctx, metav1.ListOptions{
			LabelSelector: labelSelector(map[string]string{labelProject: name}),
		})
		if err != nil {
			return fmt.Errorf("purge-data: list pvcs by project label: %w", err)
		}
		for i := range pvcs.Items {
			seen[pvcs.Items[i].Name] = true
		}
		// Pass 2: per-addon instance-label sweep. We captured the
		// addon FQNs during the addon-delete loop above; walk each
		// one and sweep PVCs that match its instance label. Empty
		// list = no addons existed in the project, which is fine.
		for _, addonFQN := range deletedAddons {
			subPvcs, err := s.Kube.Clientset.CoreV1().PersistentVolumeClaims(ns).List(ctx, metav1.ListOptions{
				LabelSelector: "app.kubernetes.io/instance=" + addonFQN,
			})
			if err != nil {
				return fmt.Errorf("purge-data: list pvcs for addon %s: %w", addonFQN, err)
			}
			for i := range subPvcs.Items {
				seen[subPvcs.Items[i].Name] = true
			}
		}
		// Delete the union. Best-effort: a 409 (PVC still mounted)
		// stamps a deletionTimestamp and lets kube cascade the unmount
		// then GC. Return on the first hard error.
		for pvcName := range seen {
			if derr := s.Kube.Clientset.CoreV1().PersistentVolumeClaims(ns).Delete(ctx, pvcName, metav1.DeleteOptions{}); derr != nil && !apierrors.IsNotFound(derr) {
				return fmt.Errorf("purge-data: delete pvc %s: %w", pvcName, derr)
			}
		}
	}
	if s.Kube.Clientset != nil && !opts.Replace {
		s.cleanupProjectNamespace(ctx, name, ns, services, opts.PurgeData, cleanupFail)
	}
	// The cascade finished (project CR is gone); surface any collected
	// best-effort cleanup failures so the orphans are visible instead of
	// hiding behind a false success.
	if len(cleanupErrs) > 0 {
		return fmt.Errorf("%w: project %s deleted, but cleanup left orphans: %w", ErrCleanupOrphans, name, errors.Join(cleanupErrs...))
	}
	return nil
}

// markDeleting stamps the delete on the project, after which nothing of it is
// created (kube.GuardProjectCreate) and no env group operation starts, and
// waits for the operations it saw running to stop. The mark stays when the
// delete fails: the project is on its way out, and a retry finishes it.
func (s *Service) markDeleting(ctx context.Context, ns, project string) (func(), error) {
	var running []string
	_, err := s.Kube.UpdateKusoProjectWithRetry(ctx, s.Namespace, project, func(p *kube.KusoProject) error {
		running = running[:0]
		for group, op := range envGroupOpsOf(p.Annotations) {
			if op.State == OpRunning {
				running = append(running, group)
			}
		}
		if p.Annotations[kube.AnnotationProjectDeleting] != "" {
			return nil
		}
		if p.Annotations == nil {
			p.Annotations = map[string]string{}
		}
		p.Annotations[kube.AnnotationProjectDeleting] = time.Now().UTC().Format(time.RFC3339)
		return nil
	})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("%w: project %s", ErrNotFound, project)
		}
		return nil, fmt.Errorf("mark project %s deleted: %w", project, err)
	}
	slices.Sort(running)
	var held []func()
	release := func() {
		for _, done := range held {
			done()
		}
	}
	for _, group := range running {
		_, done, err := s.lockEnv(ctx, ns, envGroupLock(project, group), "project delete")
		if err != nil {
			release()
			return nil, fmt.Errorf("environment %s is still being created or deleted, delete the project again in a moment: %w", group, err)
		}
		held = append(held, done)
	}
	return release, nil
}

// liveProjectChildren names the CRs of project still there.
func (s *Service) liveProjectChildren(ctx context.Context, ns, project string) ([]string, error) {
	var left []string
	for _, gvr := range []schema.GroupVersionResource{kube.GVREnvironments, kube.GVRServices, kube.GVRAddons, kube.GVRBuilds, kube.GVRCrons, kube.GVRRuns} {
		items, err := s.Kube.LiveProjectCRs(ctx, gvr, ns, project)
		if err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			return nil, err
		}
		for i := range items {
			if items[i].GetDeletionTimestamp() == nil {
				left = append(left, gvr.Resource+"/"+items[i].GetName())
			}
		}
	}
	return left, nil
}

// tearDownWait is how long a delete waits for the operator to remove the
// workloads; with it running that takes a few seconds.
var tearDownWait = 8 * time.Second

// StillTearingDown waits a moment for a deleted project's environments and
// addons to go and returns the ones whose workloads still run.
func (s *Service) StillTearingDown(ctx context.Context, project string) []string {
	if s.Kube == nil || s.Kube.Dynamic == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, tearDownWait+5*time.Second)
	defer cancel()
	for deadline := time.Now().Add(tearDownWait); ; {
		var left []string
		for _, gvr := range []schema.GroupVersionResource{kube.GVREnvironments, kube.GVRAddons} {
			list, err := s.Kube.Dynamic.Resource(gvr).Namespace("").List(ctx, metav1.ListOptions{LabelSelector: labelSelector(map[string]string{labelProject: project})})
			if err != nil {
				return left
			}
			for i := range list.Items {
				left = append(left, list.Items[i].GetName())
			}
		}
		if len(left) == 0 || time.Now().After(deadline) {
			slices.Sort(left)
			return left
		}
		select {
		case <-ctx.Done():
			return left
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// retainedAddonData is what earlier addon deletes left of a project.
type retainedAddonData struct {
	addons []string
	pvcs   []string
}

// retainedAddonData finds the kept data of addons project deleted before
// it was deleted itself. In a namespace only this project uses that is
// every addon volume without a live addon. In a shared one the kept conn
// Secret's project label decides; a volume without one that looks like
// this project's is reported, not deleted.
func (s *Service) retainedAddonData(ctx context.Context, project, ns string, deleted []string, fail func(kind, name string, err error)) (retainedAddonData, error) {
	var out retainedAddonData
	if s.Kube.Clientset == nil {
		return out, nil
	}
	live, foreign := map[string]bool{}, map[string]bool{}
	if err := s.Kube.EachCR(ctx, kube.GVRAddons, ns, func(a *unstructured.Unstructured) {
		live[a.GetName()] = true
		if a.GetLabels()[labelProject] != project {
			foreign[a.GetName()] = true
		}
	}); err != nil {
		return out, err
	}
	secs, err := s.Kube.Clientset.CoreV1().Secrets(ns).List(ctx, metav1.ListOptions{LabelSelector: "app.kubernetes.io/name=kusoaddon"})
	if err != nil {
		return out, fmt.Errorf("list connection secrets: %w", err)
	}
	owner := map[string]string{}
	for _, fqn := range deleted {
		owner[fqn] = project
	}
	for i := range secs.Items {
		sec := &secs.Items[i]
		if fqn := sec.Labels["app.kubernetes.io/instance"]; fqn != "" && sec.Name == fqn+"-conn" {
			owner[fqn] = sec.Labels[labelProject]
		}
	}
	exclusive := ns != s.Namespace
	all, err := s.Kube.ListKusoProjects(ctx, s.Namespace)
	if err != nil {
		return out, fmt.Errorf("list projects: %w", err)
	}
	for i := range all {
		if all[i].Name != project && all[i].Spec.Namespace == ns {
			exclusive = false
		}
	}
	for fqn, p := range owner {
		if p == project && !foreign[fqn] {
			out.addons = append(out.addons, fqn)
		}
	}
	slices.Sort(out.addons)
	pvcs, err := s.Kube.Clientset.CoreV1().PersistentVolumeClaims(ns).List(ctx, metav1.ListOptions{LabelSelector: "app.kubernetes.io/name=kusoaddon"})
	if err != nil {
		return out, fmt.Errorf("list addon volumes: %w", err)
	}
	for i := range pvcs.Items {
		pvc := &pvcs.Items[i]
		fqn := pvc.Labels["app.kubernetes.io/instance"]
		p, known := owner[fqn]
		switch {
		case fqn == "" || foreign[fqn] || pvc.DeletionTimestamp != nil:
		case known && p == project, exclusive:
			out.pvcs = append(out.pvcs, pvc.Name)
		case !known && strings.HasPrefix(fqn, project+"-") && pvc.Labels[labelProject] == "":
			if !live[fqn] {
				fail("PVC", pvc.Name, fmt.Errorf("data of a deleted addon %s; no connection secret says whose it is, so it was kept (see kuso health orphans)", fqn))
			}
		}
	}
	return out, nil
}

// deleteExternalAddonSecrets mirrors addons.deleteExternalSecrets for the
// project-delete cascade, which deletes addon CRs directly. An external
// addon's Secrets carry no project label, so the label sweep misses them:
// the mirrored <addon>-conn is always kuso's; the source Secret is removed
// only when kuso created it from --set (external-source=true for this
// addon) — one the user adopted with --secret is theirs and stays.
func (s *Service) deleteExternalAddonSecrets(ctx context.Context, ns, addonFQN, sourceName string, fail func(kind, name string, err error)) {
	if s.Kube.Clientset == nil {
		return
	}
	del := func(name string) {
		if err := s.Kube.Clientset.CoreV1().Secrets(ns).Delete(ctx, name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			fail("Secret", name, err)
		}
	}
	del(addonFQN + "-conn")
	src, err := s.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, sourceName, metav1.GetOptions{})
	if err != nil {
		if !apierrors.IsNotFound(err) {
			fail("Secret", sourceName, err)
		}
		return
	}
	if src.Labels["kuso.sislelabs.com/external-source"] == "true" && src.Labels["kuso.sislelabs.com/addon"] == addonFQN {
		del(sourceName)
	}
}

// deleteProjectCRs deletes every CR of gvr in ns that belongs to project
// (project label or spec.project). Lists live rather than from the
// informer cache: a teardown must not skip a CR created seconds ago.
func (s *Service) deleteProjectCRs(ctx context.Context, gvr schema.GroupVersionResource, ns, project string) error {
	items, err := s.Kube.LiveProjectCRs(ctx, gvr, ns, project)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil // CRD not installed
		}
		return err
	}
	for i := range items {
		item := &items[i]
		if derr := s.Kube.Dynamic.Resource(gvr).Namespace(ns).
			Delete(ctx, item.GetName(), metav1.DeleteOptions{}); derr != nil && !apierrors.IsNotFound(derr) {
			// k3s answers 500, not 404, when the garbage collector removes the
			// object during the delete.
			if _, gerr := s.Kube.Dynamic.Resource(gvr).Namespace(ns).
				Get(ctx, item.GetName(), metav1.GetOptions{}); apierrors.IsNotFound(gerr) {
				continue
			}
			return fmt.Errorf("delete %s %s: %w", gvr.Resource, item.GetName(), derr)
		}
	}
	return nil
}

// cleanupProjectNamespace removes what's left in the project's execution
// namespace once every CR is gone: cert-manager TLS Secrets (including those
// of envs deleted before the project), the mirrored backup credential, and,
// on purge, the namespace itself when kuso created it.
//
// Without purge the namespace stays: it holds the retained addon PVCs and
// their conn Secrets so a recreate can pick the data back up. A namespace
// kuso only adopted (no NamespaceCreatedByKusoAnnotation) is never deleted,
// and neither is the home namespace.
func (s *Service) cleanupProjectNamespace(ctx context.Context, project, ns string, services []kube.KusoService, purge bool, fail func(kind, name string, err error)) {
	// kuso-minted Jobs (snapshot, seed, restore) carry the project label
	// and otherwise outlive the project until their TTL — or forever for
	// Jobs created before they had one. The exact-match selector never
	// touches a sibling project whose name extends this one.
	bg := metav1.DeletePropagationBackground
	jobs := s.Kube.Clientset.BatchV1().Jobs(ns)
	if list, err := jobs.List(ctx, metav1.ListOptions{LabelSelector: kube.LabelProject + "=" + project}); err != nil {
		fail("JobList", kube.LabelProject+"="+project, err)
	} else {
		for i := range list.Items {
			if err := jobs.Delete(ctx, list.Items[i].Name, metav1.DeleteOptions{PropagationPolicy: &bg}); err != nil && !apierrors.IsNotFound(err) {
				fail("Job", list.Items[i].Name, err)
			}
		}
	}
	secrets := s.Kube.Clientset.CoreV1().Secrets(ns)
	exclusive := ns != s.Namespace

	var otherProjects []string
	all, err := s.Kube.ListKusoProjects(ctx, s.Namespace)
	if err != nil {
		fail("ProjectList", "*", err)
		return
	}
	for i := range all {
		if all[i].Name == project {
			continue
		}
		otherProjects = append(otherProjects, all[i].Name)
		if all[i].Spec.Namespace == ns {
			// Another project runs here too; nothing in it is ours alone.
			exclusive = false
		}
	}

	// cert-manager creates <env>-tls / <env>-tls-extra-<n> with no owner
	// reference, so they outlive their Certificate. The env loop above
	// only reaches envs that still existed at delete time.
	if list, lerr := s.Kube.SecretsMeta(ctx, ns); lerr != nil {
		fail("SecretList", "cert-manager", lerr)
	} else {
		for _, sec := range list {
			if _, ok := sec.Annotations["cert-manager.io/certificate-name"]; !ok {
				continue
			}
			if !exclusive && !certSecretBelongsTo(sec.Name, project, services, otherProjects) {
				continue
			}
			if derr := secrets.Delete(ctx, sec.Name, metav1.DeleteOptions{}); derr != nil && !apierrors.IsNotFound(derr) {
				fail("Secret", sec.Name, derr)
			}
		}
	}

	if !exclusive {
		return
	}
	if derr := secrets.Delete(ctx, kube.BackupSecretName, metav1.DeleteOptions{}); derr != nil && !apierrors.IsNotFound(derr) {
		fail("Secret", kube.BackupSecretName, derr)
	}
	if !purge {
		return
	}
	nsObj, err := s.Kube.Clientset.CoreV1().Namespaces().Get(ctx, ns, metav1.GetOptions{})
	if err != nil {
		if !apierrors.IsNotFound(err) {
			fail("Namespace", ns, err)
		}
		return
	}
	if !kube.NamespaceCreatedByKuso(nsObj) {
		slog.Info("project delete: keeping namespace kuso did not create", "project", project, "ns", ns)
		return
	}
	// Deleting the namespace takes the backup-key Secrets the sweep above
	// kept, and the project's dumps in the bucket can't be read without
	// them. Copy each into the home namespace first, where export, import,
	// health and the state archive still find them; any failed copy keeps
	// the namespace.
	keys, kerr := secrets.List(ctx, metav1.ListOptions{LabelSelector: backup.KeyRoleSelector()})
	if kerr != nil {
		fail("SecretList", backup.KeyRoleSelector(), kerr)
		return
	}
	for i := range keys.Items {
		if aerr := s.archiveBackupKey(ctx, &keys.Items[i]); aerr != nil {
			fail("Secret", keys.Items[i].Name, fmt.Errorf("copy the backup key out before deleting namespace %s (kept): %w", ns, aerr))
			return
		}
	}
	if derr := s.Kube.Clientset.CoreV1().Namespaces().Delete(ctx, ns, metav1.DeleteOptions{}); derr != nil && !apierrors.IsNotFound(derr) {
		fail("Namespace", ns, derr)
	}
}

// archiveBackupKey copies a backup-key Secret into the home namespace
// (backup.ArchiveKey).
func (s *Service) archiveBackupKey(ctx context.Context, sec *corev1.Secret) error {
	return backup.ArchiveKey(ctx, s.Kube.Clientset.CoreV1().Secrets(s.Namespace), s.Namespace, sec)
}

// restoreArchivedBackupKeys puts the keys archiveBackupKey copied out of ns
// back under their own names, so a recreated addon's chart lookup reuses
// its key and the older dumps restore. Addon keys get the helm ownership
// that lets the release adopt them. A Secret already there is left alone.
// The home-namespace copies stay.
func (s *Service) restoreArchivedBackupKeys(ctx context.Context, ns string) error {
	if s.Kube.Clientset == nil {
		return nil
	}
	list, err := s.Kube.Clientset.CoreV1().Secrets(s.Namespace).List(ctx, metav1.ListOptions{LabelSelector: backup.KeyRoleSelector()})
	if err != nil {
		return err
	}
	var errs []error
	for i := range list.Items {
		cp := &list.Items[i]
		from, name, ok := strings.Cut(cp.Annotations[backup.KeyArchivedFromAnnotation], "/")
		if !ok || from != ns || name == "" {
			continue
		}
		labels := maps.Clone(cp.Labels)
		annotations := map[string]string{}
		if at := cp.Annotations[backup.KeyExportedAtAnnotation]; at != "" {
			annotations[backup.KeyExportedAtAnnotation] = at
		}
		if _, volume := backup.EnvForVolumeKeySecret(name); volume {
			labels["app.kubernetes.io/managed-by"] = "kuso-server"
		} else if release, addon := backup.ReleaseForKeySecret(name); addon {
			labels["app.kubernetes.io/name"] = "kusoaddon"
			labels["app.kubernetes.io/instance"] = release
			labels["app.kubernetes.io/managed-by"] = "Helm"
			annotations["helm.sh/resource-policy"] = "keep"
			annotations["meta.helm.sh/release-name"] = release
			annotations["meta.helm.sh/release-namespace"] = ns
		}
		_, err := s.Kube.Clientset.CoreV1().Secrets(ns).Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: labels, Annotations: annotations},
			Type:       corev1.SecretTypeOpaque,
			Data:       map[string][]byte{backup.KeySecretKey: cp.Data[backup.KeySecretKey]},
		}, metav1.CreateOptions{})
		if err != nil && !apierrors.IsAlreadyExists(err) {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
		}
	}
	return errors.Join(errs...)
}

// certSecretBelongsTo decides ownership of a cert-manager Secret in a
// namespace shared between projects. Env names are <service-CR>-<suffix>,
// so the Secret must start with one of the project's service CR names. A
// sibling project whose name extends this one's (e2e vs e2e-api) produces
// the same prefixes, so any match on a longer project name wins and the
// Secret is left alone: a missed cleanup beats deleting a live cert.
func certSecretBelongsTo(secret, project string, services []kube.KusoService, otherProjects []string) bool {
	matched := false
	for i := range services {
		if strings.HasPrefix(secret, services[i].Name+"-") {
			matched = true
			break
		}
	}
	if !matched {
		return false
	}
	for _, p := range otherProjects {
		if len(p) > len(project) && strings.HasPrefix(secret, p+"-") {
			return false
		}
	}
	return true
}

// listServicesForProject filters by label rather than relying on
// spec.project so we use indexed lookups. Routes through the project's
// execution namespace.
//
// Goes through the cached typed-list helper (ListKusoServicesByLabels →
// kube/crds.go list[T]) — this sits on the per-dashboard-card Describe
// hot path, and the raw Dynamic.Resource().List it used to issue was
// the one remaining live apiserver LIST per Describe while the project
// + env lists were already informer-served.
func (s *Service) listServicesForProject(ctx context.Context, project string) ([]kube.KusoService, error) {
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return nil, err
	}
	return s.Kube.ListKusoServicesByLabels(ctx, ns, map[string]string{labelProject: project})
}

func (s *Service) listEnvsForProject(ctx context.Context, project string) ([]kube.KusoEnvironment, error) {
	// One (informer-served) service list instead of a live GET per env
	// for the autoscale ceiling: /envs is polled every 10s per open tab.
	var svcByName map[string]*kube.KusoService
	if services, err := s.listServicesForProject(ctx, project); err == nil {
		svcByName = make(map[string]*kube.KusoService, len(services))
		for i := range services {
			svcByName[services[i].Name] = &services[i]
		}
	}
	return s.listEnvsForProjectWithServices(ctx, project, svcByName)
}

// listEnvsForProjectWithServices is the hot-path variant: callers that
// already hold the project's service map (e.g. Describe) pass it in so
// populateLiveStatus can read autoscale ceilings without a per-env
// kube Get. nil means "fall back to a per-env GetKusoService" — kept
// for the few callers that want envs without paying the service-list
// cost.
func (s *Service) listEnvsForProjectWithServices(ctx context.Context, project string, svcByName map[string]*kube.KusoService) ([]kube.KusoEnvironment, error) {
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return nil, err
	}
	raw, err := s.Kube.ListKusoEnvironmentsByLabels(ctx, ns, map[string]string{
		labelProject: project,
	})
	if err != nil {
		return nil, err
	}
	// One informer-served builds list per call (NOT per env) feeds the
	// unified state rollup — see state.go for the derivation contract.
	buildsBySvc := s.buildsByService(ctx, ns, project)
	out := make([]kube.KusoEnvironment, 0, len(raw))
	for i := range raw {
		e := raw[i]
		populateDerivedStatus(&e)
		s.populateLiveStatus(ctx, ns, &e, svcByName)
		// After populateLiveStatus so the replica counts it stored on
		// status.replicas are reused instead of re-fetched.
		s.populateRollupState(ctx, ns, &e, buildsBySvc)
		if why := s.envRolloutPending(ns, &e, svcByName[e.Spec.Service]); why != "" {
			e.Status["rolloutPending"] = why
		}
		if phase, msg := extractHelmStatus(e.Status); phase == "Failed" && msg != "" {
			e.Status["applyError"] = msg
		} else if msg := ReleaseHookFailure(&e); msg != "" {
			e.Status["applyError"] = msg
		}
		out = append(out, e)
	}
	return out, nil
}

// populateDerivedStatus fills in env.status fields the UI cares about
// from data we already have on the spec. We don't want to require a
// reconcile-loop write to surface basic facts like the public URL —
// the host is set by the server when the env is created, and the
// scheme is just based on tlsEnabled. Anything actually written by a
// status reconciler still wins.
func populateDerivedStatus(e *kube.KusoEnvironment) {
	if e.Status == nil {
		e.Status = map[string]any{}
	}
	// Workers have no public ingress (the env chart drops Service+Ingress
	// for runtime=worker), and internal envs are cluster-only. Advertising
	// a URL for them is a lie — `kuso status` printed an https:// link for
	// worker services that 404s. Only derive a URL for envs that actually
	// serve one. A status reconciler that genuinely knows a URL still wins
	// (we only fill when absent).
	if e.Spec.Runtime == "worker" || e.Spec.Internal {
		return
	}
	if _, ok := e.Status["url"]; !ok && e.Spec.Host != "" {
		e.Status["url"] = e.Spec.SchemeFor(e.Spec.Host) + "://" + e.Spec.Host
	}
}

// aggregateCPUPercent returns the average CPU usage of an env's pods
// as a percentage of the container's CPU limit. Sums across containers
// in each pod, then averages across pods. Returns (0, false) when:
//   - metrics-server isn't available
//   - the pod has no CPU limit (we'd be dividing by 0)
//   - no pods are running
//
// We piggyback on the same metrics.k8s.io endpoint the dedicated
// metrics panel uses so there's only one path the operator has to
// keep alive.
func (s *Service) aggregateCPUPercent(ctx context.Context, ns, envName string, depSpec *appsv1.DeploymentSpec) (int, bool) {
	if s.Kube == nil || s.Kube.Dynamic == nil {
		return 0, false
	}
	// Container CPU limit (millicores) — we compute it once from the
	// deployment spec and reuse it across pods. Pods with no limit
	// give us nothing to compare against, so we skip the calc.
	limitMilli := int64(0)
	for _, c := range depSpec.Template.Spec.Containers {
		if c.Name == "app" || limitMilli == 0 {
			if q, ok := c.Resources.Limits["cpu"]; ok {
				limitMilli += q.MilliValue()
			}
		}
	}
	if limitMilli == 0 {
		return 0, false
	}
	allPods := s.fetchNsMetrics(ctx, ns)
	if len(allPods) == 0 {
		return 0, false
	}
	var totalPct int64
	pods := 0
	for _, p := range allPods {
		if p.instance != envName {
			continue
		}
		totalPct += (p.cpuMilli * 100) / limitMilli
		pods++
	}
	if pods == 0 {
		return 0, false
	}
	avg := int(totalPct / int64(pods))
	if avg < 0 {
		avg = 0
	}
	if avg > 999 {
		avg = 999
	}
	return avg, true
}

// fetchNsMetrics returns the metrics.k8s.io pod list for ns,
// singleflight'd into 5-second buckets. Concurrent Describe calls
// hitting the same project (= same ns) within the same bucket share
// one round-trip to metrics-server. Without this, a 10-env project
// with one open canvas tab fired 10 parallel queries every 5s.
//
// A failure is cached like a result: without metrics-server every env of
// every project would otherwise repeat the failing LIST.
func (s *Service) fetchNsMetrics(ctx context.Context, ns string) []nsPodMetrics {
	if src, ok := ctx.Value(podMetricsCtxKey{}).(*podMetricsSource); ok {
		return src.get(ns)
	}
	now := time.Now()
	s.metricsCacheMu.Lock()
	if e, ok := s.metricsCache[ns]; ok && now.Sub(e.at) < nsMetricsTTL {
		s.metricsCacheMu.Unlock()
		return e.pods
	}
	s.metricsCacheMu.Unlock()
	bucket := now.Truncate(nsMetricsTTL).Unix()
	key := fmt.Sprintf("%s@%d", ns, bucket)
	v, _, _ := s.metricsSF.Do(key, func() (any, error) {
		// Shared by every waiter and cached on failure, so it must not
		// die with the first caller's request.
		fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), nsMetricsTTL)
		defer cancel()
		gvr := schema.GroupVersionResource{Group: "metrics.k8s.io", Version: "v1beta1", Resource: "pods"}
		var out []nsPodMetrics
		if list, err := s.Kube.Dynamic.Resource(gvr).Namespace(ns).List(fctx, metav1.ListOptions{}); err == nil && list != nil {
			out = podMetricsOf(list.Items)
		}
		s.storeNsMetrics(ns, out)
		return out, nil
	})
	pods, _ := v.([]nsPodMetrics)
	return pods
}

func podMetricsOf(items []unstructured.Unstructured) []nsPodMetrics {
	out := make([]nsPodMetrics, 0, len(items))
	for i := range items {
		obj := items[i].Object
		meta, _ := obj["metadata"].(map[string]any)
		labels, _ := meta["labels"].(map[string]any)
		inst, _ := labels["app.kubernetes.io/instance"].(string)
		containers, ok := obj["containers"].([]any)
		if !ok {
			continue
		}
		var milli int64
		for _, c := range containers {
			cm, ok := c.(map[string]any)
			if !ok {
				continue
			}
			usage, ok := cm["usage"].(map[string]any)
			if !ok {
				continue
			}
			cpuStr, _ := usage["cpu"].(string)
			milli += parsePodCPU(cpuStr)
		}
		out = append(out, nsPodMetrics{instance: inst, cpuMilli: milli})
	}
	return out
}

type podMetricsCtxKey struct{}

type podMetricsSource struct {
	lookup func(ns string) ([]unstructured.Unstructured, bool)
	mu     sync.Mutex
	byNS   map[string][]nsPodMetrics
}

func (p *podMetricsSource) get(ns string) []nsPodMetrics {
	p.mu.Lock()
	defer p.mu.Unlock()
	if pods, ok := p.byNS[ns]; ok {
		return pods
	}
	var pods []nsPodMetrics
	if items, ok := p.lookup(ns); ok {
		pods = podMetricsOf(items)
	}
	p.byNS[ns] = pods
	return pods
}

// WithPodMetrics makes describes under ctx read CPU usage from lookup
// (one namespace's metrics.k8s.io pods) instead of listing each namespace
// themselves.
func WithPodMetrics(ctx context.Context, lookup func(ns string) ([]unstructured.Unstructured, bool)) context.Context {
	return context.WithValue(ctx, podMetricsCtxKey{}, &podMetricsSource{lookup: lookup, byNS: map[string][]nsPodMetrics{}})
}

const nsMetricsTTL = 5 * time.Second

func (s *Service) storeNsMetrics(ns string, pods []nsPodMetrics) {
	now := time.Now()
	s.metricsCacheMu.Lock()
	defer s.metricsCacheMu.Unlock()
	if s.metricsCache == nil {
		s.metricsCache = map[string]nsMetricsEntry{}
	}
	for k, e := range s.metricsCache {
		if now.Sub(e.at) >= nsMetricsTTL {
			delete(s.metricsCache, k)
		}
	}
	s.metricsCache[ns] = nsMetricsEntry{at: now, pods: pods}
}

// parsePodCPU mirrors the helper in handlers/kubernetes.go but lives
// here too so the projects package doesn't import http handlers.
// k8s quantity formats: nNN, uNN, mNN, plain cores (decimal).
func parsePodCPU(s string) int64 {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	if strings.HasSuffix(s, "n") {
		n, _ := strconv.ParseInt(strings.TrimSuffix(s, "n"), 10, 64)
		return n / 1_000_000
	}
	if strings.HasSuffix(s, "u") {
		n, _ := strconv.ParseInt(strings.TrimSuffix(s, "u"), 10, 64)
		return n / 1_000
	}
	if strings.HasSuffix(s, "m") {
		n, _ := strconv.ParseInt(strings.TrimSuffix(s, "m"), 10, 64)
		return n
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		return int64(f * 1000)
	}
	return 0
}

// populateLiveStatus reads the Deployment that backs the env and
// writes runtime fields (replicas ready/desired, phase, ready) onto
// env.status. The env CR itself doesn't carry a status writer yet,
// so without this the canvas card just shows UNKNOWN forever even
// when pods are clearly running. Best-effort: any kube error → leave
// the existing status alone.
//
// svcByName is an optional map of FQN → service CR pre-fetched by the
// caller. When provided, the autoscale ceiling lookup is a map read
// instead of a per-env kube Get — that's the difference between
// O(envs) and O(1) kube round-trips on the projects index page.
// Pass nil when there's no map handy; populateLiveStatus falls back
// to a fresh GetKusoService.
func (s *Service) populateLiveStatus(ctx context.Context, ns string, e *kube.KusoEnvironment, svcByName map[string]*kube.KusoService) {
	if e.Status == nil {
		e.Status = map[string]any{}
	}
	// Tests use a fake Service with only a Dynamic client; without
	// this guard every Describe-style test panics on the typed
	// Clientset call. Real runtime always has both wired.
	if s.Kube == nil || s.Kube.Clientset == nil {
		return
	}
	// Prefer the Deployment informer cache — every Describe used to
	// do an O(envs) live Get. Before the informer has synced a miss falls
	// back to a live Get; after, it means there is no Deployment (yet).
	dep, ok := s.Kube.Cache.GetDeployment(ns, e.Name)
	if !ok && s.Kube.Cache.DeploymentsSynced() {
		return
	}
	if !ok {
		var err error
		dep, err = s.Kube.Clientset.AppsV1().Deployments(ns).Get(ctx, e.Name, metav1.GetOptions{})
		if err != nil {
			return
		}
	}
	desired := int32(0)
	if dep.Spec.Replicas != nil {
		desired = *dep.Spec.Replicas
	}
	ready := dep.Status.ReadyReplicas
	// `max` for the canvas badge: prefer the service's autoscale
	// ceiling so the user sees N/max even when only `desired` are
	// currently scheduled. Fall back to desired when no autoscale
	// is configured.
	max := desired
	scaleMax := s.lookupServiceScaleMax(ctx, ns, e.Spec.Service, svcByName)
	if scaleMax > 0 {
		max = int32(scaleMax)
		if max < desired {
			max = desired
		}
	}
	e.Status["replicas"] = map[string]any{
		"ready":     ready,
		"desired":   desired,
		"max":       max,
		"available": dep.Status.AvailableReplicas,
		"updated":   dep.Status.UpdatedReplicas,
	}
	// When the current ReplicaSet finished rolling out. The controller
	// sets Progressing=NewReplicaSetAvailable once per ReplicaSet, so a
	// config change, image change, rollback or restart moves it while an
	// HPA scale or a wake from sleep doesn't. "Last deploy" reads it.
	// A Deployment held at 0 replicas (no image yet, stopped, asleep)
	// "completes" trivially; that isn't a deploy.
	hasImage := (e.Spec.Image != nil && e.Spec.Image.Repository != "") || (e.Spec.PendingImage != nil && e.Spec.PendingImage.Repository != "")
	if t := rollout.CompletedAt(dep); !t.IsZero() && desired > 0 && hasImage {
		e.Status["rolloutCompletedAt"] = t.UTC().Format(time.RFC3339)
	}
	// Pull a coarse CPU percentage from metrics-server. We sum
	// usage across pods, divide by (replicas * limit) to get a
	// single % the canvas can render. Requests-based denominator
	// would be more honest for autoscale comparison but limits
	// match what users typically configure first.
	if cpuPct, ok := s.aggregateCPUPercent(ctx, ns, e.Name, &dep.Spec); ok {
		e.Status["cpuPct"] = cpuPct
	}
	if _, set := e.Status["phase"]; !set {
		phase, ok := envPhase(desired, ready, dep.Status.UpdatedReplicas, e.Spec.Stopped)
		e.Status["phase"] = phase
		if ok {
			e.Status["ready"] = true
		}
	}
}

// envPhase derives the legacy status.phase / status.ready pair from the
// backing Deployment. ready is true only when every desired replica is.
func envPhase(desired, ready, updated int32, stopped bool) (string, bool) {
	switch {
	case desired == 0 && stopped:
		return "stopped", false
	case desired == 0:
		return "sleeping", false
	case ready == desired:
		return "active", true
	case updated < desired, ready == 0:
		return "deploying", false
	default:
		return "degraded", false
	}
}

// lookupServiceScaleMax returns the configured autoscale ceiling for
// `<project>-<service>` (the FQN form stored in env.spec.service). When
// the caller already pre-fetched the service map (Describe), we read
// it directly. Otherwise, fall back to a per-env GetKusoService —
// expensive at scale but correct. Returns 0 when no autoscale is set
// or the service can't be found.
func (s *Service) lookupServiceScaleMax(ctx context.Context, ns, serviceFQN string, svcByName map[string]*kube.KusoService) int {
	if svc, ok := svcByName[serviceFQN]; ok {
		if svc != nil && svc.Spec.Scale != nil {
			return svc.Spec.Scale.Max
		}
		return 0
	}
	if svcByName != nil {
		// Caller passed a map but the service isn't there — likely a
		// stale env or a label mismatch. Don't fall back to a kube
		// Get; the caller already paid for the list and a per-env
		// kube round-trip would defeat the optimization.
		return 0
	}
	if s.Kube == nil {
		return 0
	}
	svc, err := s.Kube.GetKusoService(ctx, ns, serviceFQN)
	if err != nil || svc.Spec.Scale == nil {
		return 0
	}
	return svc.Spec.Scale.Max
}

// validatePreviewLabel trims a previews.requireLabel value and refuses one
// no git host could put on a pull request.
func validatePreviewLabel(raw string) (string, error) {
	label := strings.TrimSpace(raw)
	if utf8.RuneCountInString(label) > 50 {
		return "", fmt.Errorf("%w: previews.requireLabel is longer than 50 characters", ErrInvalid)
	}
	if strings.IndexFunc(label, unicode.IsControl) >= 0 {
		return "", fmt.Errorf("%w: previews.requireLabel has a control character", ErrInvalid)
	}
	return label, nil
}
