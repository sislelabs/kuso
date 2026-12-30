package projects

import (
	"cmp"
	"context"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/validation"

	"golang.org/x/net/publicsuffix"

	"kuso/server/internal/config"
	"kuso/server/internal/kube"
)

// longestEnvSuffix is the longest suffix a service's env CR name ever
// gets: "-production" (11) beats "-pr-NNNNN" (9). The service FQN is
// budgeted against it so the production env and every PR preview fit
// the helm release limit.
const longestEnvSuffix = "-production"

// validateServiceNames checks every helm release name a service will
// derive: the service CR itself, its production/preview env CRs, and
// any extra env CR names supplied (custom envs).
func validateServiceNames(project, service string, envCRNames ...string) error {
	// serviceCRName tolerates a pre-qualified "<project>-x" (CR "<project>-x")
	// while productionEnvName doubles it ("<project>-<project>-x-production"),
	// so the env helpers disagree on the CR name and edits silently miss.
	if strings.HasPrefix(service, project+"-") {
		return fmt.Errorf("%w: service name %q must not start with the project name %q; use %q", ErrInvalid, service, project+"-", strings.TrimPrefix(service, project+"-"))
	}
	fqn := serviceCRName(project, service)
	if err := kube.ValidateReleaseName(fqn + longestEnvSuffix); err != nil {
		budget := kube.MaxReleaseNameLen - len(longestEnvSuffix) - len(project) - 1
		return fmt.Errorf("%w: project + service name too long: env %q would be %d characters (helm limit %d); keep the service name to at most %d characters in this project",
			ErrInvalid, fqn+longestEnvSuffix, len(fqn+longestEnvSuffix), kube.MaxReleaseNameLen, max(budget, 0))
	}
	for _, n := range envCRNames {
		if err := kube.ValidateReleaseName(n); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalid, err)
		}
	}
	return nil
}

// checkReleaseNameFree reports a conflict when any kuso CR already owns
// the helm release name. Services, envs, addons and crons all install as
// helm releases named after their CR in the same namespace; a clash makes
// the second one fail with "duplicate release name" forever while the API
// returned 201. Service and env CR names also prefix their managed Secrets
// (<name>-secrets), so env "worker" on "api" would share api-worker's.
func (s *Service) checkReleaseNameFree(ctx context.Context, ns string, names ...string) error {
	return CheckReleaseNameFree(ctx, s.Kube, ns, s.Namespace, names...)
}

// CheckReleaseNameFree is checkReleaseNameFree for callers without a
// Service: home is the namespace project CRs live in.
func CheckReleaseNameFree(ctx context.Context, k *kube.Client, ns, home string, names ...string) error {
	for _, n := range names {
		if _, err := k.GetKusoService(ctx, ns, n); err == nil {
			return fmt.Errorf("%w: name %q is already used by a service in this project", ErrConflict, n)
		} else if !apierrors.IsNotFound(err) {
			return fmt.Errorf("check service %s: %w", n, err)
		}
		if _, err := k.GetKusoEnvironment(ctx, ns, n); err == nil {
			return fmt.Errorf("%w: name %q is already used by an environment in this project", ErrConflict, n)
		} else if !apierrors.IsNotFound(err) {
			return fmt.Errorf("check environment %s: %w", n, err)
		}
		if _, err := k.GetKusoAddon(ctx, ns, n); err == nil {
			return fmt.Errorf("%w: name %q is already used by an addon in this project", ErrConflict, n)
		} else if !apierrors.IsNotFound(err) {
			return fmt.Errorf("check addon %s: %w", n, err)
		}
		if _, err := k.GetKusoCron(ctx, ns, n); err == nil {
			return fmt.Errorf("%w: name %q is already used by a cron in this project", ErrConflict, n)
		} else if !apierrors.IsNotFound(err) {
			return fmt.Errorf("check cron %s: %w", n, err)
		}
		if held, err := k.ProjectHoldsRelease(ctx, ns, home, n); err != nil {
			return fmt.Errorf("check project %s: %w", n, err)
		} else if held {
			return fmt.Errorf("%w: name %q is already used by a project", ErrConflict, n)
		}
	}
	return nil
}

