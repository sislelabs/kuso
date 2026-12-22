// Package projects env_groups.go: project-level environment grouping.
//
// An "environment" in user-facing terms (production, staging, preview-pr-N)
// spans every service in the project. Today's data model keeps one
// KusoEnvironment CR per (service, env), grouped by the
// `kuso.sislelabs.com/env=<name>` label. This file is the project-level
// API on top of that:
//
//   - ListEnvGroups: enumerate every distinct env-name in the project
//   - CreateEnvGroup: clone every service + (per-policy) addons + env
//     CRs into a sibling group. Powers the "+ New environment" UI flow.
//   - DeleteEnvGroup: cascading teardown of every cloned service /
//     addon / env in the group.
//
// Why "no separate KusoEnvGroup CRD": the only data the group needs to
// remember is its name + addon-policy decisions, and those live on
// the cloned KusoEnvironment CRs themselves (one carries the policy
// summary in an annotation; the others all label-match on the group
// name). Avoids a CRD bump and keeps the existing operator
// untouched.
package projects

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	"kuso/server/internal/addonop"
	addonspkg "kuso/server/internal/addons"
	"kuso/server/internal/config"
	"kuso/server/internal/crons"
	"kuso/server/internal/kube"
)

// envGroupNameRE matches valid env-group names: lowercase letters,
// digits, dashes; ≤32 chars; must start + end with alphanum. Same
// rules as the legacy CreateEnvRequest used.
var envGroupNameRE = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,30}[a-z0-9])?$`)

// reservedEnvGroupNames lists names users can't pick. "production" is
// the implicit default (auto-created with the project); preview-pr-*
// is webhook-driven.
var reservedEnvGroupNames = map[string]string{
	"production": "production is created automatically when the first service is added",
	"":           "name required",
}

// AddonPolicy is "fresh" or "shared", determining whether a new env
// gets its own copy of an addon (fresh) or just inherits production's
// existing one (shared via env-var ref).
type AddonPolicy string

const (
	AddonFresh  AddonPolicy = "fresh"
	AddonShared AddonPolicy = "shared"
)

// CreateEnvGroupRequest is the body of POST /api/projects/{p}/envs.
type CreateEnvGroupRequest struct {
	// Name of the new env group, e.g. "staging" or "client-demo".
	Name string `json:"name"`
	// AddonPolicy keyed by short addon name (the user-friendly name,
	// not the FQ "<project>-<addon>" CR name). Missing addons default
	// to "fresh" so a typo or an addon added later doesn't silently
	// share production data.
	AddonPolicy map[string]AddonPolicy `json:"addonPolicy,omitempty"`
	// SharedKeys is "inherit" (default: each clone keeps its source's
	// project shared-secret subscriptions, with production's values) or
	// "none" (clones subscribe to no shared keys; give them their own
	// values with `kuso secret set --env`).
	SharedKeys string `json:"sharedKeys,omitempty"`
	// S3ReadWrite lets the group's envs write the production buckets of
	// s3 addons it shares (policy shared). Default: read-only (BLOB-R9).
	S3ReadWrite bool `json:"s3ReadWrite,omitempty"`
	// ReadSecrets: the caller may read the project's secret values. Without
	// it the group gets none of production's: managed-secret keys holding
	// production's value are left empty and shared keys aren't inherited.
	ReadSecrets bool `json:"-"`
}

const (
	SharedKeysInherit = "inherit"
	SharedKeysNone    = "none"
)

// EnvGroupSummary is what the API returns for list / detail endpoints.
type EnvGroupSummary struct {
	Name        string                 `json:"name"`
	Project     string                 `json:"project"`
	Kind        string                 `json:"kind"` // "production" | "preview" | "custom"
	Services    []string               `json:"services"`
	Addons      []string               `json:"addons"`
	AddonPolicy map[string]AddonPolicy `json:"addonPolicy,omitempty"`
	CreatedAt   string                 `json:"createdAt,omitempty"`
	// RewrittenEnvVars ("<clone-svc>: KEY") lists literals CreateEnvGroup
	// retargeted from a sibling's production URL to its clone in the group.
	// Only set on create.
	RewrittenEnvVars []string `json:"rewrittenEnvVars,omitempty"`
	// Warnings lists literals that still name a host under the project's
	// domain that isn't any service's production host, so they couldn't be
	// mapped and may still reach production. Only set on create.
	Warnings []string `json:"warnings"`
	// Operation is the create or delete under way, or the last one for an
	// hour after it ended.
	Operation *EnvGroupOperation `json:"operation,omitempty"`
	// Seeds are the group's databases copied from another environment's:
	// the copy runs in the background after the environment is created.
	Seeds []EnvSeed `json:"seeds,omitempty"`
}

// EnvSeed is one database copy into an environment's database.
type EnvSeed struct {
	Addon string `json:"addon"`
	// State is running, succeeded or failed.
	State    string `json:"state"`
	Reason   string `json:"reason,omitempty"`
	SeededAt string `json:"seededAt,omitempty"`
}

// labelEnv constant lives in projects.go (kuso.sislelabs.com/env).
// labelProject too.

// envGroupAddonPolicyAnnotation stores the JSON-encoded policy map on
// the canonical "anchor" env CR for a group (the first cloned service's
// env). Lets DELETE roll back fresh-addon creates correctly.
const envGroupAddonPolicyAnnotation = "kuso.sislelabs.com/env-group-addon-policy"

// envGroupAnchorAnnotation marks the env CR whose annotations carry
// the group-level metadata (addon policy, created-at). Avoids
// duplicating the policy across every cloned env.
const envGroupAnchorAnnotation = "kuso.sislelabs.com/env-group-anchor"

// envGroupKindAnnotation is "custom" for user-created envs; preview
// envs already carry their own kind via spec.kind. Helps the listing
// UI distinguish "client demo" custom envs from PR-driven previews.
const envGroupKindAnnotation = "kuso.sislelabs.com/env-group-kind"

// ListEnvGroups returns every env-group in the project, grouped by the
// kuso.sislelabs.com/env label on the per-service env CRs.
//
// Production is always returned (even for projects with zero services
// — UI shows it as the default landing) so the env switcher never
// renders empty.
func (s *Service) ListEnvGroups(ctx context.Context, project string) ([]EnvGroupSummary, error) {
	byName, err := s.envGroups(ctx, project)
	if err != nil {
		return nil, err
	}
	out := make([]EnvGroupSummary, 0, len(byName))
	for _, g := range byName {
		// A failed create left nothing to list.
		if len(g.Services) == 0 && len(g.Addons) == 0 && g.Operation != nil && g.Operation.State != OpRunning {
			continue
		}
		out = append(out, *g)
	}
	// Production first, then alphabetical. Preview envs sort to the end
	// because they come and go and shouldn't dominate the list.
	sortGroups(out)
	return out, nil
}

func (s *Service) envGroups(ctx context.Context, project string) (map[string]*EnvGroupSummary, error) {
	// Labels + annotations only: skip the live-status enrichment (a
	// Deployment read, metrics and a service lookup per env) that
	// listEnvsForProject pays. Polled every 10s on every project page.
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return nil, err
	}
	envs, err := s.Kube.ListKusoEnvironmentsByLabels(ctx, ns, map[string]string{labelProject: project})
	if err != nil {
		return nil, err
	}
	addons, err := s.Kube.ListProjectAddons(ctx, s.namespaceForOrHome(ctx, project), project)
	if err != nil {
		// Best-effort: if addon listing fails, return groups without
		// the addon column. Better than 500 on the entire endpoint.
		slog.Warn("list env groups: addon listing failed; returning groups without addons",
			"project", project, "err", err)
		addons = nil
	}

	type groupAcc struct {
		services    map[string]struct{}
		addons      map[string]struct{}
		seeds       []EnvSeed
		policy      map[string]AddonPolicy
		kind        string
		createdAt   string
		anchorFound bool
	}
	groups := map[string]*groupAcc{}
	mk := func(name string) *groupAcc {
		if g, ok := groups[name]; ok {
			return g
		}
		g := &groupAcc{
			services: map[string]struct{}{},
			addons:   map[string]struct{}{},
			policy:   map[string]AddonPolicy{},
		}
		groups[name] = g
		return g
	}

	// Walk every env CR; bucket by labelEnv. Read the anchor annotation
	// to recover the policy + kind on whichever env carries it.
	// A service in the recycle bin is marked on its CR only; its envs
	// would otherwise still count as running in their group.
	binned := map[string]bool{}
	if svcs, err := s.Kube.ListProjectServices(ctx, ns, project); err == nil {
		for i := range svcs {
			if kube.InBin(svcs[i].Annotations) {
				binned[svcs[i].Name] = true
			}
		}
	}
	for i := range envs {
		e := envs[i]
		groupName := e.Labels[labelEnv]
		if groupName == "" || groupName != "production" && kube.InBin(e.Annotations) || binned[e.Spec.Service] {
			continue
		}
		g := mk(groupName)
		// Service short name. Service CR is "<project>-<short>".
		svcShort := strings.TrimPrefix(e.Spec.Service, project+"-")
		if svcShort == "" {
			svcShort = e.Spec.Service
		}
		g.services[svcShort] = struct{}{}

		if g.kind == "" {
			switch e.Spec.Kind {
			case "preview":
				g.kind = "preview"
			default:
				if v := e.Annotations[envGroupKindAnnotation]; v != "" {
					g.kind = v
				} else if groupName == "production" {
					g.kind = "production"
				} else {
					g.kind = "custom"
				}
			}
		}

		if !g.anchorFound && e.Annotations[envGroupAnchorAnnotation] == "true" {
			g.anchorFound = true
			if e.CreationTimestamp.Time.IsZero() {
				g.createdAt = ""
			} else {
				g.createdAt = e.CreationTimestamp.UTC().Format(time.RFC3339)
			}
			if raw := e.Annotations[envGroupAddonPolicyAnnotation]; raw != "" {
				_ = json.Unmarshal([]byte(raw), &g.policy)
			}
		}
	}

	// Cross-reference addons: each addon belongs to a group based on
	// its `kuso.sislelabs.com/env` label. Addons without that label
	// belong to production (legacy + the default). Filter by project
	// label first since the kuso namespace is the default home for
	// every project's addons — without the filter we'd surface
	// bikeshop-postgres under demo's env-group listing.
	for i := range addons {
		a := addons[i]
		if a.Labels[labelProject] != project {
			continue
		}
		short := strings.TrimPrefix(a.Name, project+"-")
		if short == "" {
			short = a.Name
		}
		groupName := a.Labels[labelEnv]
		if groupName == "" {
			groupName = "production"
		}
		if groupName != "production" && kube.InBin(a.Annotations) {
			continue
		}
		g := mk(groupName)
		g.addons[short] = struct{}{}
		if state, reason := kube.SeedStateOf(a.Annotations); state != "" {
			g.seeds = append(g.seeds, EnvSeed{Addon: short, State: state, Reason: reason, SeededAt: a.Annotations[kube.AnnSeededAt]})
		}
	}

	// Production is implicit even on a fresh project.
	if _, ok := groups["production"]; !ok {
		mk("production").kind = "production"
	}

	byName := make(map[string]*EnvGroupSummary, len(groups))
	for name, g := range groups {
		sum := &EnvGroupSummary{
			Name:        name,
			Project:     project,
			Kind:        g.kind,
			Services:    setToSorted(g.services),
			Addons:      setToSorted(g.addons),
			AddonPolicy: g.policy,
			CreatedAt:   g.createdAt,
			Warnings:    []string{},
			Seeds:       g.seeds,
		}
		if sum.Kind == "" {
			if name == "production" {
				sum.Kind = "production"
			} else {
				sum.Kind = "custom"
			}
		}
		byName[name] = sum
	}
	s.withEnvGroupOps(ctx, project, byName)
	return byName, nil
}

// GetEnvGroup is the detail variant. Same shape, single name.
func (s *Service) GetEnvGroup(ctx context.Context, project, name string) (*EnvGroupSummary, error) {
	groups, err := s.envGroups(ctx, project)
	if err != nil {
		return nil, err
	}
	if g := groups[name]; g != nil {
		return g, nil
	}
	return nil, ErrNotFound
}

// CreateEnvGroup is the meat. Creates a new env-group by:
//  1. validating the name
//  2. listing every service + every addon in the project
//  3. cloning each addon for which policy=fresh into "<project>-<addon>-<env>"
//  4. cloning each service into "<project>-<service>-<env>" with its own
//     KusoEnvironment CR (env-vars rewritten so addon refs point at the
//     fresh clone or stay shared per policy)
//  5. stamping the addon-policy + kind annotations on the FIRST cloned
//     env CR (the "anchor") so DELETE can roll back fresh-addon creates
//
// Returns the summary of the newly-created group. On any partial-clone
// failure we attempt to roll back what we created; what stayed is in the
// error.
//
// It outlives ctx: a caller whose ctx ends first gets ErrOperationPending and
// follows the group's Operation.
func (s *Service) CreateEnvGroup(ctx context.Context, project string, req CreateEnvGroupRequest) (*EnvGroupSummary, error) {
	return detach(ctx, "env-group-create", func(ctx context.Context) (*EnvGroupSummary, error) {
		return s.createEnvGroup(ctx, project, req, nil)
	})
}

// createEnvGroup is CreateEnvGroup. resume is the operation to take up where
// the server that ran it died.
func (s *Service) createEnvGroup(outer context.Context, project string, req CreateEnvGroupRequest, resume *envGroupOp) (out *EnvGroupSummary, rerr error) {
	ctx := outer
	if err := validateEnvGroupRequest(req); err != nil {
		return nil, err
	}
	// Everything it writes is a copy of what the project has.
	ctx = kube.WithServerValues(ctx)

	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return nil, err
	}

	ctx, done, err := s.lockEnv(ctx, ns, envGroupLock(project, req.Name), "environment create")
	if err != nil {
		if resume != nil && errors.Is(err, addonop.ErrBusy) {
			return nil, errOpElsewhere
		}
		return nil, err
	}
	defer done()

	made := map[schema.GroupVersionResource]map[string]*unstructured.Unstructured{}
	started := false
	if resume != nil {
		req.ReadSecrets = resume.ReadSecrets
		if err := s.takeUpEnvGroupOp(ctx, project, req.Name, resume); err != nil {
			return nil, err
		}
		defer func() {
			if rerr != nil && !started {
				s.resumeRefused(ctx, ns, project, req.Name, resume, rerr)
			}
		}()
		for _, gvr := range []schema.GroupVersionResource{kube.GVRAddons, kube.GVRServices, kube.GVREnvironments, kube.GVRCrons} {
			if made[gvr], err = s.opObjects(ctx, gvr, ns, project, req.Name, resume.ID); err != nil {
				return nil, err
			}
		}
	} else if existing, _ := s.GetEnvGroup(ctx, project, req.Name); existing != nil && (len(existing.Services) > 0 || len(existing.Addons) > 0) {
		// Conflict if any env-group of this name already exists.
		return nil, fmt.Errorf("%w: env %q already exists in project %s; to give a service added since a copy in it, run `kuso environment add %s <service> %s --branch <branch>`", ErrConflict, req.Name, project, project, req.Name)
	}

	proj, err := s.Kube.GetKusoProject(ctx, s.Namespace, project)
	if err != nil {
		return nil, fmt.Errorf("get project: %w", err)
	}

	allServices, err := s.listServicesForProject(ctx, project)
	if err != nil {
		return nil, err
	}
	services, err := productionServices(allServices)
	if err != nil {
		return nil, err
	}
	// A failed list must not read as "project has no addons": every addon
	// would then be absent from the policy map and the clones would keep
	// pointing at production's conns.
	addons, err := s.Kube.ListProjectAddons(ctx, ns, project)
	if err != nil {
		return nil, fmt.Errorf("list addons: %w", err)
	}
	prodAddons, restoredConn := productionAddons(addons, services, project)

	policy, err := envGroupAddonPolicy(req, prodAddons, project)
	if err != nil {
		return nil, err
	}

	if err := s.preflightEnvGroup(ctx, ns, project, req.Name, proj.Spec.BaseDomain, services, prodAddons, policy, made); err != nil {
		return nil, err
	}

	// Service crons are cloned with their service; a failed list would
	// silently create the group without them.
	allCrons, err := s.Kube.ListProjectCrons(ctx, ns, project)
	if err != nil {
		return nil, fmt.Errorf("list crons: %w", err)
	}
	cronsBySvc := map[string][]kube.KusoCron{}
	for i := range services {
		short := strings.TrimPrefix(services[i].Name, project+"-")
		for _, c := range serviceCronsFor(allCrons, project, services[i].Name) {
			name := crons.CRName(project, short+"-"+req.Name, cronShortName(&c))
			if err := kube.ValidateReleaseName(name); err != nil {
				return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
			}
			if made[kube.GVRCrons][name] == nil {
				if err := s.checkReleaseNameFree(ctx, ns, name); err != nil {
					return nil, err
				}
			}
			cronsBySvc[services[i].Name] = append(cronsBySvc[services[i].Name], c)
		}
	}

	started = true
	op := resume
	if op == nil {
		op = newEnvGroupOp(EnvGroupOpCreate, len(services))
		op.Request, op.ReadSecrets = &req, req.ReadSecrets
		if err := s.saveEnvGroupOp(ctx, project, req.Name, op); err != nil {
			return nil, err
		}
	}
	defer func() {
		switch {
		case rerr == nil:
			op.Rewritten, op.Warnings = out.RewrittenEnvVars, out.Warnings
			s.finishEnvGroupOp(ctx, project, req.Name, op, nil)
		case ctx.Err() != nil && outer.Err() == nil:
			// The lock is lost: whoever has it finishes this.
		default:
			s.finishEnvGroupOp(ctx, project, req.Name, op, rerr)
		}
	}()
	// failCreate wraps a create-step failure with any rollback failures so
	// neither is swallowed. errors.Join keeps errors.Is working on the
	// original cause (the HTTP fail() mapping still sees ErrInvalid etc.).
	failCreate := func(cause error) error {
		if ctx.Err() != nil && outer.Err() == nil {
			return cause
		}
		if rberr := s.rollbackEnvGroup(ctx, ns, project, req.Name, op.ID); rberr != nil {
			return errors.Join(cause, fmt.Errorf("rollback incomplete, orphans left behind: %w", rberr))
		}
		return cause
	}

	// 1) Clone fresh addons. Conn-secret name pattern stays
	// "<addon-CR-name>-conn"; the chart's lookup-and-reuse pattern
	// generates a fresh password.
	freshAddonRename, err := s.cloneFreshAddons(ctx, ns, project, req.Name, op.ID, prodAddons, policy, made)
	if err != nil {
		return nil, failCreate(err)
	}

	// 2) Clone services + create their envs.
	// Candidate conn-secrets: shared addons use the production conn secret;
	// fresh addons use the new <project>-<addon>-<env>-conn secret. Each
	// cloned service then mounts only what its source subscribes to.
	var sharedConn, projectAddonConns []string
	if s.AddonConnSecrets != nil {
		if all, _ := s.AddonConnSecrets(ctx, project); len(all) > 0 {
			projectAddonConns = all
			for _, sec := range all {
				// sec is "<project>-<addon>-conn". Recover short.
				trimmed := strings.TrimSuffix(strings.TrimPrefix(sec, project+"-"), "-conn")
				if trimmed == "" {
					sharedConn = append(sharedConn, sec)
					continue
				}
				if policy[trimmed] == AddonShared {
					sharedConn = append(sharedConn, sec)
				}
			}
		}
	}
	// freshAddonRename is the authoritative source->clone pair (recorded
	// while the source addon was in hand). Sorted: envFrom order decides
	// which secret wins a duplicate key.
	freshConns := make([]string, 0, len(freshAddonRename))
	freshConnByOrigin := make(map[string]string, len(freshAddonRename))
	for srcShort, freshShort := range freshAddonRename {
		clone := fmt.Sprintf("%s-%s-conn", project, freshShort)
		freshConns = append(freshConns, clone)
		freshConnByOrigin[fmt.Sprintf("%s-%s-conn", project, srcShort)] = clone
	}
	sort.Strings(freshConns)
	var releaseEnvs []*kube.KusoEnvironment
	// Shared production buckets are mounted read-only unless the caller
	// opted into read-write; fresh ones are the group's own copies.
	var s3ReadOnly map[string]string
	if !req.S3ReadWrite {
		var shared []kube.KusoAddon
		for _, a := range prodAddons {
			if policy[strings.TrimPrefix(a.Name, project+"-")] == AddonShared {
				shared = append(shared, a)
			}
		}
		s3ReadOnly = addonspkg.ReadOnlyS3Swaps(shared)
	}

	// Anchor: the first env CR we create carries the group-level
	// annotations. Picks the alphabetically-first service so the same
	// env CR is the anchor across re-runs (handy for diffing).
	ordered := make([]envGroupSvc, 0, len(services))
	for i := range services {
		short := strings.TrimPrefix(services[i].Name, project+"-")
		if short == "" {
			short = services[i].Name
		}
		ordered = append(ordered, envGroupSvc{short: short, fqn: services[i].Name, svc: &services[i]})
	}
	sortByShort(ordered)
	// Copying addons can take minutes; clone what each service is now.
	for i := range ordered {
		live, err := s.Kube.GetKusoService(ctx, ns, ordered[i].fqn)
		if err != nil {
			return nil, failCreate(fmt.Errorf("re-read service %s: %w", ordered[i].short, err))
		}
		ordered[i].svc = live
	}

	// Sibling rename map: every service we're about to clone,
	// short → short-<env>. Used by rewriteEnvVarsForGroup to
	// retarget API_BASE-style refs at the cloned sibling instead of
	// production. Services NOT being cloned are absent from the map
	// so their refs stay pointing at production (cross-env coupling).
	siblingRename := map[string]string{}
	for _, item := range ordered {
		siblingRename[item.short] = item.short + "-" + req.Name
	}
	// Prod-host → clone-host map, exact hosts only. A sibling's production
	// URL (auto host, extra hosts, custom domains) in a literal is retargeted
	// at that sibling's clone host so e.g. web-qa's API_BASE stops pointing
	// at production api. Custom domains map to the clone's auto host too:
	// clones never inherit custom domains.
	prodHosts, cloneHosts := s.envGroupHostMap(ctx, ns, project, proj.Spec.BaseDomain, req.Name, ordered)
	domainSuffix := projectDomainSuffix(project, proj.Spec.BaseDomain)
	var rewrittenKeys, hostWarnings []string
	// literalNotes reports a literal's rewrite and any project-domain host
	// left in it that maps to no clone. Warnings name the host, never the
	// value: managed-secret values are copied through here too.
	literalNotes := func(svcShort, key, before, after string) (rewritten, warnings []string) {
		if after != before {
			rewritten = append(rewritten, svcShort+": "+key)
		}
		for _, h := range unmappedProjectHosts(after, domainSuffix, cloneHosts) {
			warnings = append(warnings, fmt.Sprintf(
				"%s: %s still points at %s, which is under the project domain but isn't a production host of any service in this project; check it doesn't reach production",
				svcShort, key, h))
		}
		return rewritten, warnings
	}

	for idx, item := range ordered {
		newSvcShort := item.short + "-" + req.Name
		newSvcCR := fmt.Sprintf("%s-%s", project, newSvcShort)

		// Rewrite envVars: fresh-addon secret refs + sibling-service
		// URLs both retargeted at the new env-group's clones. We
		// apply the rewrite to both the cloned KusoService.spec
		// AND the cloned KusoEnvironment.spec — they're stored
		// separately, and the canvas's edge-resolution logic reads
		// the SERVICE spec.envVars to draw inter-service edges.
		// Pre-fix only the env CR carried the rewritten URLs, so
		// the canvas couldn't trace web → api in non-prod envs.
		newEnvVars := rewriteEnvVarsForGroup(
			item.svc.Spec.EnvVars,
			project,
			freshAddonRename,
			siblingRename,
			prodHosts,
			req.Name,
		)
		for i, src := range item.svc.Spec.EnvVars {
			if src.ValueFrom == nil {
				rw, warn := literalNotes(newSvcShort, src.Name, src.Value, newEnvVars[i].Value)
				rewrittenKeys, hostWarnings = append(rewrittenKeys, rw...), append(hostWarnings, warn...)
			}
		}

		// Addon + shared-secret mounts for THIS service, gated by the source
		// service's subscriptions exactly like AddEnvironment (nil = legacy
		// mount-all for both).
		subs := item.svc.Spec.SubscribedAddons
		svcEnvFrom := append(append([]string{}, sharedConn...), subscribedClones(freshConns, freshConnByOrigin, subs, project)...)
		if subs == nil {
			for conn := range restoredConn {
				svcEnvFrom = slices.DeleteFunc(svcEnvFrom, func(n string) bool { return n == conn || n == freshConnByOrigin[conn] })
			}
		}
		svcEnvFrom = append(svcEnvFrom, kube.SharedSecretNames(project)...)
		if subs != nil {
			svcEnvFrom = filterEnvFromForSubscription(svcEnvFrom, subs, projectAddonConns, project)
		}
		envEnvVars := newEnvVars
		sharedKeys := item.svc.Spec.SharedEnvKeys
		if req.SharedKeys == SharedKeysNone {
			sharedKeys = []string{}
		} else if inherited := s.inheritedSharedKeys(ctx, ns, project, sharedKeys); len(inherited) > 0 && !req.ReadSecrets {
			sharedKeys = []string{}
			hostWarnings = append(hostWarnings, fmt.Sprintf("%s: %d project shared secret(s) not inherited (%s): inheriting production's values needs a project admin; give the group its own with `kuso secret set %s %s KEY - --force`, or ask a project admin to subscribe it",
				newSvcShort, len(inherited), strings.Join(inherited, ", "), project, newSvcShort))
		} else if len(inherited) > 0 {
			// ISO-3: these carry production's live value into the group and
			// were the one inheritance the create output never mentioned.
			hostWarnings = append(hostWarnings, fmt.Sprintf("%s: %d project shared secret(s) inherited with production's value (%s); give the group its own with `kuso secret set %s %s KEY - --force`, or create the group with shared keys off",
				newSvcShort, len(inherited), strings.Join(inherited, ", "), project, newSvcShort))
		}
		if sharedKeys != nil {
			merged, pruned, err := s.resolveSharedEnvKeysForEnv(ctx, ns, project, sharedKeys, newEnvVars, nil, svcEnvFrom, nil)
			if err != nil {
				return nil, failCreate(fmt.Errorf("resolve shared env keys for %s: %w", item.short, err))
			}
			envEnvVars, svcEnvFrom = merged, pruned
		}
		if len(s3ReadOnly) > 0 {
			svcEnvFrom = addonspkg.SwapToReadOnlyS3(svcEnvFrom, s3ReadOnly, nil)
			envEnvVars = rescopeAddonConnRefsByOrigin(envEnvVars, s3ReadOnly)
		}
		// Named "<project>-<service>-production" (productionEnvName).
		prodEnv, err := s.Kube.GetKusoEnvironment(ctx, ns, item.fqn+"-production")
		if err != nil {
			prodEnv = nil
		}
		svcEnvFrom = orderLikeProduction(prodEnv, svcEnvFrom, freshConnByOrigin)

		// Clone the KusoService with the rewritten envVars. Branch
		// defaults to whatever production has — user retunes per-
		// service after create.
		clonedSpec := cloneServiceSpec(item.svc.Spec, project, req.Name)
		clonedSpec.EnvVars = newEnvVars
		clonedSpec.SharedEnvKeys = sharedKeys
		for i, f := range clonedSpec.Files {
			next, _ := rewriteProdHosts(f.Content, prodHosts)
			rw, warn := literalNotes(newSvcShort, f.Path, f.Content, next)
			rewrittenKeys, hostWarnings = append(rewrittenKeys, rw...), append(hostWarnings, warn...)
			clonedSpec.Files[i].Content = next
		}
		// A worker whose image source is cloned too must follow the clone;
		// left verbatim, every PRODUCTION build of the source got promoted
		// onto this group's worker.
		if dst, ok := siblingRename[strings.TrimPrefix(clonedSpec.FromService, project+"-")]; ok {
			clonedSpec.FromService = dst
		}
		svcClone := &kube.KusoService{
			ObjectMeta: metav1.ObjectMeta{
				Name: newSvcCR,
				Labels: map[string]string{
					labelProject: project,
					labelEnv:     req.Name,
					// Every service carries the service label; the canvas +
					// resolvers scope nodes by it. Omitting it (the bug)
					// left the cloned service unscoped, so it leaked into the
					// PRODUCTION canvas as a duplicate node. Stamp the clone's
					// own short name (matches the env CR's service label).
					labelService: newSvcShort,
				},
				Annotations: map[string]string{
					"kuso.sislelabs.com/env-group-source-service": item.fqn,
					annEnvGroupOp: op.ID,
				},
			},
			Spec: clonedSpec,
		}
		var createdClone *kube.KusoService
		if made[kube.GVRServices][newSvcCR] != nil {
			createdClone, err = s.Kube.GetKusoService(ctx, ns, newSvcCR)
		} else {
			createdClone, err = s.Kube.CreateKusoService(ctx, ns, svcClone)
		}
		if err != nil {
			return nil, failCreate(fmt.Errorf("clone service %s: %w", item.short, err))
		}

		secretRewrites, secretWarnings, err := s.seedCloneSecret(ctx, ns, project, item.short, newSvcShort, req, prodHosts, literalNotes)
		if err != nil {
			return nil, failCreate(err)
		}
		rewrittenKeys, hostWarnings = append(rewrittenKeys, secretRewrites...), append(hostWarnings, secretWarnings...)

		// Env CR name follows the production-env pattern:
		// "<svc-clone>-production". Each cloned KusoService has its
		// own KusoEnvironment named after itself + "-production" —
		// the same scheme AddService uses for the canonical prod env.
		// Using newSvcCR alone collided with the KusoService release
		// (helm-operator: "duplicate release name … for chart
		// kusoservice"). Adding the "-production" suffix
		// disambiguates while keeping the chart-side semantics
		// (Kind: "production") identical.
		envCRName := newSvcCR + "-production"
		host := buildEnvHost(proj.Spec.BaseDomain, project, item.short, req.Name)

		// Seed the cloned env with production's currently-deployed
		// image so the helm-operator can render a working Deployment
		// immediately. Without this, spec.image is empty → chart
		// renders ":latest" which kube can't pull → pods sit at
		// InvalidImageName forever, requiring a manual Redeploy.
		var inheritImage *kube.KusoImage
		if prodEnv != nil && prodEnv.Spec.Image != nil && prodEnv.Spec.Image.Repository != "" && prodEnv.Spec.Image.Tag != "" {
			cp := *prodEnv.Spec.Image
			inheritImage = &cp
		}
		port := item.svc.Spec.Port
		if port == 0 {
			port = 8080
		}
		scaleMin := effectiveScaleMin(item.svc)
		anchor := idx == 0
		annot := map[string]string{
			"kuso.sislelabs.com/env-group-source-service": item.fqn,
			annEnvGroupOp: op.ID,
		}
		annot[addonspkg.AnnotationOwnAddons] = "true"
		if len(s3ReadOnly) > 0 {
			annot[addonspkg.AnnotationSharedS3ReadOnly] = "true"
		}
		if anchor {
			annot[envGroupAnchorAnnotation] = "true"
			annot[envGroupKindAnnotation] = "custom"
			if raw, err := json.Marshal(policy); err == nil {
				annot[envGroupAddonPolicyAnnotation] = string(raw)
			}
		}
		envCR := &kube.KusoEnvironment{
			ObjectMeta: metav1.ObjectMeta{
				Name: envCRName,
				Labels: map[string]string{
					labelProject: project,
					// SHORT service name — matches the production-env
					// convention (services_ops.go). propagateChangedToEnvs
					// lists envs by labelService=<short>, so labeling this with
					// the FQN (newSvcCR) silently hid the cloned env from every
					// propagation, freezing its env-vars/scale/etc.
					labelService: newSvcShort,
					labelEnv:     req.Name,
				},
				Annotations: annot,
				// Own the env by the CLONE, not the source production service.
				// Owning it by item.svc meant deleting production GC'd this
				// clone's env (cross-env hazard) while deleting the clone did
				// not (orphan). createdClone carries the UID from Create.
				OwnerReferences: []metav1.OwnerReference{kube.OwnerRefForService(createdClone)},
			},
			Spec: kube.KusoEnvironmentSpec{
				Project:      project,
				Service:      newSvcCR,
				Kind:         "production", // chart-side semantics: "always-on env"
				Branch:       coalesce(item.svc.Spec.Repo).DefaultBranch,
				Port:         port,
				ReplicaCount: intPtr(scaleMin),
				Autoscaling:  autoscalingFromScale(item.svc.Spec.Scale),
				Host:         host,
				// Do NOT inherit the source service's custom domains into the
				// clone. Stamping item.svc.Spec.Domains here made the cloned
				// env claim production's AdditionalHosts/TLSHosts with TLS on —
				// its Ingress then races production for the same host and Let's
				// Encrypt cert (traffic hijack + rate-limit burn). The
				// single-env / preview path NILs these for the same reason
				// (services_ops.go ~L987). Custom domains on a cloned env are
				// an explicit opt-in via `kuso domains add` after creation.
				AdditionalHosts:  nil,
				TLSHosts:         computeTLSHosts(host, nil),
				Internal:         item.svc.Spec.Internal,
				Stopped:          item.svc.Spec.Stopped,
				Sleep:            envSleepFrom(item.svc.Spec.Sleep),
				TLSEnabled:       true,
				ClusterIssuer:    "letsencrypt-prod",
				IngressClassName: "traefik",
				// svcEnvFrom (subscribed addon conns + shared) PLUS the clone's OWN
				// managed secrets, named against newSvcShort so they MATCH the
				// env's service label. RefreshEnvSecrets (fires on every addon
				// add/delete) recomputes envFromSecrets from that label, so the
				// name MUST be <newSvcShort>-secrets — using item.short here
				// would disagree with the label and get dropped on the next
				// addon churn, re-opening the 0/N crash-loop this fix closes.
				// The copyManagedServiceSecret call above seeds that secret.
				//
				// EnvSecretName(project, newSvcShort, req.Name) is CONSISTENT
				// with RefreshEnvSecrets, which recomputes the env-scoped
				// secret name from the env's labels as EnvSecretName(project,
				// live.Labels[LabelService], live.Labels[LabelEnv]) — and this
				// env CR is labeled service=newSvcShort, env=req.Name (see
				// below). newSvcShort already embeds req.Name in the SERVICE
				// segment while EnvSecretName appends req.Name as the ENV
				// segment; both call sites pass the same two args, so the two
				// names match exactly (no mismatch to reconcile).
				EnvFromSecrets: append(svcEnvFrom,
					kube.ServiceSecretName(project, newSvcShort),
					kube.EnvSecretName(project, newSvcShort, req.Name),
				),
				EnvVars:         envEnvVars,
				Image:           inheritImage,
				Placement:       ResolvePlacement(proj.Spec.Placement, item.svc.Spec.Placement),
				Volumes:         kube.VolumesForEnv(item.svc.Spec.Volumes, false),
				Resources:       item.svc.Spec.Resources,
				SecurityContext: item.svc.Spec.SecurityContext,
				RequestLimits:   kube.ResolveRequestLimits(proj.Spec.RequestLimits, item.svc.Spec.RequestLimits),
				Runtime:         item.svc.Spec.Runtime,
				Command:         item.svc.Spec.Command,
				// Service-derived fields below. These were missing from this
				// literal while the two service-owned literals in
				// services_ops.go carried them, so a cloned env silently
				// differed from an equivalent hand-made one until the next
				// save re-ran propagate.go and healed it — an intermittent
				// "the clone was broken until I touched it" bug.
				//
				// PublicEnv is the sharp one: it drives the build-time
				// __KUSO_RUNTIME_<KEY>__ sentinel bake and the pod-start
				// substitution. A cloned env inheriting production's image
				// without it serves literal sentinel strings where the
				// NEXT_PUBLIC_* values belong.
				//
				// Release matters too — without it the clone skips its
				// pre-deploy migration on first deploy.
				PublicEnv:            item.svc.Spec.PublicEnv,
				Healthcheck:          item.svc.Spec.Healthcheck,
				TCPLiveness:          item.svc.Spec.TCPLiveness,
				Release:              item.svc.Spec.Release,
				SnapshotBeforeDeploy: item.svc.Spec.SnapshotBeforeDeploy,
				PrivateEgress:        item.svc.Spec.PrivateEgress,
				PlatformAPIEgress:    item.svc.Spec.PlatformAPIEgress,
				SpreadPolicy:         s.resolveSpreadPolicy(ctx),
				// SharedEnvKeys and SubscribedAddons are the two
				// nil-means-LEGACY-ALLOW-ALL fields. Leaving them unset on a
				// clone is not a cosmetic drop: addons.refreshEnvSecrets
				// gates on `!= nil`, so a nil here reverts the clone to
				// "mount every project addon and inherit every shared key" —
				// re-opening exactly the DATABASE_URL-into-a-public-frontend
				// leak these fields exist to close. Copy them so a clone
				// inherits the source service's subscriptions verbatim, except
				// shared keys an editor's copy doesn't inherit (sharedKeys).
				SharedEnvKeys:    sharedKeys,
				SubscribedAddons: item.svc.Spec.SubscribedAddons,
				// PendingImage is deliberately NOT set here. The other two
				// literals derive it (withholding a runtime=image service's
				// image until its release hook passes), but this clone
				// inherits inheritImage from the SOURCE'S PRODUCTION ENV —
				// an image that has already cleared that gate. Re-withholding
				// it would strand the clone imageless.
			},
		}
		if envCR.Spec.Files, err = s.envFiles(ctx, ns, project, newSvcShort, clonedSpec.Files, envCR); err != nil {
			return nil, failCreate(fmt.Errorf("files of %s: %w", item.short, err))
		}
		var createdEnv *kube.KusoEnvironment
		if made[kube.GVREnvironments][envCRName] != nil {
			createdEnv, err = s.Kube.GetKusoEnvironment(ctx, ns, envCRName)
		} else {
			createdEnv, err = s.Kube.CreateKusoEnvironmentOf(ctx, ns, createdClone, envCR)
		}
		if err != nil {
			return nil, failCreate(fmt.Errorf("clone env for %s: %w", item.short, err))
		}
		for _, src := range cronsBySvc[item.fqn] {
			c := cloneServiceCron(&src, project, newSvcShort, req.Name, createdClone, createdEnv, inheritImage)
			c.Annotations[annEnvGroupOp] = op.ID
			if made[kube.GVRCrons][c.Name] != nil {
				continue
			}
			if _, err := s.Kube.CreateKusoCron(ctx, ns, c); err != nil {
				return nil, failCreate(fmt.Errorf("clone cron %s for %s: %w", src.Name, item.short, err))
			}
		}
		// The inherited image was released against PRODUCTION's database;
		// a fresh clone is empty, so its migrations still have to run.
		if inheritImage != nil && item.svc.Spec.Release != nil && len(item.svc.Spec.Release.Command) > 0 &&
			usesAnyConn(svcEnvFrom, envEnvVars, freshConns) {
			releaseEnvs = append(releaseEnvs, createdEnv)
		}
		s.levelNewEnv(ctx, ns, project, newSvcShort, createdEnv, createdClone.Spec, nil)
	}
	// Only once the whole group exists: a failure above rolls every env back.
	if s.RunEnvRelease != nil {
		for _, e := range releaseEnvs {
			s.RunEnvRelease(e)
		}
	}

	return &EnvGroupSummary{
		Name:        req.Name,
		Project:     project,
		Kind:        "custom",
		Services:    serviceShorts(ordered),
		Addons:      freshAddonShorts(freshAddonRename),
		AddonPolicy: policy,
		CreatedAt:   time.Now().UTC().Format(time.RFC3339),

		RewrittenEnvVars: rewrittenKeys,
		Warnings:         append([]string{}, hostWarnings...),
	}, nil
}

func validateEnvGroupRequest(req CreateEnvGroupRequest) error {
	if reason, ok := reservedEnvGroupNames[req.Name]; ok {
		return fmt.Errorf("%w: %s", ErrInvalid, reason)
	}
	if !envGroupNameRE.MatchString(req.Name) {
		return fmt.Errorf("%w: env name must be lowercase letters/digits/dashes (≤32 chars)", ErrInvalid)
	}
	switch req.SharedKeys {
	case "", SharedKeysInherit, SharedKeysNone:
	default:
		return fmt.Errorf("%w: sharedKeys must be %q or %q", ErrInvalid, SharedKeysInherit, SharedKeysNone)
	}
	for _, prefix := range []string{"pr-", "preview-"} {
		if strings.HasPrefix(req.Name, prefix) {
			return fmt.Errorf("%w: name %q is reserved: the %s prefix is used for PR preview environments", ErrInvalid, req.Name, prefix)
		}
	}
	return nil
}

// productionServices returns the services an env group clones.
// Only mirror services that live in production (no env label or
// env=production). Services already in another env-group don't
// participate in the clone.
func productionServices(allServices []kube.KusoService) ([]kube.KusoService, error) {
	for i := range allServices {
		if beingRenamed(&allServices[i]) {
			return nil, fmt.Errorf("%w: service %s is being renamed; create the environment when that has finished", ErrConflict, allServices[i].Name)
		}
	}
	services := make([]kube.KusoService, 0, len(allServices))
	for i := range allServices {
		if v := allServices[i].Labels[labelEnv]; v != "" && v != "production" || kube.InBin(allServices[i].Annotations) {
			continue
		}
		services = append(services, allServices[i])
	}
	if len(services) == 0 {
		return nil, fmt.Errorf("%w: project has no services to mirror; add a service first", ErrInvalid)
	}
	return services, nil
}

// productionAddons returns the addons an env group clones or shares, and the
// conns of the ones that don't mount by themselves.
// Filter to only THIS project's production addons. Other
// projects' addons share the namespace (kuso namespace is the
// default home for everything); without the project filter we'd
// clone an unrelated project's postgres into our env. Skip
// addons labelled for a different env-group too.
func productionAddons(addons []kube.KusoAddon, services []kube.KusoService, project string) ([]kube.KusoAddon, map[string]bool) {
	var prodAddons []kube.KusoAddon
	restoredConn := map[string]bool{}
	for i := range addons {
		a := addons[i]
		if a.Labels[labelProject] != project {
			continue
		}
		if v := a.Labels[labelEnv]; v != "" && v != "production" {
			continue
		}
		// A binned addon isn't running and is gone once the bin is purged.
		if kube.InBin(a.Annotations) {
			continue
		}
		if !a.AutoMounts() {
			restoredConn[a.Name+"-conn"] = true
			// A copy of another addon publishes its source's keys, so it
			// joins a group only where a service asked for it by name.
			if !wantsAddon(services, project, a.Name) {
				continue
			}
		}
		prodAddons = append(prodAddons, a)
	}
	return prodAddons, restoredConn
}

// envGroupAddonPolicy returns the policy of every addon by short name.
// Default any missing addons in the request to fresh — safer than
// silently sharing production data.
func envGroupAddonPolicy(req CreateEnvGroupRequest, prodAddons []kube.KusoAddon, project string) (map[string]AddonPolicy, error) {
	policy := map[string]AddonPolicy{}
	for k, v := range req.AddonPolicy {
		if v != AddonFresh && v != AddonShared {
			return nil, fmt.Errorf("%w: addon policy must be 'fresh' or 'shared' (got %q for %s)", ErrInvalid, v, k)
		}
		policy[k] = v
	}
	for _, a := range prodAddons {
		short := strings.TrimPrefix(a.Name, project+"-")
		if short == "" {
			short = a.Name
		}
		if _, ok := policy[short]; !ok {
			policy[short] = AddonFresh
		}
	}
	return policy, nil
}

// preflightEnvGroup runs before anything is created: every derived name must fit
// helm's release limit, external addons can't be copied, and a fresh
// clone must not land on data a previous same-named clone left behind.
func (s *Service) preflightEnvGroup(ctx context.Context, ns, project, env, baseDomain string, services []kube.KusoService, prodAddons []kube.KusoAddon, policy map[string]AddonPolicy, made map[schema.GroupVersionResource]map[string]*unstructured.Unstructured) error {
	for _, a := range prodAddons {
		short := strings.TrimPrefix(a.Name, project+"-")
		if short == "" {
			short = a.Name
		}
		if policy[short] != AddonFresh || made[kube.GVRAddons][fmt.Sprintf("%s-%s-%s", project, short, env)] != nil {
			continue
		}
		if a.Spec.External != nil && a.Spec.External.SecretName != "" {
			return fmt.Errorf("%w: addon %q is external — kuso can't make a copy of an externally managed database; set its addon policy to %q to use production's deliberately, or add a native addon for this env", ErrInvalid, short, AddonShared)
		}
		cloneCR := fmt.Sprintf("%s-%s-%s", project, short, env)
		if err := kube.ValidateReleaseName(cloneCR); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalid, err)
		}
		if pvcs, err := s.retainedAddonPVCs(ctx, ns, cloneCR); err != nil {
			return err
		} else if len(pvcs) > 0 {
			return fmt.Errorf("%w: data from a previous addon %s still exists (%s) — pick another env name or delete that data first", ErrConflict, cloneCR, strings.Join(pvcs, ", "))
		}
		// The rest of Add's preflight: a kept CNPG cluster, and for an
		// instance-shared clone a surviving conn Secret or database that
		// ProvisionInstanceAddon would silently re-adopt.
		if s.PreflightEnvAddonClone != nil {
			if err := s.PreflightEnvAddonClone(ctx, project, short+"-"+env, a.Spec.UseInstanceAddon); err != nil {
				if errors.Is(err, addonspkg.ErrConflict) {
					return fmt.Errorf("%w: %w", ErrConflict, err)
				}
				return err
			}
		}
	}
	var hosts []string
	for i := range services {
		short := strings.TrimPrefix(services[i].Name, project+"-")
		if made[kube.GVRServices][fmt.Sprintf("%s-%s-%s", project, short, env)] != nil {
			continue
		}
		if err := kube.ValidateReleaseName(fmt.Sprintf("%s-%s-%s-production", project, short, env)); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalid, err)
		}
		// A custom env "<group>" on this service is CR <p>-<svc>-<group>,
		// the clone service's own name.
		cloneSvc := fmt.Sprintf("%s-%s-%s", project, short, env)
		if err := s.checkReleaseNameFree(ctx, ns, cloneSvc, cloneSvc+"-production"); err != nil {
			return err
		}
		if services[i].Spec.Runtime != "worker" {
			hosts = append(hosts, buildEnvHost(baseDomain, project, short, env))
		}
	}
	if err := s.checkHostsFree(ctx, project, "", hosts...); err != nil {
		return err
	}
	return nil
}

// cloneFreshAddons creates the group's own addons and returns each source's
// short name with its clone's.
func (s *Service) cloneFreshAddons(ctx context.Context, ns, project, env, opID string, prodAddons []kube.KusoAddon, policy map[string]AddonPolicy, made map[schema.GroupVersionResource]map[string]*unstructured.Unstructured) (map[string]string, error) {
	freshAddonRename := map[string]string{} // short → new short name
	for _, a := range prodAddons {
		short := strings.TrimPrefix(a.Name, project+"-")
		if short == "" {
			short = a.Name
		}
		if policy[short] != AddonFresh {
			continue
		}
		newShort := short + "-" + env
		newCRName := fmt.Sprintf("%s-%s", project, newShort)
		clone := &kube.KusoAddon{
			ObjectMeta: metav1.ObjectMeta{
				Name: newCRName,
				Labels: map[string]string{
					labelProject: project,
					labelEnv:     env,
				},
				Annotations: map[string]string{
					"kuso.sislelabs.com/env-group-source-addon": a.Name,
					annEnvGroupOp: opID,
				},
			},
			Spec: a.Spec,
		}
		// Don't carry over the production passwordSecret reference —
		// the chart generates a fresh random password on first
		// install when no ref is set, which is what we want for
		// the cloned env-group (isolated credentials from prod).
		clone.Spec.PasswordSecret = nil
		clone.Spec.Project = project
		// A copy is a single-replica, private, unbacked-up instance: a
		// copied publicTCP port would put a second IngressRouteTCP on
		// production's entrypoint, and HA/backups multiply cost for a
		// non-production env. (External sources were refused above.)
		clone.Spec.PublicTCP = nil
		clone.Spec.HA = false
		clone.Spec.SingleNode = false
		clone.Spec.Backup = nil
		clone.Spec.RestoreFrom = nil
		clone.Spec.External = nil
		if made[kube.GVRAddons][newCRName] == nil {
			if _, err := s.Kube.CreateKusoAddon(ctx, ns, clone); err != nil {
				return nil, fmt.Errorf("clone addon %s: %w", short, err)
			}
		}
		freshAddonRename[short] = newShort
		// Instance-shared addons (spec.useInstanceAddon) are a per-project DB
		// on a shared server, NOT a StatefulSet — the CR alone provisions
		// nothing. CreateKusoAddon above only wrote the CR; unlike addons.Add
		// it does NOT create the per-project DB or the <addon>-conn secret the
		// cloned service's DATABASE_URL secretKeyRef needs. Provision it here.
		// A clone whose DB can't be provisioned must fail loudly rather than
		// leave a broken env (CreateContainerConfigError, 0/N ready).
		if clone.Spec.UseInstanceAddon != "" && s.ProvisionInstanceAddon != nil {
			if err := s.ProvisionInstanceAddon(ctx, project, newShort, clone.Spec.UseInstanceAddon); err != nil {
				return nil, fmt.Errorf("provision instance addon %s: %w", newShort, err)
			}
			// Provision landed the DB/role + conn secret on the shared server;
			// record it so a LATER-step failure's rollback reclaims them.
			patch := fmt.Sprintf(`{"metadata":{"annotations":{%q:"true"}}}`, annEnvGroupDB)
			if _, err := s.Kube.Dynamic.Resource(kube.GVRAddons).Namespace(ns).
				Patch(ctx, newCRName, types.MergePatchType, []byte(patch), metav1.PatchOptions{}); err != nil {
				return nil, fmt.Errorf("mark instance addon %s: %w", newShort, err)
			}
		}
	}
	return freshAddonRename, nil
}

// seedCloneSecret seeds the clone's OWN managed app-config secret by copying the
// source service's <project>-<service>-secrets into
// <project>-<newSvcShort>-secrets. This is load-bearing: the clone
// env is labeled service=<newSvcShort>, and RefreshEnvSecrets
// (fires on every addon add/delete) recomputes envFromSecrets from
// that label — so it will ALWAYS look for <newSvcShort>-secrets. If
// we only mounted the source's <service>-secrets (different name),
// the next addon churn would drop it and re-open the 0/N crash-loop.
// Copying gives staging its own isolated config under the
// label-consistent name. Best-effort: a missing source secret just
// means there's nothing to copy (service had no managed secrets).
func (s *Service) seedCloneSecret(ctx context.Context, ns, project, short, newSvcShort string, req CreateEnvGroupRequest, prodHosts map[string]string, literalNotes func(svcShort, key, before, after string) (rewritten, warnings []string)) (secretRewrites, secretWarnings []string, _ error) {
	var prodValued []string
	// A plain value (env set without --secret) is no secret: it is
	// copied as is and stays out of the production-values warning.
	// A caller who may not read secrets still gets none of them.
	keepProdValue := func(key string, plain bool) bool {
		if !req.ReadSecrets {
			prodValued = append(prodValued, key)
			return false
		}
		if !plain {
			prodValued = append(prodValued, key)
		}
		return true
	}
	rewriteSecretValue := func(key string, val []byte, plain bool) []byte {
		if !utf8.Valid(val) {
			if len(val) > 0 && !keepProdValue(key, plain) {
				return []byte{}
			}
			return val
		}
		out, _ := rewriteProdHosts(string(val), prodHosts)
		if len(val) > 0 && out == string(val) && !keepProdValue(key, plain) {
			return []byte{}
		}
		rw, warn := literalNotes(newSvcShort, key, string(val), out)
		secretRewrites, secretWarnings = append(secretRewrites, rw...), append(secretWarnings, warn...)
		return []byte(out)
	}
	created, err := s.copyManagedServiceSecret(ctx, ns, short, newSvcShort, project, req.Name, rewriteSecretValue)
	if !created {
		secretRewrites, secretWarnings = nil, nil
	} else {
		// The copy keeps production's live values (ISO-1, ISO-9); PR
		// previews based on this group withhold every one of them.
		if len(prodValued) > 0 && !req.ReadSecrets {
			secretWarnings = append(secretWarnings, fmt.Sprintf("%s: %d secret(s) left empty (%s): copying production's values needs a project admin; set each with `kuso secret set %s %s KEY -`, or ask a project admin",
				newSvcShort, len(prodValued), strings.Join(prodValued, ", "), project, newSvcShort))
		} else if len(prodValued) > 0 {
			secretWarnings = append(secretWarnings, fmt.Sprintf("%s: %d secret(s) copied with production's value (%s); give the group its own values, PR previews based on it won't receive these",
				newSvcShort, len(prodValued), strings.Join(prodValued, ", ")))
		}
	}
	if err != nil {
		return nil, nil, fmt.Errorf("copy managed secret for %s: %w", short, err)
	}
	return secretRewrites, secretWarnings, nil
}

// serviceCronsFor returns the kind=service crons attached to serviceFQN.
// Spec.Service holds the FQN; the short form is accepted like
// refreshServiceCrons does.
func serviceCronsFor(all []kube.KusoCron, project, serviceFQN string) []kube.KusoCron {
	short := strings.TrimPrefix(serviceFQN, project+"-")
	var out []kube.KusoCron
	for _, c := range all {
		if c.Spec.Project != project || (c.Spec.Kind != "" && c.Spec.Kind != "service") {
			continue
		}
		if c.Spec.Service != serviceFQN && c.Spec.Service != short {
			continue
		}
		out = append(out, c)
	}
	return out
}

// cronShortName recovers the user-facing cron name from the label crons.Add
// stamps, falling back to stripping "<service-fqn>-" off the CR name.
func cronShortName(c *kube.KusoCron) string {
	if v := c.Labels["kuso.sislelabs.com/cron"]; v != "" {
		return v
	}
	svc := c.Spec.Service
	if !strings.HasPrefix(svc, c.Spec.Project+"-") {
		svc = c.Spec.Project + "-" + svc
	}
	return strings.TrimPrefix(c.Name, svc+"-")
}

// cloneServiceCron copies a production service cron onto the group's clone
// service, the same shape crons.Add would give a cron created on the clone:
// image, secrets, env and placement come from the clone's env, not
// production's, so the job runs against the group's addons.
func cloneServiceCron(src *kube.KusoCron, project, cloneShort, group string, cloneSvc *kube.KusoService, cloneEnv *kube.KusoEnvironment, image *kube.KusoImage) *kube.KusoCron {
	short := cronShortName(src)
	cloneFQN := serviceCRName(project, cloneShort)
	spec := src.Spec
	spec.Project = project
	spec.Service = cloneFQN
	// A pinned cron keeps its pinned tag; a following one follows the clone.
	if !spec.PinImage && image != nil {
		cp := *image
		spec.Image = &cp
	}
	spec.EnvFromSecrets = slices.Clone(cloneEnv.Spec.EnvFromSecrets)
	spec.Env = crons.EnvForCron(cloneEnv.Spec.EnvVars)
	spec.Placement = cloneEnv.Spec.Placement
	spec.PrivateEgress = cloneSvc.Spec.PrivateEgress
	spec.PlatformAPIEgress = cloneSvc.Spec.PlatformAPIEgress
	// The clone runs as the group's env: its pods carry the group's env
	// label, like the clone env's own pods (ISO-3).
	spec.EnvScope = group
	return &kube.KusoCron{
		ObjectMeta: metav1.ObjectMeta{
			Name: crons.CRName(project, cloneShort, short),
			Labels: map[string]string{
				labelProject:              project,
				labelService:              cloneFQN,
				"kuso.sislelabs.com/cron": short,
				labelEnv:                  group,
			},
			Annotations: map[string]string{
				"kuso.sislelabs.com/env-group-source-cron": src.Name,
			},
			OwnerReferences: []metav1.OwnerReference{kube.OwnerRefForService(cloneSvc)},
		},
		Spec: spec,
	}
}

// retainedAddonPVCs lists live PVCs a deleted addon named fqn left behind
// (the data PVC survives an addon delete). An error is returned rather than
// swallowed: this is the only guard against a new clone silently mounting
// a previous clone's data.
func (s *Service) retainedAddonPVCs(ctx context.Context, ns, fqn string) ([]string, error) {
	if s.Kube == nil || s.Kube.Clientset == nil {
		return nil, nil
	}
	list, err := s.Kube.Clientset.CoreV1().PersistentVolumeClaims(ns).List(ctx, metav1.ListOptions{
		LabelSelector: "app.kubernetes.io/name=kusoaddon,app.kubernetes.io/instance=" + fqn,
	})
	if err != nil {
		return nil, fmt.Errorf("check retained data for %s: %w", fqn, err)
	}
	var out []string
	for i := range list.Items {
		if list.Items[i].DeletionTimestamp == nil {
			out = append(out, list.Items[i].Name)
		}
	}
	return out, nil
}

// DeleteEnvGroup tears down a custom env. Production is refused; preview
// teardown still goes through DeleteEnvironment (per-env-CR).
//
// Cascading order: env CRs → service CRs → addon CRs. Same as
// service-deletion for individual envs but expanded across the group.
//
// It outlives ctx like CreateEnvGroup.
func (s *Service) DeleteEnvGroup(ctx context.Context, project, name string) error {
	_, err := detach(ctx, "env-group-delete", func(ctx context.Context) (struct{}, error) {
		return struct{}{}, s.deleteEnvGroup(ctx, project, name, nil)
	})
	return err
}

func (s *Service) deleteEnvGroup(outer context.Context, project, name string, resume *envGroupOp) (rerr error) {
	ctx := outer
	if name == "production" {
		return fmt.Errorf("%w: cannot delete production env", ErrInvalid)
	}

	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return err
	}

	ctx, done, err := s.lockEnv(ctx, ns, envGroupLock(project, name), "environment delete")
	if err != nil {
		if resume != nil && errors.Is(err, addonop.ErrBusy) {
			return errOpElsewhere
		}
		return err
	}
	defer done()
	op := resume
	if resume != nil {
		if err := s.takeUpEnvGroupOp(ctx, project, name, resume); err != nil {
			return err
		}
	} else if g, err := s.GetEnvGroup(ctx, project, name); err == nil {
		op = newEnvGroupOp(EnvGroupOpDelete, len(g.Services))
		if err := s.saveEnvGroupOp(ctx, project, name, op); err != nil {
			return err
		}
	}
	defer func() {
		if op != nil && (rerr == nil || ctx.Err() == nil || outer.Err() != nil) {
			s.finishEnvGroupOp(ctx, project, name, op, rerr)
		}
	}()

	// DESTRUCTIVE-CASCADE ENUMERATION — every LIST below goes to the LIVE
	// apiserver (raw dynamic client), never the informer cache. A resource
	// created seconds before the delete may not be in the cache yet (watch
	// lag), and a cold/degraded informer can return empty-but-ok — either
	// way the cascade would "succeed" while silently skipping children,
	// orphaning StatefulSets/PVCs/live credentials: the exact leak class
	// fixed in v0.21.6/v0.21.7. The perf win of a cached read on a delete
	// path is negligible; correctness dominates. READ/describe paths keep
	// the cached ListKuso*ByLabels helpers.
	selector := kube.LabelSelector(map[string]string{
		labelProject: project,
		labelEnv:     name,
	})

	// Envs first. A LIST failure here means we can't even enumerate what
	// to tear down — returning success would silently orphan the group's
	// envs/services/addons. Surface it so the caller reports failure
	// (individual per-resource deletes below stay fatal-on-error, matching
	// the pre-existing cascade contract; only the previously-swallowed
	// LIST errors are being fixed).
	envList, err := s.Kube.Dynamic.Resource(kube.GVREnvironments).Namespace(ns).
		List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return fmt.Errorf("list envs for group %s: %w", name, err)
	}
	// Each env goes through the full single-env delete, not a bare CR
	// delete: that path owns the reclaim of TLS Secrets, service volume
	// PVCs, per-env Secrets and — once the last env of the scope is gone —
	// the clone addons with their data PVCs and conn Secrets. Deleting CRs
	// alone orphaned all of those (acornshop/verify, 2026-09-28).
	var cleanupErrs []error
	envCtx := withSecretNameList(ctx)
	for i := range envList.Items {
		n := envList.Items[i].GetName()
		if err := s.deleteEnvironment(envCtx, project, n, false); err != nil {
			if !errors.Is(err, errEnvCleanupOrphans) {
				return fmt.Errorf("delete env %s: %w", n, err)
			}
			cleanupErrs = append(cleanupErrs, err)
		}
	}

	// Services next.
	svcList, err := s.Kube.Dynamic.Resource(kube.GVRServices).Namespace(ns).
		List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return fmt.Errorf("list services for group %s: %w", name, err)
	}
	// Cloned services go through the full service delete: it also removes
	// any env the clone gained outside the group (a PR preview) with its
	// TLS Secret, and the clone's managed <project>-<service>-secrets.
	for i := range svcList.Items {
		n := svcList.Items[i].GetName()
		short := strings.TrimPrefix(n, project+"-")
		if err := s.DeleteService(ctx, project, short); err != nil && !apierrors.IsNotFound(err) && !errors.Is(err, ErrNotFound) {
			return fmt.Errorf("delete service %s: %w", n, err)
		}
	}

	// Addons last (services depend on them via envFromSecrets).
	addonList, err := s.Kube.Dynamic.Resource(kube.GVRAddons).Namespace(ns).
		List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return fmt.Errorf("list addons for group %s: %w", name, err)
	}
	// Backstop for addons the per-env deletes kept (a scope sibling was
	// still listed, e.g. an env CR lingering without a deletion stamp).
	// Side-effect cleanup failures (instance DB/role drops) must not stop
	// the CR cascade — the group is being torn down either way — but they
	// leave live credentials + DBs orphaned on the shared server, so they
	// are collected and surfaced instead of `_ =`-swallowed.
	for i := range addonList.Items {
		n := addonList.Items[i].GetName()
		kept := false
		// Instance-shared addons (spec.useInstanceAddon) back a per-project
		// DB + login role + <addon>-conn secret on a shared server that
		// DeleteKusoAddon does NOT reclaim (the CR alone owns none of it).
		// Drop those side effects BEFORE deleting the CR — CleanupInstanceAddon
		// reads the CR's spec.useInstanceAddon to resolve which shared server
		// to drop the DB on, so it must run while the CR still exists.
		if inst, _, _ := unstructured.NestedString(addonList.Items[i].Object, "spec", "useInstanceAddon"); inst != "" && s.CleanupInstanceAddon != nil {
			short := strings.TrimPrefix(n, project+"-")
			if short == "" {
				short = n
			}
			if cerr := s.CleanupInstanceAddon(ctx, project, short); cerr != nil {
				slog.Warn("env-group delete: instance addon cleanup failed; DB/role/conn-secret may be orphaned on the shared server",
					"project", project, "group", name, "ns", ns, "kind", "InstanceAddon", "name", short, "err", cerr)
				cleanupErrs = append(cleanupErrs, fmt.Errorf("instance addon cleanup %s: %w", short, cerr))
				kept = true
			}
		}
		if err := s.Kube.DeleteKusoAddon(ctx, ns, n); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("delete addon %s: %w", n, err)
		}
		if !kept {
			cleanupErrs = append(cleanupErrs, s.reclaimCloneAddonData(ctx, ns, n)...)
		}
	}

	if len(cleanupErrs) > 0 {
		return fmt.Errorf("env group %s deleted, but cleanup left orphans: %w", name, errors.Join(cleanupErrs...))
	}
	return nil
}

// SetServiceBranchInEnv updates the branch tracked by one service in
// one non-production env. Used by the per-service "branch" field in
// the settings panel when viewing the service inside a custom env.
//
// Production env's branch is owned by the service spec; this only
// applies to cloned services in non-production envs.
func (s *Service) SetServiceBranchInEnv(ctx context.Context, project, env, serviceShort, branch string) error {
	if env == "production" {
		return fmt.Errorf("%w: production branches are set via service settings, not env-scoped", ErrInvalid)
	}
	if branch == "" {
		return fmt.Errorf("%w: branch required", ErrInvalid)
	}
	ctx, rev := s.beginRevision(ctx)
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return err
	}
	envCRName := fmt.Sprintf("%s-%s-%s-%s", project, serviceShort, env, env)
	// In create-env we use "<svc-cr>-<env>" where svc-cr already
	// includes the env suffix. Reconstruct from labels rather than
	// guessing the format.
	envs, err := s.Kube.ListKusoEnvironmentsByLabels(ctx, ns, map[string]string{
		labelProject: project,
		labelEnv:     env,
	})
	if err != nil {
		return fmt.Errorf("list envs in group: %w", err)
	}
	// serviceShort is the base service ("web") or its copy ("web-staging").
	matchSvc := fmt.Sprintf("%s-%s-%s", project, serviceShort, env)
	names := []string{matchSvc}
	if strings.HasSuffix(serviceShort, "-"+env) {
		names = append(names, project+"-"+serviceShort)
	}
	for i := range envs {
		if !slices.Contains(names, envs[i].Spec.Service) {
			continue
		}
		envCRName, matchSvc = envs[i].Name, envs[i].Spec.Service
		break
	}
	if err := s.setEnvBranch(ctx, rev, ns, project, envCRName, branch); err != nil {
		return err
	}
	return s.setCloneServiceBranch(ctx, ns, matchSvc, env, branch)
}

// setCloneServiceBranch moves a group clone's own spec.repo.defaultBranch
// along with its env: the push dispatcher gates builds on the SERVICE's
// default branch, so a clone left on production's branch was rebuilt on
// every production push. Only services labelled with this group are clones;
// a missing or shared (unlabelled) service is left alone.
func (s *Service) setCloneServiceBranch(ctx context.Context, ns, svcName, group, branch string) error {
	svc, err := s.Kube.GetKusoService(ctx, ns, svcName)
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("get clone service: %w", err)
	}
	if svc.Labels[labelEnv] != group || coalesce(svc.Spec.Repo).DefaultBranch == branch {
		return nil
	}
	patch := fmt.Sprintf(`{"spec":{"repo":{"defaultBranch":%q}}}`, branch)
	if _, err := s.Kube.Dynamic.Resource(kube.GVRServices).Namespace(ns).
		Patch(ctx, svcName, types.MergePatchType, []byte(patch), metav1.PatchOptions{}); err != nil {
		return fmt.Errorf("patch clone service branch: %w", err)
	}
	return nil
}

// setEnvBranch patches one env CR's spec.branch and records the change.
// The snapshot names the env by (service, env) so envRevisionName maps it
// back to the CR; a CR whose name doesn't follow "<service>-<env>" gets an
// informational record instead of one a revert would misroute.
func (s *Service) setEnvBranch(ctx context.Context, rev *revisionScope, ns, project, crName, branch string) error {
	cur, err := s.Kube.GetKusoEnvironment(ctx, ns, crName)
	if apierrors.IsNotFound(err) {
		return fmt.Errorf("%w: environment %s", ErrNotFound, crName)
	}
	if err != nil {
		return fmt.Errorf("get env: %w", err)
	}
	group := cur.Labels[labelEnv]
	if group == "production" {
		return fmt.Errorf("%w: production branches are set via service settings, not env-scoped", ErrInvalid)
	}
	patch := fmt.Sprintf(`{"spec":{"branch":%q}}`, branch)
	_, err = s.Kube.Dynamic.Resource(kube.GVREnvironments).Namespace(ns).
		Patch(ctx, crName, types.MergePatchType, []byte(patch), metav1.PatchOptions{})
	if err != nil {
		return fmt.Errorf("patch env branch: %w", err)
	}
	old := cur.Spec.Branch
	if old == branch {
		return nil
	}
	snap := revisionSnapshot{Op: revOpEnvBranch, Branch: branch}
	if svcPrefix := cur.Spec.Service + "-"; cur.Spec.Service != "" && strings.HasPrefix(crName, svcPrefix) {
		snap.Service = strings.TrimPrefix(cur.Spec.Service, project+"-")
		snap.Env = strings.TrimPrefix(crName, svcPrefix)
	} else {
		snap.Informational = true
	}
	rev.record(ctx, project, "environment", strings.TrimPrefix(crName, project+"-"),
		fmt.Sprintf("env %s: branch %s → %s", group, old, branch), snap)
	return nil
}

// rewriteEnvVarsForGroup walks the source service's envVars and
// rewrites:
//
//  1. Any secretKeyRef pointing at "<project>-<addon>-conn" → cloned-
//     addon's conn-secret when policy=fresh. Shared-policy addons are
//     left alone (cloned services keep pointing at production's
//     secret).
//
//  2. Literal values that reference a sibling service's prod URL
//     (https://<svc>.<basedomain> or
//     <svc>.<ns>.svc.cluster.local) → the same kind of URL but
//     pointing at the cloned env-sibling. Without this, a web
//     service's API_BASE=https://api.example.com keeps hitting
//     production's API even when the web service is running in
//     the staging env. The sibling map carries the rename of every
//     service we're about to clone (short → short-<env>).
//
// ValueFrom is stored as map[string]any in our type model so we don't
// pin to a kube schema rev; navigate by string keys and clone the
// nested maps so the rewrite doesn't alias back into the source spec.
func rewriteEnvVarsForGroup(
	in []kube.KusoEnvVar,
	project string,
	freshRename map[string]string,
	siblingRename map[string]string,
	prodHosts map[string]string,
	envSuffix string,
) []kube.KusoEnvVar {
	out := make([]kube.KusoEnvVar, len(in))
	for i, v := range in {
		out[i] = v
		// (1) secretKeyRef rewrite for fresh addons.
		if v.ValueFrom != nil {
			if skrRaw, ok := v.ValueFrom["secretKeyRef"]; ok {
				if skr, ok := skrRaw.(map[string]any); ok {
					secName, _ := skr["name"].(string)
					if strings.HasPrefix(secName, project+"-") && strings.HasSuffix(secName, "-conn") {
						short := strings.TrimSuffix(strings.TrimPrefix(secName, project+"-"), "-conn")
						if newShort, isFresh := freshRename[short]; isFresh {
							newSkr := map[string]any{}
							for k, vv := range skr {
								newSkr[k] = vv
							}
							newSkr["name"] = fmt.Sprintf("%s-%s-conn", project, newShort)
							newVF := map[string]any{}
							for k, vv := range v.ValueFrom {
								newVF[k] = vv
							}
							newVF["secretKeyRef"] = newSkr
							out[i].ValueFrom = newVF
						}
					}
				}
			}
			continue
		}

		// (2) Literal value rewrite for sibling service URLs.
		// Two patterns:
		//   - "<svc-fqn>-production.<ns>.svc.cluster.local" (from
		//     ${{ svc.HOST }} / ${{ svc.URL }} resolutions). Cluster
		//     DNS form. The "-production" suffix matches the
		//     kusoenvironment chart's Service name (the chart names
		//     every kube object after the helm release =
		//     productionEnvName(project, service)).
		//   - prodHost (from ${{ svc.PUBLIC_URL }} or hand-typed
		//     external URL). Public host of the prod env.
		// Replace either with the sibling service's name in this env-
		// group. The siblingRename map covers every service we're
		// about to clone; services NOT being cloned keep their
		// original ref (cross-env coupling, edge case but honest).
		if v.Value == "" {
			continue
		}
		newVal := v.Value
		// Cluster DNS replace. Match service-FQN that's a key in
		// siblingRename; rewrite to its renamed sibling. Bounded
		// match (anchored on "-production.") so "kuso-demo-todo-api"
		// doesn't accidentally catch "kuso-demo-todo-api-extra".
		for src, dst := range siblingRename {
			oldFQN := project + "-" + src
			newFQN := project + "-" + dst
			// "<oldFQN>-production.<ns>.svc..." → "<newFQN>-production.<ns>..."
			newVal = strings.ReplaceAll(newVal,
				oldFQN+"-production.", newFQN+"-production.")
		}
		// Public-host replace: prodHosts maps a sibling's production host
		// to its clone host. Exact host tokens only — a substring replace
		// let a service whose host IS the base domain rewrite every other
		// host under it.
		newVal, _ = rewriteProdHosts(newVal, prodHosts)
		_ = envSuffix // reserved for future name-only forms
		if newVal != v.Value {
			out[i].Value = newVal
		}
	}
	return out
}

// usesAnyConn reports whether an env reads any of conns, via an envFrom mount
// or an explicit secretKeyRef.
func usesAnyConn(envFrom []string, envVars []kube.KusoEnvVar, conns []string) bool {
	for _, c := range conns {
		if slices.Contains(envFrom, c) {
			return true
		}
	}
	for _, e := range envVars {
		skr, _ := e.ValueFrom["secretKeyRef"].(map[string]any)
		if name, _ := skr["name"].(string); name != "" && slices.Contains(conns, name) {
			return true
		}
	}
	return false
}

// cloneServiceSpec returns a deep-ish copy of a service spec, suitable
// for use as the spec of a cloned KusoService in a new env-group.
// Same data; new resource will get its own metadata.name.
func cloneServiceSpec(in kube.KusoServiceSpec, project, env string) kube.KusoServiceSpec {
	out := in
	out.Project = project
	// Custom domains must NOT ride into the clone. The env-level clone
	// already nils AdditionalHosts (the traffic-hijack guard below),
	// but leaving production's hosts on the clone SERVICE spec kept
	// the hazard armed — any later domains edit or propagation pass on
	// the clone would re-push them onto its env — and every display
	// surface (canvas URL chip, Discord build card's Site field) read
	// the copied hosts as if the clone served them. Domains on a clone
	// are an explicit opt-in after creation, same as the env level.
	out.Domains = nil
	out.Volumes = kube.VolumesForEnv(in.Volumes, false)
	out.Files = slices.Clone(in.Files)
	// A verbatim displayName made the clone indistinguishable from its
	// base on every surface that renders titles (canvas node header,
	// build notifications — the novella "two identical Discord cards"
	// confusion). Suffix with the env name; empty stays empty (slug
	// fallback already carries the env suffix).
	if out.DisplayName != "" {
		out.DisplayName = out.DisplayName + "-" + env
	}
	// envVars need to be a fresh slice so the rewrite below doesn't
	// alias back into the source service.
	if len(in.EnvVars) > 0 {
		out.EnvVars = append([]kube.KusoEnvVar{}, in.EnvVars...)
	}
	return out
}

// buildEnvHost returns the hostname for a cloned service in an env
// group. Pattern: <service>-<env>.<basedomain>. Per-project sub-
// domain isn't included because most installs set baseDomain to
// "<project>.example.com" already (so prepending the project would
// double it: demo.demo.example.com). When the project IS distinct
// from the basedomain owner, we still nest under the project — same
// rule the production hosts follow.
func buildEnvHost(baseDomain, project, serviceShort, env string) string {
	if baseDomain == "" {
		baseDomain = config.DefaultBaseDomain()
	}
	// If the basedomain already starts with "<project>." the project
	// scope is implicit; just emit "<svc>-<env>.<basedomain>".
	if strings.HasPrefix(baseDomain, project+".") {
		if serviceShort == project {
			return fmt.Sprintf("%s-%s.%s", env, project, baseDomain)
		}
		return fmt.Sprintf("%s-%s.%s", serviceShort, env, baseDomain)
	}
	if serviceShort == project {
		return fmt.Sprintf("%s-%s.%s", env, project, baseDomain)
	}
	return fmt.Sprintf("%s-%s.%s.%s", serviceShort, env, project, baseDomain)
}

// coalesce returns *KusoRepoRef as a value, with the empty struct as
// fallback. Lets us read .DefaultBranch without a nil check.
func coalesce(r *kube.KusoRepoRef) kube.KusoRepoRef {
	if r == nil {
		return kube.KusoRepoRef{}
	}
	return *r
}

// namespaceForOrHome returns the project's namespace, falling back to
// the server's home namespace on lookup error. Used by best-effort
// listing paths.
func (s *Service) namespaceForOrHome(ctx context.Context, project string) string {
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return s.Namespace
	}
	return ns
}

// --- small sort helpers ---

func setToSorted(m map[string]struct{}) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j-1] > out[j]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

func sortGroups(g []EnvGroupSummary) {
	for i := 1; i < len(g); i++ {
		for j := i; j > 0 && groupLess(g[j], g[j-1]); j-- {
			g[j], g[j-1] = g[j-1], g[j]
		}
	}
}

func groupLess(a, b EnvGroupSummary) bool {
	rank := func(k string) int {
		switch k {
		case "production":
			return 0
		case "preview":
			return 2
		default:
			return 1
		}
	}
	ra, rb := rank(a.Kind), rank(b.Kind)
	if ra != rb {
		return ra < rb
	}
	return a.Name < b.Name
}

// envGroupSvc is the per-service tuple used during env-group cloning.
// Named so we can pass it to small sort/map helpers without anonymous
// struct contortions.
type envGroupSvc struct {
	short string
	fqn   string
	svc   *kube.KusoService
}

func sortByShort(s []envGroupSvc) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j].short < s[j-1].short; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

func serviceShorts(s []envGroupSvc) []string {
	out := make([]string, 0, len(s))
	for _, x := range s {
		out = append(out, x.short)
	}
	return out
}

func freshAddonShorts(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j-1] > out[j]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

// copyManagedServiceSecret seeds a cloned service's OWN managed
// app-config secret by copying the source service's
// <project>-<srcShort>-secrets into <project>-<dstShort>-secrets. Called
// during env-group clone so the clone env — labeled service=<dstShort> —
// has a label-consistent managed secret that survives RefreshEnvSecrets
// (which recomputes envFromSecrets from the label on every addon churn).
//
// The copy gives the clone an ISOLATED copy of the config: editing
// staging's secrets never touches production's. Preserves the source's
// keys; drops the generated-* annotations' binding to the source (the
// values are copied verbatim, which is the intended clone behavior).
// Best-effort on a MISSING source (service had no managed secret) — that
// is not an error; there is simply nothing to copy. Idempotent: if the
// destination already exists (re-run), it is left as-is. transform, when
// set, rewrites each value (called in key order); created reports whether
// the destination was written, i.e. whether those rewrites took effect.
func (s *Service) copyManagedServiceSecret(ctx context.Context, ns, srcShort, dstShort, project, envName string, transform func(key string, val []byte, plain bool) []byte) (created bool, err error) {
	if s.Kube == nil || s.Kube.Clientset == nil {
		return false, nil // no core client wired (test fixtures) — nothing to copy
	}
	srcName := kube.ServiceSecretName(project, srcShort)
	dstName := kube.ServiceSecretName(project, dstShort)

	src, err := s.Kube.GetOwnedSecret(ctx, ns, project, srcName)
	if apierrors.IsNotFound(err) || errors.Is(err, kube.ErrNotOwned) {
		return false, nil // nothing of this project's to copy
	}
	if err != nil {
		return false, fmt.Errorf("read source secret %s: %w", srcName, err)
	}

	data := make(map[string][]byte, len(src.Data))
	keys := make([]string, 0, len(src.Data))
	for k := range src.Data {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	srcKinds := envValueKinds(src)
	dst := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      dstName,
			Namespace: ns,
			Labels: map[string]string{
				"app.kubernetes.io/managed-by": "kuso-server",
				labelProject:                   project,
				kube.LabelService:              dstShort,
				labelEnv:                       envName,
			},
		},
		Type: corev1.SecretTypeOpaque,
		Data: data,
	}
	for _, k := range keys {
		v := src.Data[k]
		p := plainState(srcKinds, k, string(v))
		plain := p != nil && *p
		if transform != nil {
			v = transform(k, v, plain)
		}
		data[k] = v
		if p != nil {
			markEnvValueKind(dst, k, string(v), plain)
		}
	}
	_, err = s.Kube.CreateProjectSecret(ctx, ns, dst)
	if apierrors.IsAlreadyExists(err) {
		// A leftover from an earlier failed or deleted group: refresh it so
		// a production rotation since then reaches the clone.
		existing, gerr := s.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, dstName, metav1.GetOptions{})
		if gerr != nil {
			return false, fmt.Errorf("read clone secret %s: %w", dstName, gerr)
		}
		if existing.Labels[labelProject] != project {
			return false, fmt.Errorf("%w: secret %s already exists and doesn't belong to project %s", ErrConflict, dstName, project)
		}
		existing.Data = data
		if existing.Annotations == nil {
			existing.Annotations = map[string]string{}
		}
		if kinds, ok := dst.Annotations[envValueKindsAnnotation]; ok {
			existing.Annotations[envValueKindsAnnotation] = kinds
		} else {
			delete(existing.Annotations, envValueKindsAnnotation)
		}
		if _, uerr := s.Kube.Clientset.CoreV1().Secrets(ns).Update(ctx, existing, metav1.UpdateOptions{}); uerr != nil {
			return false, fmt.Errorf("refresh clone secret %s: %w", dstName, uerr)
		}
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("create clone secret %s: %w", dstName, err)
	}
	return true, nil
}

// envGroupHostMap maps every public host a cloned service answers on in
// production (env host, extra hosts, custom domains) to that service's host
// in the new group. Keys and values are lowercase. cloneHosts is the set of
// the map's values, for telling a mapped literal from an unmapped one.
func (s *Service) envGroupHostMap(ctx context.Context, ns, project, baseDomain, group string, ordered []envGroupSvc) (prodToClone map[string]string, cloneHosts map[string]bool) {
	prodToClone = map[string]string{}
	cloneHosts = map[string]bool{}
	byPath := map[string]bool{}
	for _, item := range ordered {
		newHost := strings.ToLower(buildEnvHost(baseDomain, project, item.short, group))
		cloneHosts[newHost] = true
		var hosts []string
		prodEnv, err := s.Kube.GetKusoEnvironment(ctx, ns, productionEnvName(project, item.short))
		if err == nil && prodEnv != nil && prodEnv.Spec.Host != "" {
			hosts = append(hosts, prodEnv.Spec.Host)
			hosts = append(hosts, prodEnv.Spec.AdditionalHosts...)
		} else {
			hosts = append(hosts, defaultHost(item.short, project, baseDomain))
		}
		shared := map[string]bool{}
		for _, d := range item.svc.Spec.Domains {
			hosts = append(hosts, d.Host)
			shared[strings.ToLower(d.Host)] = d.Path != ""
		}
		for _, h := range hosts {
			h = strings.ToLower(strings.TrimSpace(h))
			if h == "" || strings.Contains(h, "*") {
				continue
			}
			// A host split by path belongs to the service at its root.
			if _, taken := prodToClone[h]; !taken || (byPath[h] && !shared[h]) {
				prodToClone[h] = newHost
				byPath[h] = shared[h]
			}
		}
	}
	return prodToClone, cloneHosts
}

// projectDomainSuffix is the domain every auto-generated host of the
// project sits under (see defaultHost).
func projectDomainSuffix(project, baseDomain string) string {
	if baseDomain != "" {
		return strings.ToLower(baseDomain)
	}
	return strings.ToLower(project + "." + config.DefaultBaseDomain())
}

// hostTokenRE matches a maximal dotted hostname run. Taking the whole run
// is what makes matching exact: "my-api.x.com" and "api.x.com.evil.io" are
// single tokens that never equal "api.x.com".
var hostTokenRE = regexp.MustCompile(`[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?(?:\.[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?)+`)

// rewriteProdHosts replaces every hostname in val that exactly equals
// (case-insensitively) a key of hosts with its value, leaving scheme, port,
// path and everything else untouched.
func rewriteProdHosts(val string, hosts map[string]string) (string, bool) {
	if len(hosts) == 0 || val == "" {
		return val, false
	}
	changed := false
	out := hostTokenRE.ReplaceAllStringFunc(val, func(tok string) string {
		if nh, ok := hosts[strings.ToLower(tok)]; ok && nh != "" {
			changed = true
			return nh
		}
		return tok
	})
	return out, changed
}

// unmappedProjectHosts returns the hosts in val under domainSuffix that are
// not in known (the group's clone hosts), deduped in order of appearance.
func unmappedProjectHosts(val, domainSuffix string, known map[string]bool) []string {
	if val == "" || domainSuffix == "" {
		return nil
	}
	var out []string
	for _, tok := range hostTokenRE.FindAllString(val, -1) {
		h := strings.ToLower(tok)
		if h != domainSuffix && !strings.HasSuffix(h, "."+domainSuffix) {
			continue
		}
		if known[h] || slices.Contains(out, h) {
			continue
		}
		out = append(out, h)
	}
	return out
}

// wantsAddon reports whether any of the services names the addon, in its
// subscription list or in an explicit secret reference.
func wantsAddon(services []kube.KusoService, project, addonCR string) bool {
	conn := addonCR + "-conn"
	for i := range services {
		if subscribedConnSet(services[i].Spec.SubscribedAddons, project)[conn] {
			return true
		}
		for _, e := range services[i].Spec.EnvVars {
			if name, _ := secretRefNameOf(e.ValueFrom); name == conn {
				return true
			}
		}
	}
	return false
}
