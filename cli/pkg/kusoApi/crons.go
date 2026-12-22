// KusoCron API client. Mirrors /api/projects/{p}/services/{s}/crons.
package kusoApi

import (
	"strconv"

	"github.com/go-resty/resty/v2"
)

func (k *KusoClient) ListCrons(project string) (*resty.Response, error) {
	return k.client.Get("/api/projects/" + esc(project) + "/crons")
}

func (k *KusoClient) ListCronsForService(project, service string) (*resty.Response, error) {
	return k.client.Get("/api/projects/" + esc(project) + "/services/" + esc(service) + "/crons")
}

func (k *KusoClient) GetCron(project, service, name string) (*resty.Response, error) {
	return k.client.Get("/api/projects/" + esc(project) + "/services/" + esc(service) + "/crons/" + esc(name))
}

func (k *KusoClient) AddCron(project, service string, req CreateCronRequest) (*resty.Response, error) {
	k.client.SetBody(req)
	return k.client.Post("/api/projects/" + esc(project) + "/services/" + esc(service) + "/crons")
}

func (k *KusoClient) UpdateCron(project, service, name string, req UpdateCronRequest) (*resty.Response, error) {
	k.client.SetBody(req)
	return k.client.Patch("/api/projects/" + esc(project) + "/services/" + esc(service) + "/crons/" + esc(name))
}

func (k *KusoClient) DeleteCron(project, service, name string) (*resty.Response, error) {
	return k.client.Delete("/api/projects/" + esc(project) + "/services/" + esc(service) + "/crons/" + esc(name))
}

func (k *KusoClient) SyncCron(project, service, name string) (*resty.Response, error) {
	return k.client.Post("/api/projects/" + esc(project) + "/services/" + esc(service) + "/crons/" + esc(name) + "/sync")
}

// AddProjectCron creates a kind=http or kind=command cron at the
// project level (no parent service required).
func (k *KusoClient) AddProjectCron(project string, req CreateProjectCronRequest) (*resty.Response, error) {
	k.client.SetBody(req)
	return k.client.Post("/api/projects/" + esc(project) + "/crons")
}

// UpdateProjectCron PATCHes a project-scoped cron in place — same
// CR identity, helm-operator does an in-place update so the cronjob
// doesn't briefly disappear.
func (k *KusoClient) UpdateProjectCron(project, name string, req UpdateProjectCronRequest) (*resty.Response, error) {
	k.client.SetBody(req)
	return k.client.Patch("/api/projects/" + esc(project) + "/crons/" + esc(name))
}

// DeleteProjectCron removes a project-scoped cron. Service-attached
// crons go through DeleteCron (different CR-name shape).
func (k *KusoClient) DeleteProjectCron(project, name string) (*resty.Response, error) {
	return k.client.Delete("/api/projects/" + esc(project) + "/crons/" + esc(name))
}

// cronPath is the API path of a service cron, or of a project cron when
// service is empty.
func cronPath(project, service, name string) string {
	if service == "" {
		return "/api/projects/" + esc(project) + "/crons/" + esc(name)
	}
	return "/api/projects/" + esc(project) + "/services/" + esc(service) + "/crons/" + esc(name)
}

// RunCron starts the cron's job now. 202 {"name","phase"}.
func (k *KusoClient) RunCron(project, service, name string) (*resty.Response, error) {
	return k.client.Post(cronPath(project, service, name) + "/run")
}

func (k *KusoClient) ListCronRuns(project, service, name string) (*resty.Response, error) {
	return k.client.Get(cronPath(project, service, name) + "/runs")
}

func (k *KusoClient) CronRunLogs(project, service, name, run string, lines int) (*resty.Response, error) {
	return k.client.Get(cronPath(project, service, name) + "/runs/" + esc(run) + "/logs?lines=" + strconv.Itoa(lines))
}