// checkRenameSafe refuses a rename that would lose data or produce
// unrenderable names. Volume PVCs are bound to the env's helm release
// name and can't be moved to a new release, so a service with volumes
// can't be renamed in place: the old env's disks would be deleted with it.
func (s *Service) checkRenameSafe(ctx context.Context, ns, project, oldName, newName string, old *kube.KusoService, envs []kube.KusoEnvironment) error {
	if len(old.Spec.Volumes) > 0 {
		return fmt.Errorf("%w: service %s/%s has persistent volumes; renaming would delete their data (volumes are bound to the environment name). Create a new service and copy the data, or remove the volumes first",
			ErrInvalid, project, oldName)
	}
	// Crons are named after their service and owned by its CR, so the old
	// service's teardown would GC them. Refuse rather than drop them.
	crons, err := s.Kube.ListProjectCrons(ctx, ns, project)
	if err != nil {
		return fmt.Errorf("list crons: %w", err)
	}
	oldFQN := serviceCRName(project, oldName)
	var cronNames []string
	for i := range crons {
		c := &crons[i]
		if c.Spec.Project == project && (c.Spec.Service == oldFQN || c.Spec.Service == oldName) {
			cronNames = append(cronNames, c.Name)
		}
	}
	if len(cronNames) > 0 {
		sort.Strings(cronNames)
		return fmt.Errorf("%w: service %s/%s has crons (%s); renaming would delete them. Delete the crons, rename, then recreate them on %s",
			ErrInvalid, project, oldName, strings.Join(cronNames, ", "), newName)
	}
	if err := s.checkNotDeploying(ctx, ns, project, oldName, envs); err != nil {
		return err
	}
	newEnvNames := make([]string, 0, len(envs))
	for i := range envs {
		if s.Kube.Clientset != nil {
			pvcs, err := s.Kube.Clientset.CoreV1().PersistentVolumeClaims(ns).List(ctx, metav1.ListOptions{
				LabelSelector: "app.kubernetes.io/instance=" + envs[i].Name + ",kuso.sislelabs.com/volume",
			})
			if err != nil {
				return fmt.Errorf("list volume PVCs for %s: %w", envs[i].Name, err)
			}
			if len(pvcs.Items) > 0 && envs[i].Spec.Kind != "preview" {
				return fmt.Errorf("%w: environment %s still has volume data (%d PVCs); renaming would delete it",
					ErrInvalid, envs[i].Name, len(pvcs.Items))
			}
		}
		if envs[i].Spec.Kind == "preview" {
			continue
		}
		newEnvNames = append(newEnvNames, fmt.Sprintf("%s-%s-%s", project, newName, envShortName(envs[i].Name, project, oldName)))
	}
	return validateServiceNames(project, newName, newEnvNames...)
}

func renameSecretList(in []string, rename map[string]string) []string {
	if in == nil {
		return nil
	}
	out := make([]string, len(in))
	for i, n := range in {
		if to, ok := rename[n]; ok {
			n = to
		}
		out[i] = n
	}
	return out
}

// renameSecretRefs returns a copy of vars with secretKeyRef names
// rewritten per rename. ValueFrom maps are copied, never mutated, since
// the input aliases the old CR's spec.
func renameSecretRefs(vars []kube.KusoEnvVar, rename map[string]string) []kube.KusoEnvVar {
	if vars == nil {
		return nil
	}
	out := make([]kube.KusoEnvVar, len(vars))
	for i, v := range vars {
		out[i] = v
		ref, ok := v.ValueFrom["secretKeyRef"].(map[string]any)
		if !ok {
			continue
		}
		name, _ := ref["name"].(string)
		to, ok := rename[name]
		if !ok {
			continue
		}
		newRef := make(map[string]any, len(ref))
		for k, val := range ref {
			newRef[k] = val
		}
		newRef["name"] = to
		vf := make(map[string]any, len(v.ValueFrom))
		for k, val := range v.ValueFrom {
			vf[k] = val
		}
		vf["secretKeyRef"] = newRef
		out[i].ValueFrom = vf
	}
	return out
}

// validatePort rejects a container port the Service/Ingress can't use.
// 0 is allowed on create (chart default) but not as an explicit patch.
func validatePort(p int32, allowZero bool) error {
	if p == 0 && allowZero {
		return nil
	}
	if p < 1 || p > 65535 {
		return fmt.Errorf("%w: port %d out of range (1-65535)", ErrInvalid, p)
	}
	return nil
}

// maxTargetCPU only keeps typos out. The target is a percentage of what a pod
// reserves, not of a core, so a service that reserves little needs one well
// above 100.
const maxTargetCPU = 1000

func validateTargetCPU(v int) error {
	if v < 0 || v > maxTargetCPU {
		return fmt.Errorf("%w: scale.targetCPU must be 0-%d (percent of the CPU a pod reserves)", ErrInvalid, maxTargetCPU)
	}
	return nil
}

// defaultAutoscaleCPU is the request the chart gives an autoscaled pod that
// has none.
const defaultAutoscaleCPU = "100m"

