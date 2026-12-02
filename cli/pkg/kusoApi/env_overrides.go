package kusoApi

import (
	"encoding/json"

	"github.com/go-resty/resty/v2"
)

// EnvOverrideField is one field group of an environment. Origin is
// "production" when the environment follows the service, "this env" when it
// keeps its own value.
type EnvOverrideField struct {
	Field        string         `json:"field"`
	Origin       string         `json:"origin"`
	Value        map[string]any `json:"value"`
	ServiceValue map[string]any `json:"serviceValue,omitempty"`
	Settable     bool           `json:"settable"`
}

// EnvOverrides is GET .../envs/{env}/overrides.
type EnvOverrides struct {
	Service    string             `json:"service"`
	Env        string             `json:"env"`
	EnvCR      string             `json:"envCR"`
	Fields     []EnvOverrideField `json:"fields"`
	PinnedVars []string           `json:"pinnedVars"`
	VarsUnset  []string           `json:"varsUnset"`
	BuildArgs  map[string]string  `json:"buildArgs"`
}

// PatchEnvOverridesRequest is the body of PATCH .../envs/{env}/overrides.
type PatchEnvOverridesRequest struct {
	Set       map[string]json.RawMessage `json:"set,omitempty"`
	Pin       []string                   `json:"pin,omitempty"`
	Reset     []string                   `json:"reset,omitempty"`
	VarsUnset *[]string                  `json:"varsUnset,omitempty"`
	BuildArgs *map[string]string         `json:"buildArgs,omitempty"`
}

func (k *KusoClient) GetEnvOverrides(project, service, env string) (*resty.Response, error) {
	return k.client.Get(envAccessPath(project, service, env, "overrides"))
}

func (k *KusoClient) PatchEnvOverrides(project, service, env string, req PatchEnvOverridesRequest) (*resty.Response, error) {
	k.client.SetBody(req)
	return k.client.Patch(envAccessPath(project, service, env, "overrides"))
}
