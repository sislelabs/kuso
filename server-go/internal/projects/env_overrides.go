package projects

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"k8s.io/apimachinery/pkg/util/validation"

	"kuso/server/internal/kube"
	"kuso/server/internal/redact"
)

// Origins of an env's value of one field group.
const (
	OriginService = "production"
	OriginEnv     = "this env"
)

// EnvOverrideField is one field group of an env: where its value comes
// from, the env's value and what following the service gives.
type EnvOverrideField struct {
	Field  string `json:"field"`
	Origin string `json:"origin"`
	// Value is the env's current value, keyed by env spec field.
	Value map[string]any `json:"value"`
	// ServiceValue is what the env runs when it follows the service; nil
	// when it can only be worked out by a deploy (files).
	ServiceValue map[string]any `json:"serviceValue,omitempty"`
	// Settable is whether PATCH accepts a value for it ("set"); the rest
	// can be pinned at their current value or reset.
	Settable bool `json:"settable"`
}

// EnvOverrides is what one env of a service keeps as its own.
type EnvOverrides struct {
	Service string             `json:"service"`
	Env     string             `json:"env"`
	EnvCR   string             `json:"envCR"`
	Fields  []EnvOverrideField `json:"fields"`
	// PinnedVars are the variables set for this env only.
	PinnedVars []string `json:"pinnedVars"`
	// VarsUnset are service variables this env does not get.
	VarsUnset []string          `json:"varsUnset"`
	BuildArgs map[string]string `json:"buildArgs"`
	// Warning is about the change that was just made.
	Warning string `json:"-"`
}

// PatchEnvOverridesRequest changes what an env keeps as its own.
type PatchEnvOverridesRequest struct {
	// Set gives env spec fields (by JSON name) a value of their own, which
	// pins their field group.
	Set map[string]json.RawMessage `json:"set,omitempty"`
	// Pin keeps field groups at their current value.
	Pin []string `json:"pin,omitempty"`
	// Reset puts field groups back to the service's value.
	Reset []string `json:"reset,omitempty"`
	// VarsUnset and BuildArgs replace the lists when present.
	VarsUnset *[]string          `json:"varsUnset,omitempty"`
	BuildArgs *map[string]string `json:"buildArgs,omitempty"`
}

// settableOverrideFields are the env spec fields PATCH takes a value for.
// The others need the validation their service-level editors do (placement
// labels, volume sizes, file sources, subscriptions), so they can only be
// pinned or reset here.
var settableOverrideFields = map[string]bool{
	"replicaCount": true, "autoscaling": true, "port": true, "command": true, "resources": true,
	"sleep": true, "stopped": true, "internal": true, "privateEgress": true, "platformApiEgress": true,
	"release": true, "snapshotBeforeDeploy": true, "healthcheck": true, "tcpLiveness": true,
}

// overrideEnv resolves the env of a service whose overrides are read or
// changed. Production is the service itself, and a preview is rebuilt
// from its base env on every push, so neither has overrides.
func (s *Service) overrideEnv(ctx context.Context, project, service, envName string) (*kube.KusoEnvironment, *kube.KusoService, string, error) {
	env, ns, err := s.accessEnv(ctx, project, service, envName)
	if err != nil {
		return nil, nil, "", err
	}
	svc, err := s.Kube.GetOwnedService(ctx, ns, project, env.Spec.Service)
	if err != nil {
		if kube.IsNotFoundOrNotOwned(err) {
			return nil, nil, "", fmt.Errorf("%w: service %s/%s", ErrNotFound, project, service)
		}
		return nil, nil, "", fmt.Errorf("get service: %w", err)
	}
	return env, svc, ns, nil
}

func refuseOverrideEnv(env *kube.KusoEnvironment) error {
	switch {
	case kube.IsProductionEnv(env):
		return fmt.Errorf("%w: production runs the service's own settings; change the service instead", ErrInvalid)
	case kube.IsPreviewEnv(env):
		return fmt.Errorf("%w: a preview is rebuilt from its base environment on every push; override the base environment instead", ErrConflict)
	}
	return nil
}

// GetEnvOverrides reads, per field group, whether env follows the service
// or keeps its own value.
func (s *Service) GetEnvOverrides(ctx context.Context, project, service, envName string) (*EnvOverrides, error) {
	env, svc, ns, err := s.overrideEnv(ctx, project, service, envName)
	if err != nil {
		return nil, err
	}
	return s.envOverridesOf(ctx, ns, project, svc, env), nil
}

