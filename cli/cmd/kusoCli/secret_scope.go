package kusoCli

import (
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
)

// secretReach is which environments a secret write without --env touches.
type secretReach struct {
	reached  []string // read the service's shared Secret
	separate []string // keep a value of their own
}

// reachOfSecret works out where a write of key on service lands. The
// environments made with `kuso environment create` run a copy of the service
// with its own Secret, and previews never get production's.
func reachOfSecret(project, service, key string) secretReach {
	if env := namedSecretEnv(); env != "" {
		return secretReach{reached: []string{env}}
	}
	resp, err := api.GetEnvironments(project)
	if checkRespErr(resp, err) != nil {
		return secretReach{}
	}
	var envs []map[string]any
	if json.Unmarshal(resp.Body(), &envs) != nil {
		return secretReach{}
	}
	var r secretReach
	for _, e := range envs {
		meta := mapAt(e, "metadata")
		group := asString(mapAt(meta, "labels")[labelEnvGroup])
		if group == "" {
			group = "production"
		}
		own := short(asString(mapAt(e, "spec")["service"]), project) == service
		source := short(asString(mapAt(meta, "annotations")[annGroupSource]), project)
		switch {
		case !own && source != service:
		case !own, asString(mapAt(e, "spec")["kind"]) == "preview", group != "production" && hasOwnSecret(project, service, group, key):
			r.separate = append(r.separate, group)
		default:
			r.reached = append(r.reached, group)
		}
	}
	slices.Sort(r.reached)
	slices.Sort(r.separate)
	r.reached, r.separate = slices.Compact(r.reached), slices.Compact(r.separate)
	return r
}

// namedSecretEnv is the one environment the command names, "" for none.
func namedSecretEnv() string {
	if envCopyTarget != nil {
		return envCopyTarget.group
	}
	return secretEnvFlag
}

func hasOwnSecret(project, service, env, key string) bool {
	if key == "" {
		return false
	}
	resp, err := api.ListSecrets(project, service, env)
	if checkRespErr(resp, err) != nil {
		return false
	}
	var data struct {
		Keys []string `json:"keys"`
	}
	return json.Unmarshal(resp.Body(), &data) == nil && slices.Contains(data.Keys, key)
}

func (r secretReach) String() string {
	if len(r.reached) == 0 {
		return "the service's own environments"
	}
	return strings.Join(r.reached, ", ")
}

// noteSeparate names the environments a write left as they were.
func (r secretReach) noteSeparate(w io.Writer) {
	if len(r.separate) == 0 {
		return
	}
	fmt.Fprintf(w, "Not changed: %s. An environment with its own secrets is changed with --env, e.g. --env %s.\n", strings.Join(r.separate, ", "), r.separate[0])
}