// ScaleTriggerWarning says when a change of the CPU reservation makes pods be
// added at much less CPU use than before: the autoscaler's target is a
// percentage of the reservation, so lowering one lowers the other. "" when it
// doesn't.
func ScaleTriggerWarning(resBefore, resAfter map[string]any, before, after *kube.KusoScaleSpec) string {
	trigger := func(res map[string]any, sc *kube.KusoScaleSpec) (request, at int64, ok bool) {
		if sc == nil || sc.Max <= max(sc.MinValue(), 1) {
			return 0, 0, false
		}
		requests, _ := res["requests"].(map[string]any)
		raw := defaultAutoscaleCPU
		if v := requests["cpu"]; v != nil {
			raw = fmt.Sprint(v)
		}
		q, err := resource.ParseQuantity(raw)
		if err != nil || q.MilliValue() <= 0 {
			return 0, 0, false
		}
		return q.MilliValue(), q.MilliValue() * int64(cmp.Or(sc.TargetCPU, 70)) / 100, true
	}
	wasReq, was, ok1 := trigger(resBefore, before)
	isReq, is, ok2 := trigger(resAfter, after)
	if !ok1 || !ok2 || isReq >= wasReq || is*4 > was*3 {
		return ""
	}
	same := min((was*100+isReq-1)/isReq, maxTargetCPU)
	return fmt.Sprintf("each pod now reserves %dm CPU instead of %dm, so pods are added once they use %dm on average, before it was %dm; a CPU target of %d%% keeps it where it was",
		isReq, wasReq, is, was, same)
}

func validateScalePatch(sc *PatchScaleRequest) error {
	if sc == nil {
		return nil
	}
	if sc.Min != nil && *sc.Min < 0 {
		return fmt.Errorf("%w: scale.min must be >= 0", ErrInvalid)
	}
	if sc.Max != nil && *sc.Max < 0 {
		return fmt.Errorf("%w: scale.max must be >= 0", ErrInvalid)
	}
	if sc.Min != nil && sc.Max != nil && *sc.Max > 0 && *sc.Max < *sc.Min {
		return fmt.Errorf("%w: scale.max (%d) must be >= scale.min (%d)", ErrInvalid, *sc.Max, *sc.Min)
	}
	if sc.TargetCPU != nil {
		if err := validateTargetCPU(*sc.TargetCPU); err != nil {
			return err
		}
	}
	// -1 on a window is the patch-only "clear the override" value.
	for name, v := range map[string]*int{
		"scaleUpStabilizationSeconds":   sc.ScaleUpStabilizationSeconds,
		"scaleDownStabilizationSeconds": sc.ScaleDownStabilizationSeconds,
	} {
		if v != nil && (*v < -1 || *v > maxScaleStabilizationSeconds) {
			return fmt.Errorf("%w: scale.%s must be 0-%d (or -1 to reset)", ErrInvalid, name, maxScaleStabilizationSeconds)
		}
	}
	pods, pct := 0, 0
	if sc.ScaleUpPods != nil {
		pods = *sc.ScaleUpPods
	}
	if sc.ScaleUpPercent != nil {
		pct = *sc.ScaleUpPercent
	}
	return validateScaleSpeed(nil, pods, pct, nil)
}

// maxRequestLimit bounds every requestLimits field. It only keeps typos
// out; the useful range is far below it.
const maxRequestLimit = 1000000

func validateRequestLimits(rl *PatchRequestLimits) error {
	if rl == nil {
		return nil
	}
	for name, v := range map[string]*int{"maxConcurrent": rl.MaxConcurrent, "ratePerSecond": rl.RatePerSecond} {
		if v != nil && (*v < -1 || *v > maxRequestLimit) {
			return fmt.Errorf("%w: requestLimits.%s must be 1-%d, -1 for no limit, or 0 to inherit", ErrInvalid, name, maxRequestLimit)
		}
	}
	if rl.Burst != nil && (*rl.Burst < 0 || *rl.Burst > maxRequestLimit) {
		return fmt.Errorf("%w: requestLimits.burst must be 0-%d", ErrInvalid, maxRequestLimit)
	}
	return nil
}

// applyRequestLimits folds a patch into the current block and returns
// the new one, nil when every field ends up unset.
func applyRequestLimits(cur *kube.KusoRequestLimits, rl *PatchRequestLimits) *kube.KusoRequestLimits {
	out := kube.KusoRequestLimits{}
	if cur != nil {
		out = *cur
	}
	if rl.MaxConcurrent != nil {
		out.MaxConcurrent = *rl.MaxConcurrent
	}
	if rl.RatePerSecond != nil {
		out.RatePerSecond = *rl.RatePerSecond
	}
	if rl.Burst != nil {
		out.Burst = *rl.Burst
	}
	if out == (kube.KusoRequestLimits{}) {
		return nil
	}
	return &out
}

// validateScaleCeiling refuses faster-than-default scale-up on a service
// whose pods have no memory limit. The HPA can then add several pods a
// minute, each free to grow until the node runs out; with a limit the
// worst case is max replicas x limit, which the operator chose. CPU is
// deliberately not required to be limited (the pod-size presets set no
// CPU limit, because it throttles): the chart gives every autoscaled pod
// a CPU request, which is what the scheduler and the kernel's CPU shares
// work from.
func validateScaleCeiling(sc *kube.KusoScaleSpec, res map[string]any) error {
	if sc == nil || sc.Max <= sc.MinValue() {
		return nil
	}
	fast := sc.ScaleUpPods > 1 || sc.ScaleUpPercent > 0 ||
		(sc.ScaleUpStabilizationSeconds != nil && *sc.ScaleUpStabilizationSeconds < 60)
	if !fast {
		return nil
	}
	limits, _ := res["limits"].(map[string]any)
	if v, ok := limits["memory"]; !ok || v == nil || fmt.Sprint(v) == "" {
		return fmt.Errorf("%w: faster scale-up (scaleUpPods, scaleUpPercent or scaleUpStabilizationSeconds under 60) needs a memory limit on the service, so that scale.max pods have a known ceiling; set a pod size first", ErrInvalid)
	}
	return nil
}