func (s *Service) envOverridesOf(ctx context.Context, ns, project string, svc *kube.KusoService, env *kube.KusoEnvironment) *EnvOverrides {
	follow := s.followingSpec(ctx, ns, project, svc, env)
	out := &EnvOverrides{
		Service: kube.ServiceShort(project, svc.Name), Env: kube.EnvScope(env), EnvCR: env.Name,
		Fields: []EnvOverrideField{}, PinnedVars: slices.Clone(env.Spec.EnvOverrides), VarsUnset: []string{}, BuildArgs: map[string]string{},
	}
	if out.PinnedVars == nil {
		out.PinnedVars = []string{}
	}
	if o := env.Spec.Overrides; o != nil {
		out.VarsUnset = append(out.VarsUnset, o.VarsUnset...)
		maps.Copy(out.BuildArgs, o.BuildArgs)
	}
	for _, g := range OverrideFieldGroups {
		f := EnvOverrideField{Field: g, Origin: OriginService, Value: groupValues(&env.Spec, g), Settable: groupSettable(g)}
		if env.Spec.Overrides.HasField(g) {
			f.Origin = OriginEnv
		}
		switch g {
		case OverrideFiles:
		case OverrideSubscriptions:
			f.ServiceValue = map[string]any{"sharedEnvKeys": svc.Spec.SharedEnvKeys, "subscribedAddons": svc.Spec.SubscribedAddons}
		default:
			f.ServiceValue = groupValues(&follow, g)
		}
		out.Fields = append(out.Fields, f)
	}
	return out
}

// followingSpec is env's spec as computeEnvSpec stamps it with no override.
func (s *Service) followingSpec(ctx context.Context, ns, project string, svc *kube.KusoService, env *kube.KusoEnvironment) kube.KusoEnvironmentSpec {
	probe := *env
	probe.Spec.Overrides = nil
	in := envSpecInputs{Changed: allServiceFields(), SpreadPolicy: env.Spec.SpreadPolicy}
	if proj, err := s.Kube.GetKusoProject(ctx, s.Namespace, project); err == nil {
		in.PlacementProject, in.ProjectRequestLimits = proj, proj.Spec.RequestLimits
	} else {
		in.Changed.Placement, in.Changed.RequestLimits = false, false
	}
	return computeEnvSpec(svc, &probe, in)
}

func groupSettable(g string) bool {
	for name, class := range envSpecFieldClass {
		if class == g && settableOverrideFields[name] {
			return true
		}
	}
	return false
}

// groupValues is the group's fields of spec, keyed by JSON name.
func groupValues(spec *kube.KusoEnvironmentSpec, g string) map[string]any {
	out := map[string]any{}
	for name, class := range envSpecFieldClass {
		if class == g {
			out[name] = specField(spec, name)
		}
	}
	return out
}

// PatchEnvOverrides pins, sets or resets field groups of one env, and
// replaces its unset variables and build args. A reset re-stamps the
// group from the service in the same write path propagation uses.
func (s *Service) PatchEnvOverrides(ctx context.Context, project, service, envName string, req PatchEnvOverridesRequest) (*EnvOverrides, error) {
	setGroups, err := validateOverridePatch(req)
	if err != nil {
		return nil, err
	}
	env, svc, ns, err := s.overrideEnv(ctx, project, service, envName)
	if err != nil {
		return nil, err
	}
	if err := refuseOverrideEnv(env); err != nil {
		return nil, err
	}
	if req.VarsUnset != nil {
		if err := checkUnsettable(env, normalizeNames(*req.VarsUnset)); err != nil {
			return nil, err
		}
	}
	var limitsFrom *kube.KusoProject
	if req.Set["resources"] != nil {
		if limitsFrom, err = s.Kube.GetKusoProject(ctx, s.Namespace, project); err != nil {
			return nil, fmt.Errorf("get project: %w", err)
		}
	}
	ctx, rev := s.beginRevision(ctx)
	short := kube.ServiceShort(project, svc.Name)
	mu := s.lockService(project, short)
	warning := ""
	var before kube.KusoEnvironmentSpec
	updated, err := s.updateOwnedEnvWithRetry(ctx, ns, project, env.Name, func(e *kube.KusoEnvironment) error {
		// The closure replaces what it changes, so a shallow copy holds.
		before = e.Spec
		resourcesBefore, scaleBefore := e.Spec.Resources, envScale(&e.Spec)
		set, err := keptSetCommands(req.Set, &e.Spec)
		if err != nil {
			return err
		}
		if err := applySetFields(&e.Spec, set); err != nil {
			return err
		}
		if err := s.checkDefaultLimits(limitsFrom, resourcesBefore, e.Spec.Resources); err != nil {
			return err
		}
		warning = ScaleTriggerWarning(resourcesBefore, e.Spec.Resources, scaleBefore, envScale(&e.Spec))
		o := kube.KusoEnvOverrides{}
		if e.Spec.Overrides != nil {
			o = *e.Spec.Overrides
			o.Fields = slices.Clone(o.Fields)
		}
		for _, g := range append(slices.Clone(req.Pin), setGroups...) {
			if !slices.Contains(o.Fields, g) {
				o.Fields = append(o.Fields, g)
			}
		}
		o.Fields = slices.DeleteFunc(o.Fields, func(g string) bool { return slices.Contains(req.Reset, g) })
		sortOverrideGroups(o.Fields)
		if req.VarsUnset != nil {
			o.VarsUnset = normalizeNames(*req.VarsUnset)
		}
		if req.BuildArgs != nil {
			args, err := unmaskBuildArgs(*req.BuildArgs, o.BuildArgs)
			if err != nil {
				return err
			}
			o.BuildArgs = args
			if len(o.BuildArgs) == 0 {
				o.BuildArgs = nil
			}
		}
		e.Spec.Overrides = &o
		if len(o.Fields) == 0 && len(o.VarsUnset) == 0 && len(o.BuildArgs) == 0 {
			e.Spec.Overrides = nil
		}
		return nil
	})
	mu.Unlock()
	if err != nil {
		return nil, fmt.Errorf("update env: %w", err)
	}
	// A reset group, or a change of what the env unsets, takes the
	// service's values again: run the propagation for this env.
	if len(req.Reset) > 0 || req.VarsUnset != nil {
		changed := allServiceFields()
		changed.EnvVars = req.VarsUnset != nil || slices.Contains(req.Reset, OverrideSubscriptions)
		changed.Files = slices.Contains(req.Reset, OverrideFiles)
		if _, err := s.writeEnvs(ctx, ns, project, short, svc, changed, changedFields{}, nil, env.Name); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrPropagationPending, err)
		}
		// The propagation rewrote the reset groups' values; the informer
		// may not have seen that write yet.
		live, err := s.Kube.ListKusoEnvironmentsLive(ctx, ns, map[string]string{labelProject: project, labelService: short})
		if err != nil {
			return nil, fmt.Errorf("read env: %w", err)
		}
		for i := range live {
			if live[i].Name == updated.Name {
				updated = &live[i]
			}
		}
	}
	s.recordEnvOwnSettings(ctx, rev, project, &before, &updated.Spec, updated, req)
	// Built from the written object: a cache re-read can predate the write.
	out := s.envOverridesOf(ctx, ns, project, svc, updated)
	out.Warning = warning
	return out, nil
}

