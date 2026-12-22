package kusoApi

import "github.com/go-resty/resty/v2"

// PatchSleepBody is the PATCH /api/projects/{p}/services/{s} body that
// touches only spec.sleep.
type PatchSleepBody struct {
	Sleep PatchSleepRequest `json:"sleep"`
}

// PatchServiceSleep applies a sleep-only partial update.
func (k *KusoClient) PatchServiceSleep(project, service string, body PatchSleepBody) (*resty.Response, error) {
	k.client.SetBody(body)
	return k.client.Patch("/api/projects/" + esc(project) + "/services/" + esc(service))
}
