package projects

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sort"
	"strings"

	"kuso/server/internal/kube"
	"kuso/server/internal/redact"
)

// envOwnSettings is what an env keeps as its own, as a revision stores it:
// the pinned groups, the value of each of their settable fields, the unset
// variables and the build args. Commands are stored redacted and build arg
// values masked; a replay keeps the stored value where it still matches.
type envOwnSettings struct {
	Fields    []string                   `json:"fields"`
	VarsUnset []string                   `json:"varsUnset"`
	BuildArgs map[string]string          `json:"buildArgs,omitempty"`
	Values    map[string]json.RawMessage `json:"values,omitempty"`
}

func envOwnSettingsOf(spec *kube.KusoEnvironmentSpec) envOwnSettings {
	st := envOwnSettings{Fields: []string{}, VarsUnset: []string{}}
	o := spec.Overrides
	if o == nil {
		return st
	}
	st.Fields = append(st.Fields, o.Fields...)
	st.VarsUnset = append(st.VarsUnset, o.VarsUnset...)
	if len(o.BuildArgs) > 0 {
		st.BuildArgs = maps.Clone(o.BuildArgs)
		MaskBuildArgs(st.BuildArgs)
	}
	for name, class := range envSpecFieldClass {
		if !settableOverrideFields[name] || !slices.Contains(o.Fields, class) {
			continue
		}
		var v any
		switch name {
		case "command":
			v = redact.Argv(spec.Command)
		case "release":
			v = RedactRelease(spec.Release)
		default:
			v = specField(spec, name)
		}
		raw, err := json.Marshal(v)
		if err != nil {
			continue
		}
		if st.Values == nil {
			st.Values = map[string]json.RawMessage{}
		}
		st.Values[name] = raw
	}
	return st
}

// replayRequest is the PATCH that takes an env from cur back to st.
// Groups with no settable field are pinned at the value they have now.
func (st envOwnSettings) replayRequest(cur *kube.KusoEnvironmentSpec) PatchEnvOverridesRequest {
	req := PatchEnvOverridesRequest{Set: st.Values, Pin: st.Fields}
	if cur.Overrides != nil {
		for _, g := range cur.Overrides.Fields {
			if !slices.Contains(st.Fields, g) {
				req.Reset = append(req.Reset, g)
			}
		}
	}
	unset, args := slices.Clone(st.VarsUnset), maps.Clone(st.BuildArgs)
	if unset == nil {
		unset = []string{}
	}
	if args == nil {
		args = map[string]string{}
	}
	req.VarsUnset, req.BuildArgs = &unset, &args
	return req
}

func overridesSummary(req PatchEnvOverridesRequest) string {
	var parts []string
	add := func(verb string, names []string) {
		if len(names) > 0 {
			names = slices.Clone(names)
			sort.Strings(names)
			parts = append(parts, verb+" "+strings.Join(names, ", "))
		}
	}
	add("set", slices.Collect(maps.Keys(req.Set)))
	add("keep", req.Pin)
	add("reset", req.Reset)
	if req.VarsUnset != nil {
		parts = append(parts, fmt.Sprintf("%d unset variables", len(normalizeNames(*req.VarsUnset))))
	}
	if req.BuildArgs != nil {
		parts = append(parts, fmt.Sprintf("%d build args", len(*req.BuildArgs)))
	}
	return strings.Join(parts, "; ")
}

func (s *Service) recordEnvOwnSettings(ctx context.Context, rev *revisionScope, project string, before, after *kube.KusoEnvironmentSpec, env *kube.KusoEnvironment, req PatchEnvOverridesRequest) {
	short, suffix, ok := kube.ServiceEnvRef(project, env)
	if !ok {
		short, suffix = shortServiceName(project, env.Spec.Service), env.Name
	}
	was, now := envOwnSettingsOf(before), envOwnSettingsOf(after)
	// Masked values hide a change of a build arg or of a credential in a
	// command, so compare what the env really holds.
	if reflect.DeepEqual(was, now) && reflect.DeepEqual(before.Overrides, after.Overrides) &&
		slices.Equal(before.Command, after.Command) && reflect.DeepEqual(before.Release, after.Release) {
		return
	}
	rev.record(ctx, project, "environment", envRevisionName(project, short, suffix),
		"env "+envShownName(project, env, suffix)+" overrides: "+overridesSummary(req),
		revisionSnapshot{Op: revOpEnvSettings, Service: short, Env: suffix, Settings: &now,
			Before: &revisionSnapshot{Op: revOpEnvSettings, Service: short, Env: suffix, Settings: &was}})
}

func (s *Service) replayEnvOwnSettings(ctx context.Context, project string, snap revisionSnapshot) error {
	if snap.Settings == nil {
		return fmt.Errorf("%w: snapshot has no settings", ErrInvalid)
	}
	env, _, _, err := s.overrideEnv(ctx, project, snap.Service, snap.Env)
	if err != nil {
		return err
	}
	_, err = s.PatchEnvOverrides(ctx, project, snap.Service, snap.Env, snap.Settings.replayRequest(&env.Spec))
	return err
}

// envOwnSettingsExecFields lists the execution-bearing fields a replay of
// snap would change on its env.
func (s *Service) envOwnSettingsExecFields(ctx context.Context, project string, snap revisionSnapshot) ([]string, error) {
	env, _, _, err := s.overrideEnv(ctx, project, snap.Service, snap.Env)
	if err != nil {
		return nil, err
	}
	return overrideExecFields(&env.Spec, snap.Settings.replayRequest(&env.Spec))
}