func validateOverridePatch(req PatchEnvOverridesRequest) ([]string, error) {
	var setGroups []string
	for name := range req.Set {
		g := envSpecFieldClass[name]
		if !IsOverrideFieldGroup(g) {
			return nil, fmt.Errorf("%w: %q is not a setting an environment can override", ErrInvalid, name)
		}
		if !settableOverrideFields[name] {
			return nil, fmt.Errorf("%w: %s can't be given a value here; pin %q to keep the environment's current value, or change it on the service", ErrInvalid, name, g)
		}
		if !slices.Contains(setGroups, g) {
			setGroups = append(setGroups, g)
		}
	}
	for _, g := range append(slices.Clone(req.Pin), req.Reset...) {
		if !IsOverrideFieldGroup(g) {
			return nil, fmt.Errorf("%w: unknown field %q (one of %s)", ErrInvalid, g, strings.Join(OverrideFieldGroups, ", "))
		}
	}
	for _, g := range req.Reset {
		if slices.Contains(req.Pin, g) || slices.Contains(setGroups, g) {
			return nil, fmt.Errorf("%w: %s is both kept and reset", ErrInvalid, g)
		}
	}
	if req.VarsUnset != nil {
		for _, n := range *req.VarsUnset {
			if strings.TrimSpace(n) == "" {
				return nil, fmt.Errorf("%w: an unset variable needs a name", ErrInvalid)
			}
			if errs := validation.IsEnvVarName(strings.TrimSpace(n)); len(errs) > 0 {
				return nil, fmt.Errorf("%w: %q is not a variable name: %s", ErrInvalid, n, errs[0])
			}
		}
	}
	if req.BuildArgs != nil {
		for k := range *req.BuildArgs {
			if strings.TrimSpace(k) == "" {
				return nil, fmt.Errorf("%w: a build arg needs a name", ErrInvalid)
			}
		}
		if err := validateBuildArgs(*req.BuildArgs); err != nil {
			return nil, err
		}
	}
	return setGroups, nil
}