// Bounds for the HPA speed overrides. The window cap is the Kubernetes
// API's own limit for stabilizationWindowSeconds.
const (
	maxScaleStabilizationSeconds = 3600
	maxScaleUpPods               = 100
	maxScaleUpPercent            = 1000
)

func validateScaleSpeed(upWindow *int, upPods, upPercent int, downWindow *int) error {
	for name, v := range map[string]*int{
		"scaleUpStabilizationSeconds":   upWindow,
		"scaleDownStabilizationSeconds": downWindow,
	} {
		if v != nil && (*v < 0 || *v > maxScaleStabilizationSeconds) {
			return fmt.Errorf("%w: scale.%s must be 0-%d", ErrInvalid, name, maxScaleStabilizationSeconds)
		}
	}
	if upPods < 0 || upPods > maxScaleUpPods {
		return fmt.Errorf("%w: scale.scaleUpPods must be 0-%d", ErrInvalid, maxScaleUpPods)
	}
	if upPercent < 0 || upPercent > maxScaleUpPercent {
		return fmt.Errorf("%w: scale.scaleUpPercent must be 0-%d", ErrInvalid, maxScaleUpPercent)
	}
	return nil
}

// normalizeServiceDomains lowercases + validates every host with the
// same rules AddDomain applies, and rejects duplicates.
func normalizeServiceDomains(in []ServiceDomain) ([]ServiceDomain, error) {
	out := make([]ServiceDomain, 0, len(in))
	seen := make(map[string]bool, len(in))
	for _, d := range in {
		host := strings.ToLower(strings.TrimSpace(d.Host))
		if host == "" {
			return nil, fmt.Errorf("%w: domain host required", ErrInvalid)
		}
		if seen[host] {
			return nil, fmt.Errorf("%w: domain %q listed twice", ErrInvalid, host)
		}
		seen[host] = true
		if strings.HasPrefix(host, "*.") {
			if !validHostname(strings.TrimPrefix(host, "*.")) {
				return nil, fmt.Errorf("%w: %q is not a valid wildcard hostname", ErrInvalid, host)
			}
			if strings.TrimSpace(d.TLSSecret) == "" {
				return nil, fmt.Errorf("%w: wildcard host %q needs tlsSecret — the name of a pre-provisioned wildcard cert Secret", ErrInvalid, host)
			}
		} else if !validHostname(host) {
			return nil, fmt.Errorf("%w: %q is not a valid hostname", ErrInvalid, host)
		}
		rules, err := normalizeDomainRules(host, d.KusoDomainRules)
		if err != nil {
			return nil, err
		}
		d.Host, d.KusoDomainRules = host, rules
		out = append(out, d)
	}
	if err := checkRedirectChains(out); err != nil {
		return nil, err
	}
	return out, nil
}

// MaskBuildArgs replaces every build arg value with the mask, in place.
func MaskBuildArgs(args map[string]string) {
	for k := range args {
		args[k] = EnvMaskSentinel
	}
}

// unmaskBuildArgs resolves the revision/read mask back to the stored
// value ("masked means keep existing"). A masked key with no stored value
// is refused: writing the mask would hand the next build a literal
// "••••••••" as e.g. NPM_TOKEN.
func unmaskBuildArgs(in, current map[string]string) (map[string]string, error) {
	out := make(map[string]string, len(in))
	var missing []string
	for k, v := range in {
		if v == EnvMaskSentinel {
			cur, ok := current[k]
			if !ok || cur == EnvMaskSentinel {
				missing = append(missing, k)
				continue
			}
			v = cur
		}
		out[k] = v
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return nil, fmt.Errorf("%w: buildArgs %s hold a masked value with no stored value to keep; set them explicitly", ErrInvalid, strings.Join(missing, ", "))
	}
	return out, nil
}

// checkDomainsFree refuses newly-added hosts (or a new path of one) that
// another env already serves, and rules this instance can't render, before
// anything is written — otherwise the service spec would record a domain
// the production mirror then rejects.
func (s *Service) checkDomainsFree(ctx context.Context, project, service string, before []kube.KusoDomain, want []ServiceDomain) error {
	had := make(map[hostClaim]bool, len(before))
	for _, d := range before {
		had[hostClaim{strings.ToLower(d.Host), d.Path}] = true
	}
	var added []hostClaim
	rules := make([]kube.KusoDomainRules, 0, len(want))
	for _, d := range want {
		if c := (hostClaim{d.Host, d.Path}); !had[c] {
			added = append(added, c)
		}
		rules = append(rules, d.KusoDomainRules)
	}
	if len(added) > 0 {
		if err := s.checkClaimedFree(ctx, project, envCRNameFor(project, service, "production"), added...); err != nil {
			return err
		}
	}
	return s.requireDomainMiddlewares(ctx, rules...)
}

