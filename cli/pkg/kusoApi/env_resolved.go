package kusoApi

import "github.com/go-resty/resty/v2"

// ResolvedEnv is GET .../envs/{env}/resolved: the plaintext environment of
// one env, plus the addons its values may point at.
type ResolvedEnv struct {
	Environment string           `json:"environment"`
	Name        string           `json:"name"`
	Production  bool             `json:"production"`
	Vars        []ResolvedEnvVar `json:"vars"`
	Unresolved  []string         `json:"unresolved"`
	// Withheld names values the caller may not read.
	Withheld []string        `json:"withheld,omitempty"`
	Addons   []ResolvedAddon `json:"addons"`
}

// ResolvedEnvVar: Exec marks a name that loads or chooses code.
type ResolvedEnvVar struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Source string `json:"source"`
	Exec   bool   `json:"exec,omitempty"`
}

type ResolvedAddon struct {
	Project          string `json:"project"`
	Name             string `json:"name"`
	Kind             string `json:"kind"`
	Host             string `json:"host"`
	Namespace        string `json:"namespace"`
	HA               bool   `json:"ha,omitempty"`
	InCluster        bool   `json:"inCluster"`
	Mounted          bool   `json:"mounted"`
	UsedByProduction bool   `json:"usedByProduction"`
	// Tunnel: the caller may open a tunnel to it. Nil from a server that
	// doesn't say.
	Tunnel *bool `json:"tunnel,omitempty"`
}

func (k *KusoClient) GetResolvedEnv(project, service, env string) (*resty.Response, error) {
	return k.client.Get(envAccessPath(project, service, env, "resolved"))
}