// applySetFields writes JSON values onto the named spec fields, checking
// them the way the service-level editors do.
func applySetFields(spec *kube.KusoEnvironmentSpec, set map[string]json.RawMessage) error {
	if len(set) == 0 {
		return nil
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		return err
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return err
	}
	maps.Copy(m, set)
	raw, err = json.Marshal(m)
	if err != nil {
		return err
	}
	// Strict on what was sent only: the stored spec can hold fields this
	// version doesn't know.
	sent, err := json.Marshal(set)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(sent))
	dec.DisallowUnknownFields()
	if err := dec.Decode(new(kube.KusoEnvironmentSpec)); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	var next kube.KusoEnvironmentSpec
	if err := json.Unmarshal(raw, &next); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if _, ok := set["port"]; ok {
		if err := validatePort(next.Port, false); err != nil {
			return err
		}
	}
	if _, ok := set["replicaCount"]; ok && next.ReplicaCountValue() < 0 {
		return fmt.Errorf("%w: replicaCount must be >= 0", ErrInvalid)
	}
	if _, ok := set["healthcheck"]; ok && next.Healthcheck != nil {
		if next.Healthcheck, err = normalizeHealthcheck(*next.Healthcheck); err != nil {
			return err
		}
	}
	if _, ok := set["release"]; ok && next.Release != nil {
		if len(next.Release.Command) == 0 {
			next.Release = nil
		} else if next.Release.TimeoutSeconds, err = releaseTimeoutSeconds(next.Release.TimeoutSeconds, spec.Release); err != nil {
			return err
		}
	}
	_, setsResources := set["resources"]
	_, setsScale := set["autoscaling"]
	if setsResources || setsScale {
		if err := validateNewResources(spec.Resources, next.Resources, envScale(spec), envScale(&next)); err != nil {
			return err
		}
	}
	if err := checkSetScale(&next, set); err != nil {
		return err
	}
	*spec = next
	return nil
}

// checkSetScale applies the service's scale rules to the replicas an env
// ends up with when set changes something they depend on.
func checkSetScale(spec *kube.KusoEnvironmentSpec, set map[string]json.RawMessage) error {
	sets := func(names ...string) bool {
		return slices.ContainsFunc(names, func(n string) bool { _, ok := set[n]; return ok })
	}
	sc := envScale(spec)
	if sets("autoscaling") && spec.Autoscaling != nil {
		if err := validateScalePatch(&PatchScaleRequest{Min: sc.Min, Max: &sc.Max, TargetCPU: &sc.TargetCPU}); err != nil {
			return err
		}
		if err := validateScaleSpeed(sc.ScaleUpStabilizationSeconds, sc.ScaleUpPods, sc.ScaleUpPercent, sc.ScaleDownStabilizationSeconds); err != nil {
			return err
		}
	}
	if sets("autoscaling", "resources") {
		if err := validateScaleCeiling(sc, spec.Resources); err != nil {
			return err
		}
	}
	if sets("autoscaling", "replicaCount") {
		if err := ValidateVolumeScale(spec.Volumes, sc); err != nil {
			return err
		}
	}
	if sets("autoscaling", "replicaCount", "sleep") && spec.Sleep != nil {
		return validateSleepScale(&kube.KusoServiceSleep{Enabled: spec.Sleep.Enabled}, sc)
	}
	return nil
}

// envScale is the service scale block that gives an env its replicas, with
// the chart's defaults for what the autoscaling block leaves out.
func envScale(spec *kube.KusoEnvironmentSpec) *kube.KusoScaleSpec {
	sc := &kube.KusoScaleSpec{Max: spec.ReplicaCountValue()}
	sc.SetMin(sc.Max)
	a := spec.Autoscaling
	if a == nil || !a.Enabled {
		return sc
	}
	sc.SetMin(cmp.Or(a.MinReplicas, 1))
	sc.Max = cmp.Or(a.MaxReplicas, 5)
	sc.TargetCPU = a.TargetCPUUtilizationPercentage
	sc.ScaleUpStabilizationSeconds, sc.ScaleDownStabilizationSeconds = a.ScaleUpStabilizationSeconds, a.ScaleDownStabilizationSeconds
	sc.ScaleUpPods, sc.ScaleUpPercent = a.ScaleUpPods, a.ScaleUpPercent
	return sc
}

// Mask blanks the values that can be credentials: build args, the contents
// of mounted files and what commands hold inline.
func (o *EnvOverrides) Mask() {
	MaskBuildArgs(o.BuildArgs)
	for _, f := range o.Fields {
		for _, v := range []map[string]any{f.Value, f.ServiceValue} {
			if cmd, ok := v["command"].([]string); ok {
				v["command"] = redact.Argv(cmd)
			}
			if rel, ok := v["release"].(*kube.KusoReleaseSpec); ok {
				v["release"] = RedactRelease(rel)
			}
		}
		if files, ok := f.Value["files"].([]kube.KusoEnvFile); ok {
			files = slices.Clone(files)
			MaskEnvFiles(files)
			f.Value["files"] = files
		}
	}
}

func sortOverrideGroups(gs []string) {
	sort.SliceStable(gs, func(i, j int) bool {
		return slices.Index(OverrideFieldGroups, gs[i]) < slices.Index(OverrideFieldGroups, gs[j])
	})
}

func normalizeNames(in []string) []string {
	var out []string
	for _, n := range in {
		if n = strings.TrimSpace(n); n != "" && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}