// checkNewHostsFree is the check for every way an environment starts to serve
// hosts it did not serve before: a new service, a rename, a worker that
// becomes a web service. generated are the hosts kuso derives from the names;
// domains are the service's own, which only production serves.
func (s *Service) checkNewHostsFree(ctx context.Context, project, service, env string, generated []string, domains []ServiceDomain) error {
	if err := s.checkDomainsFree(ctx, project, service, nil, domains); err != nil {
		return err
	}
	return s.checkHostsFree(ctx, project, env, generated...)
}

// checkClaimedHostsFree is checkHostsFree for a host a user typed (a
// custom domain, an env domain, a host override) rather than one kuso
// generated. ownsInstanceHost accepts "<env>-<project>.<KUSO_DOMAIN>"
// because customEnvHost and buildEnvHost generate it for a service named
// after its project, but that label is also the apex of a project named
// "<env>-<project>". Typed by hand, it may only name an env group the
// project actually has; otherwise a project could take a future
// project's main host first (SEC-5).
func (s *Service) checkClaimedHostsFree(ctx context.Context, project, skipEnv string, hosts ...string) error {
	return s.checkClaimedFree(ctx, project, skipEnv, rootClaims(hosts)...)
}

func (s *Service) checkClaimedFree(ctx context.Context, project, skipEnv string, claims ...hostClaim) error {
	control := strings.ToLower(config.DefaultBaseDomain())
	var groups map[string]bool
	for _, c := range claims {
		h := strings.ToLower(strings.TrimSpace(c.host))
		env, ok := envSuffixLabel(h, project, control)
		if !ok {
			continue
		}
		if groups == nil {
			envs, err := s.Kube.ListProjectEnvironments(ctx, "", project)
			if err != nil {
				return fmt.Errorf("list envs for host check: %w", err)
			}
			groups = map[string]bool{}
			for i := range envs {
				if envs[i].Spec.Project == project {
					groups[envs[i].Labels[kube.LabelEnv]] = true
				}
			}
		}
		if !groups[env] || env == "production" {
			return fmt.Errorf("%w: %q could be the main host of a project named %q; under the kuso instance domain use %s.%s or a name under it", ErrConflict, h, strings.TrimSuffix(h, "."+control), project, control)
		}
	}
	return s.checkFree(ctx, project, skipEnv, claims...)
}

// envSuffixLabel returns <env> when host is the single-label
// "<env>-<project>.<control>" form ownsInstanceHost accepts outside the
// project's own subtree.
func envSuffixLabel(host, project, control string) (string, bool) {
	if project == "" || control == "" {
		return "", false
	}
	label, ok := strings.CutSuffix(host, "."+control)
	if !ok || strings.Contains(label, ".") {
		return "", false
	}
	env, ok := strings.CutSuffix(label, "-"+project)
	return env, ok && env != ""
}

// checkHostsFree refuses hosts that project's env skipEnv is about to
// newly claim when they are reserved for the control plane, are an
// over-broad wildcard, or overlap a host another env in the cluster
// serves. Projects share Traefik, and neither kube nor Traefik rejects
// two Ingresses with overlapping hosts, so a project-scoped check let
// one project take over another's live host. A wildcard overlaps every
// host it covers and an exact host overlaps a wildcard covering it;
// that is only a conflict across projects (an exact host under the
// project's own wildcard is the normal "apex app + tenant subdomains"
// shape, and the exact route wins via router priority). Callers pass
// only hosts new to the env, so a host an env already holds is never
// re-litigated.
func (s *Service) checkHostsFree(ctx context.Context, project, skipEnv string, hosts ...string) error {
	return s.checkFree(ctx, project, skipEnv, rootClaims(hosts)...)
}

func (s *Service) checkFree(ctx context.Context, project, skipEnv string, claims ...hostClaim) error {
	var check []hostClaim
	for _, c := range claims {
		h := strings.ToLower(strings.TrimSpace(c.host))
		if h == "" {
			continue
		}
		if err := reservedHost(h, project); err != nil {
			return err
		}
		if err := s.refuseOtherProjectApex(ctx, h, project); err != nil {
			return err
		}
		check = append(check, hostClaim{h, c.path})
	}
	if len(check) == 0 {
		return nil
	}
	hosts := make([]string, len(check))
	for i, c := range check {
		hosts[i] = c.host
	}
	envs, err := s.envsOverlapping(ctx, hosts...)
	if err != nil {
		return fmt.Errorf("list envs for conflict check: %w", err)
	}
	for _, c := range check {
		if err := hostConflict(envs, c, project, skipEnv); err != nil {
			return err
		}
	}
	return nil
}

