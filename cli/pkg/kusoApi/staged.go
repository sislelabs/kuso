// Staged service edits: what someone changed in the web UI but hasn't
// deployed yet. Mirrors /api/projects/{project}/staged in server-go.

package kusoApi

import "github.com/go-resty/resty/v2"

func (k *KusoClient) ListStagedChanges(project string) (*resty.Response, error) {
	return k.client.Get("/api/projects/" + esc(project) + "/staged")
}

// DiscardStagedChanges drops the caller's own staged edits: one service's,
// or the whole project's when service is "".
func (k *KusoClient) DiscardStagedChanges(project, service string) (*resty.Response, error) {
	path := "/api/projects/" + esc(project) + "/staged"
	if service != "" {
		path += "/" + esc(service)
	}
	return k.client.Delete(path)
}
