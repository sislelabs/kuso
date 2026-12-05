package kusoApi

import (
	"net/url"
	"strconv"

	"github.com/go-resty/resty/v2"

	apiv1 "github.com/sislelabs/kuso/api/apiv1"
)

// GenerateSecretRequest is POST .../secrets/generate. The value is made
// on the server and never comes back.
type GenerateSecretRequest struct {
	Key       string `json:"key"`
	Env       string `json:"env,omitempty"`
	Format    string `json:"format,omitempty"`
	Length    int    `json:"length,omitempty"`
	IfMissing bool   `json:"ifMissing,omitempty"`
	Force     bool   `json:"force,omitempty"`
}

func (k *KusoClient) GenerateSecret(project, service string, req GenerateSecretRequest) (*resty.Response, error) {
	k.client.SetBody(req)
	return k.client.Post("/api/projects/" + esc(project) + "/services/" + esc(service) + "/secrets/generate")
}

// ListSessions is GET /api/sessions: agent sessions, newest first.
func (k *KusoClient) ListSessions(mine bool, limit int) (*resty.Response, error) {
	q := "?limit=" + strconv.Itoa(limit)
	if mine {
		q += "&mine=1"
	}
	return k.client.Get("/api/sessions" + q)
}

// GetSession is one session's changes and the plan to undo them: the
// caller's own, or everyone's with anyone (instance admins).
func (k *KusoClient) GetSession(session string, anyone bool) (*resty.Response, error) {
	q := ""
	if anyone {
		q = "?anyone=1"
	}
	return k.client.Get("/api/sessions/" + esc(session) + q)
}

// UndoSession takes back a session's changes, newest first.
func (k *KusoClient) UndoSession(session string, dryRun, anyone bool) (*resty.Response, error) {
	q := url.Values{}
	if dryRun {
		q.Set("dryRun", "true")
	}
	if anyone {
		q.Set("anyone", "1")
	}
	path := "/api/sessions/" + esc(session) + "/undo"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	return k.client.Post(path)
}

// LaunchPlan asks the server how it would run a repo.
func (k *KusoClient) LaunchPlan(req apiv1.LaunchPlanRequest) (*resty.Response, error) {
	k.client.SetBody(req)
	return k.client.Post("/api/launch/plan")
}