// refuseOtherProjectApex refuses "<env>-<project>.<KUSO_DOMAIN>" when that
// label is the name of another project, which owns it whether or not it
// serves there yet.
func (s *Service) refuseOtherProjectApex(ctx context.Context, host, project string) error {
	control := strings.ToLower(config.DefaultBaseDomain())
	env, ok := envSuffixLabel(host, project, control)
	if !ok {
		return nil
	}
	list, err := s.Kube.ListKusoProjects(ctx, s.Namespace)
	if err != nil {
		return fmt.Errorf("list projects for host check: %w", err)
	}
	owner := env + "-" + project
	for i := range list {
		if list[i].Name == owner {
			return fmt.Errorf("%w: %q is the main host of project %q", ErrConflict, host, owner)
		}
	}
	return nil
}

// reservedHost refuses the instance's own dashboard/API host (KUSO_DOMAIN)
// and any wildcard covering it: a second Ingress matching it races the
// kuso-server Ingress for the control plane, and with it the session
// cookie. Wildcards must also sit below a registrable domain (no
// "*.com", "*.co.uk", "*.github.io"), and under the instance domain a
// project may only wildcard its own "<project>.<KUSO_DOMAIN>" subtree,
// since every project's default hosts live there.
func reservedHost(host, project string) error {
	control := strings.ToLower(config.DefaultBaseDomain())
	if host == control {
		return fmt.Errorf("%w: %q is the kuso control-plane host and can't be assigned to a service", ErrConflict, host)
	}
	suffix, ok := strings.CutPrefix(host, "*.")
	if !ok {
		if strings.HasSuffix(host, "."+control) && !ownsInstanceHost(host, project, control) {
			return fmt.Errorf("%w: %q is under the kuso instance domain; a project may only use %s.%s and names under it", ErrConflict, host, orPlaceholder(project), control)
		}
		return nil
	}
	if wildcardCovers(host, control) {
		return fmt.Errorf("%w: %q covers the kuso control-plane host %q", ErrConflict, host, control)
	}
	if ps, _ := publicsuffix.PublicSuffix(suffix); ps == suffix || !strings.Contains(suffix, ".") {
		return fmt.Errorf("%w: %q is too broad: a wildcard must sit under a domain you own, not a public suffix", ErrInvalid, host)
	}
	if suffix == control || strings.HasSuffix(suffix, "."+control) {
		if project == "" || suffix != project+"."+control {
			return fmt.Errorf("%w: %q is under the kuso instance domain; a project may only use *.<project>.%s", ErrConflict, host, control)
		}
	}
	return nil
}

// ownsInstanceHost reports whether an exact host under the instance
// domain belongs to project: its "<project>.<control>" apex, anything
// below it, or the "<env>-<project>.<control>" shape customEnvHost and
// buildEnvHost generate for a service named after its project.
func ownsInstanceHost(host, project, control string) bool {
	if project == "" {
		return false
	}
	apex := project + "." + control
	if host == apex || strings.HasSuffix(host, "."+apex) {
		return true
	}
	label := strings.TrimSuffix(host, "."+control)
	return !strings.Contains(label, ".") && len(label) > len(project)+1 && strings.HasSuffix(label, "-"+project)
}

func orPlaceholder(project string) string {
	if project == "" {
		return "<project>"
	}
	return project
}

// validateBaseDomain refuses a project baseDomain inside the instance
// domain but outside the project's own subtree: every generated host
// would land on another project's names (SEC-4).
func validateBaseDomain(project, baseDomain string) error {
	control := strings.ToLower(config.DefaultBaseDomain())
	bd := strings.ToLower(baseDomain)
	if bd != "" && len(validation.IsDNS1123Subdomain(bd)) > 0 {
		return fmt.Errorf("%w: base domain %q is not a hostname", ErrInvalid, baseDomain)
	}
	if bd == "" || control == "" || (bd != control && !strings.HasSuffix(bd, "."+control)) {
		return nil
	}
	apex := project + "." + control
	if bd == apex || strings.HasSuffix(bd, "."+apex) {
		return nil
	}
	return fmt.Errorf("%w: baseDomain %q is under the kuso instance domain; use %s or a name under it", ErrConflict, baseDomain, apex)
}

// wildcardCovers reports whether pattern ("*.example.com") matches host.
// Ingress wildcards match exactly one DNS label, which is also how
// Traefik's kubernetes provider renders them.
func wildcardCovers(pattern, host string) bool {
	suffix, ok := strings.CutPrefix(pattern, "*.")
	if !ok {
		return false
	}
	label, rest, ok := strings.Cut(host, ".")
	return ok && label != "" && label != "*" && strings.EqualFold(rest, suffix)
}

// WildcardCovers is wildcardCovers for other packages.
func WildcardCovers(pattern, host string) bool { return wildcardCovers(pattern, host) }

