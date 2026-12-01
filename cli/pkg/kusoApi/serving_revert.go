package kusoApi

import "github.com/go-resty/resty/v2"

// ServingChange is one thing going back to the serving config changes.
type ServingChange struct {
	Field  string `json:"field"`
	Name   string `json:"name,omitempty"`
	Action string `json:"action"`
	From   string `json:"from,omitempty"`
	To     string `json:"to,omitempty"`
	Scope  string `json:"scope"`
}

// ServingRevert is the plan to go back to what the version still serving runs.
type ServingRevert struct {
	Environment       string          `json:"environment"`
	Available         bool            `json:"available"`
	Reason            string          `json:"reason,omitempty"`
	Token             string          `json:"token,omitempty"`
	ServingSince      string          `json:"servingSince,omitempty"`
	ServingImage      string          `json:"servingImage,omitempty"`
	Changes           []ServingChange `json:"changes"`
	Kept              []string        `json:"kept"`
	OtherEnvironments []string        `json:"otherEnvironments"`
	Target            string          `json:"target,omitempty"`
}

func (k *KusoClient) PreviewServingRevert(project, service, env string) (*resty.Response, error) {
	return k.client.Get(envAccessPath(project, service, env, "serving-revert"))
}

func (k *KusoClient) ApplyServingRevert(project, service, env, token string) (*resty.Response, error) {
	k.client.SetBody(map[string]string{"token": token})
	return k.client.Post(envAccessPath(project, service, env, "serving-revert"))
}
