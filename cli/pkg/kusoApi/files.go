package kusoApi

import (
	"net/url"

	"github.com/go-resty/resty/v2"
)

// ServiceFile is one file kuso mounts into a service's containers. Missing
// are the environments that don't mount it, because its secret isn't set
// there.
type ServiceFile struct {
	Path      string   `json:"path"`
	Content   string   `json:"content,omitempty"`
	SecretKey string   `json:"secretKey,omitempty"`
	Mode      string   `json:"mode,omitempty"`
	Missing   []string `json:"missing,omitempty"`
}

func filesPath(project, service string) string {
	return "/api/projects/" + esc(project) + "/services/" + esc(service) + "/files"
}

func (k *KusoClient) ListFiles(project, service string) (*resty.Response, error) {
	return k.client.Get(filesPath(project, service))
}

func (k *KusoClient) SetFile(project, service string, f ServiceFile) (*resty.Response, error) {
	f.Missing = nil
	k.client.SetBody(f)
	return k.client.Put(filesPath(project, service))
}

func (k *KusoClient) DeleteFile(project, service, path string) (*resty.Response, error) {
	return k.client.Delete(filesPath(project, service) + "?path=" + url.QueryEscape(path))
}