// hostConflict reports which env other than skipEnv serves a host that
// overlaps host. Exact duplicates conflict cluster-wide, except that two
// envs of one project may split a host by path; wildcard coverage
// conflicts only across projects.
func hostConflict(envs []kube.KusoEnvironment, claim hostClaim, project, skipEnv string) error {
	host := claim.host
	for i := range envs {
		e := &envs[i]
		// Env names repeat across namespaces: "a" + "b-c" and "a-b" + "c".
		if e.Name == skipEnv && (project == "" || e.Spec.Project == project) {
			continue
		}
		sameProject := project != "" && e.Spec.Project == project
		for _, x := range servedHosts(e) {
			if strings.EqualFold(x, host) {
				held := routeOf(e, x).Path
				if sameProject && held != claim.path {
					continue
				}
				if claim.path != "" && sameProject {
					return fmt.Errorf("%w: %q is already served by env %q", ErrConflict, host+claim.path, e.Name)
				}
				return fmt.Errorf("%w: %q already on env %q", ErrConflict, host, e.Name)
			}
			if !sameProject && (wildcardCovers(x, host) || wildcardCovers(host, x)) {
				return fmt.Errorf("%w: %q overlaps %q on env %q in another project", ErrConflict, host, x, e.Name)
			}
		}
	}
	return nil
}

// CheckPreviewHost is the host claim check for a preview env, which the
// webhook dispatcher creates: the same rules a custom domain goes through.
// ownBase marks a host under the project's baseDomain, whose place in the
// instance domain is decided where that is set; one that predates the rule
// keeps its previews.
func CheckPreviewHost(envs []kube.KusoEnvironment, host, project, envName string, ownBase bool) error {
	host = strings.ToLower(strings.TrimSpace(host))
	if !validHostname(host) {
		return fmt.Errorf("%w: %q is not a valid hostname", ErrInvalid, host)
	}
	if err := reservedHost(host, project); err != nil && (!ownBase || host == strings.ToLower(config.DefaultBaseDomain())) {
		return err
	}
	return hostConflict(envs, hostClaim{host: host}, project, envName)
}

// EnvsOverlapping returns the cluster's environments that serve one of hosts
// or a wildcard overlapping it: all a host check can find a conflict with.
func EnvsOverlapping(ctx context.Context, k *kube.Client, hosts ...string) ([]kube.KusoEnvironment, error) {
	return k.ListKusoEnvironmentsFiltered(ctx, "", "", overlapping(hosts))
}

func hostOverlaps(x string, hosts []string) bool {
	return slices.ContainsFunc(hosts, func(h string) bool {
		return strings.EqualFold(x, h) || wildcardCovers(x, h) || wildcardCovers(h, x)
	})
}

func overlapping(hosts []string) func(*unstructured.Unstructured) bool {
	return func(u *unstructured.Unstructured) bool {
		spec, _ := u.Object["spec"].(map[string]any)
		overlaps := func(v any) bool {
			x, _ := v.(string)
			return x != "" && hostOverlaps(x, hosts)
		}
		extra, _ := spec["additionalHosts"].([]any)
		wild, _ := spec["wildcardDomains"].([]any)
		return overlaps(spec["host"]) || slices.ContainsFunc(extra, overlaps) ||
			slices.ContainsFunc(wild, func(w any) bool {
				m, _ := w.(map[string]any)
				return overlaps(m["host"])
			})
	}
}

func servedHosts(e *kube.KusoEnvironment) []string {
	out := make([]string, 0, 1+len(e.Spec.AdditionalHosts)+len(e.Spec.WildcardDomains))
	if e.Spec.Host != "" {
		out = append(out, e.Spec.Host)
	}
	out = append(out, e.Spec.AdditionalHosts...)
	for _, w := range e.Spec.WildcardDomains {
		out = append(out, w.Host)
	}
	return out
}

// HostClaimProblems lists hosts already on envs that the create/update
// checks would now refuse: wildcards that cover the control plane, are
// too broad or cover another project's host, and exact hosts in another
// project's slice of the instance domain. They predate the checks and
// keep serving; this only surfaces them so an operator can act.
func HostClaimProblems(envs []kube.KusoEnvironment) []string {
	var out []string
	for i := range envs {
		e := &envs[i]
		if e.Spec.Kind != "preview" {
			exact := append([]string{e.Spec.Host}, e.Spec.AdditionalHosts...)
			for _, h := range exact {
				h = strings.ToLower(strings.TrimSpace(h))
				if h == "" {
					continue
				}
				if err := reservedHost(h, e.Spec.Project); err != nil {
					out = append(out, fmt.Sprintf("env %s: %v", e.Name, err))
				}
			}
		}
		for _, w := range e.Spec.WildcardDomains {
			h := strings.ToLower(w.Host)
			if err := reservedHost(h, e.Spec.Project); err != nil {
				out = append(out, fmt.Sprintf("env %s: %v", e.Name, err))
				continue
			}
			if err := hostConflict(envs, hostClaim{host: h}, e.Spec.Project, e.Name); err != nil {
				out = append(out, fmt.Sprintf("env %s: %v", e.Name, err))
			}
		}
	}
	return out
}

