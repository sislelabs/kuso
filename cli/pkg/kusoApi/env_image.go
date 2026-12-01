package kusoApi

import "github.com/go-resty/resty/v2"

// DeployImageRequest is the body of PUT .../envs/{env}/image.
type DeployImageRequest struct {
	Tag            string `json:"tag"`
	Repository     string `json:"repository,omitempty"`
	SkipImageCheck bool   `json:"skipImageCheck,omitempty"`
}

// PromoteImageRequest is the body of POST .../promote.
type PromoteImageRequest struct {
	From  string `json:"from"`
	To    string `json:"to,omitempty"`
	Force bool   `json:"force,omitempty"`
}

// DeployImageResult is what an image deploy or promotion did. Pending means
// the image waits for the environment's release hook; ScanPending that its
// vulnerability scan has not finished.
type DeployImageResult struct {
	Service     string `json:"service"`
	Environment string `json:"environment"`
	Image       string `json:"image"`
	Digest      string `json:"digest,omitempty"`
	Build       string `json:"build,omitempty"`
	Pending     bool   `json:"pending,omitempty"`
	Unchanged   bool   `json:"unchanged,omitempty"`
	ScanPending bool   `json:"scanPending,omitempty"`
}

func (k *KusoClient) DeployEnvImage(project, service, env string, req DeployImageRequest) (*resty.Response, error) {
	k.client.SetBody(req)
	return k.client.Put(envAccessPath(project, service, env, "image"))
}

func (k *KusoClient) FollowServiceImage(project, service, env string) (*resty.Response, error) {
	return k.client.Delete(envAccessPath(project, service, env, "image"))
}

func (k *KusoClient) PromoteImage(project, service string, req PromoteImageRequest) (*resty.Response, error) {
	k.client.SetBody(req)
	return k.client.Post("/api/projects/" + esc(project) + "/services/" + esc(service) + "/promote")
}
