package projects

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"

	"kuso/server/internal/kube"
)

// overridePatchField maps each settable override field to the
// PatchServiceRequest field that changes it on the service, so the
// overrides route is refused exactly what a service PATCH is.
var overridePatchField = map[string]string{
	"replicaCount": "Scale", "autoscaling": "Scale", "port": "Port", "command": "Command",
	"resources": "Resources", "sleep": "Sleep", "stopped": "Stopped", "internal": "Internal",
	"privateEgress": "PrivateEgress", "platformApiEgress": "PlatformAPIEgress", "release": "Release",
	"snapshotBeforeDeploy": "SnapshotBeforeDeploy", "healthcheck": "Healthcheck", "tcpLiveness": "Healthcheck",
}

// ConfinedOverrideRefused lists what req sets or resets that access
// limited to environments may not change (ConfinedPatchRefused).
func ConfinedOverrideRefused(req PatchEnvOverridesRequest) []string {
	var out []string
	for name := range req.Set {
		if !confinedPatchFields[overridePatchField[name]] {
			out = append(out, name)
		}
	}
	for _, g := range req.Reset {
		for name, class := range envSpecFieldClass {
			if class == g && settableOverrideFields[name] && !confinedPatchFields[overridePatchField[name]] && !slices.Contains(out, name) {
				out = append(out, name)
			}
		}
	}
	sort.Strings(out)
	return out
}

// EnvOverrideExecFields returns the execution-bearing fields req would
// change on the env (ExecPatchFields): its command, release hook and
// build args.
func (s *Service) EnvOverrideExecFields(ctx context.Context, project, service, envName string, req PatchEnvOverridesRequest) ([]string, error) {
	env, _, _, err := s.overrideEnv(ctx, project, service, envName)
	if err != nil {
		return nil, err
	}
	return overrideExecFields(&env.Spec, req)
}

func overrideExecFields(cur *kube.KusoEnvironmentSpec, req PatchEnvOverridesRequest) ([]string, error) {
	set, err := keptSetCommands(req.Set, cur)
	if err != nil {
		return nil, err
	}
	req.Set = set
	var out []string
	if raw, ok := req.Set["command"]; ok {
		var cmd []string
		if err := json.Unmarshal(raw, &cmd); err != nil {
			return nil, fmt.Errorf("%w: command: %v", ErrInvalid, err)
		}
		if !slices.Equal(cmd, cur.Command) {
			out = append(out, ExecFieldCommand)
		}
	}
	if raw, ok := req.Set["release"]; ok {
		var rel *kube.KusoReleaseSpec
		if err := json.Unmarshal(raw, &rel); err != nil {
			return nil, fmt.Errorf("%w: release: %v", ErrInvalid, err)
		}
		var curCmd []string
		if cur.Release != nil {
			curCmd = cur.Release.Command
		}
		// Removing the hook runs nothing.
		if rel != nil && len(rel.Command) > 0 && !slices.Equal(rel.Command, curCmd) {
			out = append(out, ExecFieldRelease)
		}
	}
	if req.BuildArgs != nil {
		var curArgs map[string]string
		if cur.Overrides != nil {
			curArgs = cur.Overrides.BuildArgs
		}
		if BuildArgsChanged(curArgs, *req.BuildArgs) {
			out = append(out, ExecFieldBuildArgs)
		}
	}
	return out, nil
}