// validateResources refuses requests and limits the pod could not be made
// with, on a service or env scaled by sc.
func validateResources(res map[string]any, sc *kube.KusoScaleSpec) error {
	if err := kube.CheckResources(res); err != nil {
		return fmt.Errorf("%w: %s", ErrInvalid, err.Error())
	}
	if sc == nil || sc.Max <= sc.MinValue() {
		return nil
	}
	// The chart gives an autoscaled container without a CPU request this one.
	requests, _ := res["requests"].(map[string]any)
	limits, _ := res["limits"].(map[string]any)
	if v := limits["cpu"]; v != nil && requests["cpu"] == nil {
		if q, err := resource.ParseQuantity(fmt.Sprint(v)); err == nil && q.Cmp(resource.MustParse(defaultAutoscaleCPU)) < 0 {
			return fmt.Errorf("%w: resources: autoscaling (scale.max above scale.min) asks for 100m CPU when no request is set, above the cpu limit (%s); set resources.requests.cpu, or raise resources.limits.cpu", ErrInvalid, q.String())
		}
	}
	return nil
}

// checkDefaultLimits refuses a request above the limit the project's own
// namespace gives a container that names none: Kubernetes fills that limit
// in and then rejects the pod, so the new version never starts. What was
// already stored is no reason to refuse an edit.
func (s *Service) checkDefaultLimits(proj *kube.KusoProject, before, after map[string]any) error {
	if proj == nil || proj.Spec.Quota == nil || proj.Spec.Quota.Enabled == nil || !*proj.Spec.Quota.Enabled ||
		proj.Spec.Namespace == "" || proj.Spec.Namespace == s.Namespace || reflect.DeepEqual(before, after) {
		return nil
	}
	requests, _ := after["requests"].(map[string]any)
	limits, _ := after["limits"].(map[string]any)
	for _, r := range []struct{ name, limit string }{
		// The fallbacks are kusoproject's values.yaml.
		{"cpu", cmp.Or(proj.Spec.Quota.DefaultPodCPULimit, "1")},
		{"memory", cmp.Or(proj.Spec.Quota.DefaultPodMemoryLimit, "1Gi")},
	} {
		if requests[r.name] == nil || limits[r.name] != nil {
			continue
		}
		request, err := resource.ParseQuantity(fmt.Sprint(requests[r.name]))
		limit, lerr := resource.ParseQuantity(r.limit)
		if err == nil && lerr == nil && request.Cmp(limit) > 0 {
			return fmt.Errorf("%w: resources: the %s request (%s) is above the project's default %s limit (%s), which applies because resources.limits.%s is not set; set it to at least %s",
				ErrInvalid, r.name, request.String(), r.name, limit.String(), r.name, request.String())
		}
	}
	return nil
}

// validateNewResources is validateResources for an edit. What was stored
// before the rule existed is no reason to refuse the rest of the edit.
func validateNewResources(before, after map[string]any, scBefore, scAfter *kube.KusoScaleSpec) error {
	err := validateResources(after, scAfter)
	if err != nil && reflect.DeepEqual(before, after) && validateResources(before, scBefore) != nil {
		return nil
	}
	return err
}

// validateVolumes rejects what the env chart would otherwise drop
// silently: non-DNS-1123 names, relative or empty mount paths, and
// duplicate names or mount paths.
func validateVolumes(vols []VolumePatch) error {
	names := map[string]bool{}
	paths := map[string]bool{}
	for _, v := range vols {
		if errs := validation.IsDNS1123Label(v.Name); len(errs) > 0 {
			return fmt.Errorf("%w: volume name %q: must be lowercase letters, digits and dashes (max 63)", ErrInvalid, v.Name)
		}
		if v.Name == "kuso-files" {
			return fmt.Errorf("%w: volume name %q is used for mounted files", ErrInvalid, v.Name)
		}
		if !strings.HasPrefix(v.MountPath, "/") {
			return fmt.Errorf("%w: volume %q: mountPath must be an absolute path", ErrInvalid, v.Name)
		}
		if names[v.Name] {
			return fmt.Errorf("%w: volume name %q listed twice", ErrInvalid, v.Name)
		}
		if paths[v.MountPath] {
			return fmt.Errorf("%w: mountPath %q used by two volumes", ErrInvalid, v.MountPath)
		}
		if v.SizeGi < 0 {
			return fmt.Errorf("%w: volume %q: sizeGi must be >= 0", ErrInvalid, v.Name)
		}
		if err := validateVolumeBackup(v); err != nil {
			return err
		}
		names[v.Name], paths[v.MountPath] = true, true
	}
	return nil
}
