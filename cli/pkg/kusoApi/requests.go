package kusoApi

import "github.com/go-resty/resty/v2"

// Requests lists stored HTTP requests of one service, or of the whole
// project when service is empty.
func (k *KusoClient) Requests(project, service string, q map[string]string) (*resty.Response, error) {
	path := "/api/projects/" + esc(project)
	if service != "" {
		path += "/services/" + esc(service)
	}
	return k.client.Get(path + "/requests" + buildLogQuery(q))
}
