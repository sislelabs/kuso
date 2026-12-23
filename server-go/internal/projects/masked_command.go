package projects

import (
	"encoding/json"
	"fmt"
	"slices"

	"kuso/server/internal/kube"
	"kuso/server/internal/redact"
)

// Start, release, static build and preview seed commands can hold inline
// credentials, so callers without secrets:read get them redacted. One sent
// back as it was read keeps the stored command.

// RedactRelease returns a copy of r with its command redacted.
func RedactRelease(r *kube.KusoReleaseSpec) *kube.KusoReleaseSpec {
	if r == nil {
		return nil
	}
	out := *r
	out.Command = redact.Argv(r.Command)
	return &out
}

// RedactStatic returns a copy of s with its build command redacted.
func RedactStatic(s *kube.KusoStaticSpec) *kube.KusoStaticSpec {
	if s == nil {
		return nil
	}
	out := *s
	out.BuildCmd = redact.Command(s.BuildCmd)
	return &out
}

// RedactPreviews returns a copy of p with its seed command redacted and its
// variables' values masked.
func RedactPreviews(p *kube.KusoServicePreviews) *kube.KusoServicePreviews {
	if p == nil {
		return nil
	}
	out := *p
	out.Seed = redact.Command(p.Seed)
	out.PreviewEnvVars = slices.Clone(p.PreviewEnvVars)
	for i := range out.PreviewEnvVars {
		if out.PreviewEnvVars[i].Value != "" {
			out.PreviewEnvVars[i].Value = EnvMaskSentinel
		}
	}
	return &out
}

// WithKeptCommands is req with every redacted command replaced by cur's.
func (req PatchServiceRequest) WithKeptCommands(cur *kube.KusoServiceSpec) (PatchServiceRequest, error) {
	if req.Command != nil {
		cmd, err := keepCommand("command", *req.Command, cur.Command)
		if err != nil {
			return req, err
		}
		req.Command = &cmd
	}
	if req.Release != nil {
		rel := *req.Release
		var err error
		if rel.Command, err = keepCommand("release.command", rel.Command, releaseCommand(cur.Release)); err != nil {
			return req, err
		}
		req.Release = &rel
	}
	if req.Static != nil {
		st, stored := *req.Static, ""
		if cur.Static != nil {
			stored = cur.Static.BuildCmd
		}
		var err error
		if st.BuildCmd, err = redact.KeepCommand(st.BuildCmd, stored); err != nil {
			return req, fmt.Errorf("%w: static.buildCmd %v", ErrInvalid, err)
		}
		req.Static = &st
	}
	if req.Previews != nil && req.Previews.Seed != nil {
		p, stored := *req.Previews, ""
		if cur.Previews != nil {
			stored = cur.Previews.Seed
		}
		seed, err := redact.KeepCommand(*p.Seed, stored)
		if err != nil {
			return req, fmt.Errorf("%w: previews.seed %v", ErrInvalid, err)
		}
		p.Seed = &seed
		req.Previews = &p
	}
	return req, nil
}

func keepCommand(field string, in, stored []string) ([]string, error) {
	out, err := redact.KeepArgv(in, stored)
	if err != nil {
		return nil, fmt.Errorf("%w: %s %v", ErrInvalid, field, err)
	}
	return out, nil
}

func releaseCommand(r *kube.KusoReleaseSpec) []string {
	if r == nil {
		return nil
	}
	return r.Command
}

// redactedCommands is req as a preview shows it.
func (req PatchServiceRequest) redactedCommands() PatchServiceRequest {
	if req.Command != nil {
		cmd := redact.Argv(*req.Command)
		req.Command = &cmd
	}
	if req.Release != nil {
		rel := *req.Release
		rel.Command = redact.Argv(rel.Command)
		req.Release = &rel
	}
	if req.Static != nil {
		st := *req.Static
		st.BuildCmd = redact.Command(st.BuildCmd)
		req.Static = &st
	}
	return req
}

// keptSetCommands is WithKeptCommands for the fields of an override PATCH.
func keptSetCommands(set map[string]json.RawMessage, cur *kube.KusoEnvironmentSpec) (map[string]json.RawMessage, error) {
	out := make(map[string]json.RawMessage, len(set))
	for name, raw := range set {
		out[name] = raw
		var kept any
		switch name {
		case "command":
			var cmd []string
			if json.Unmarshal(raw, &cmd) != nil || cmd == nil {
				continue // applySetFields reports it
			}
			cmd, err := keepCommand("command", cmd, cur.Command)
			if err != nil {
				return nil, err
			}
			kept = cmd
		case "release":
			// A map, so a misspelled key still reaches the strict decoder.
			var rel map[string]any
			var cmd struct{ Command []string }
			if json.Unmarshal(raw, &rel) != nil || json.Unmarshal(raw, &cmd) != nil || cmd.Command == nil {
				continue
			}
			argv, err := keepCommand("release.command", cmd.Command, releaseCommand(cur.Release))
			if err != nil {
				return nil, err
			}
			rel["command"] = argv
			kept = rel
		default:
			continue
		}
		b, err := json.Marshal(kept)
		if err != nil {
			return nil, err
		}
		out[name] = b
	}
	return out, nil
}
