package kusoApi

import (
	"net/url"
	"time"

	"github.com/go-resty/resty/v2"
)

// ChangeRequest is a production change an editor asked a project admin
// to make (GET /api/change-requests).
type ChangeRequest struct {
	ID            string     `json:"id"`
	Project       string     `json:"project"`
	Method        string     `json:"method"`
	Path          string     `json:"path"`
	Query         string     `json:"query,omitempty"`
	Body          string     `json:"body,omitempty"`
	Summary       string     `json:"summary"`
	Reason        string     `json:"reason,omitempty"`
	RequestedBy   string     `json:"requestedBy"`
	RequesterName string     `json:"requesterName"`
	Status        string     `json:"status"`
	DeciderName   string     `json:"deciderName,omitempty"`
	DecidedAt     *time.Time `json:"decidedAt,omitempty"`
	Note          string     `json:"note,omitempty"`
	ResultStatus  int        `json:"resultStatus,omitempty"`
	ResultMessage string     `json:"resultMessage,omitempty"`
	CreatedAt     time.Time  `json:"createdAt"`
	ExpiresAt     time.Time  `json:"expiresAt"`
}

// ChangeRequestDetail is GET /api/change-requests/{id}.
type ChangeRequestDetail struct {
	ChangeRequest ChangeRequest `json:"changeRequest"`
	StaleBecause  string        `json:"staleBecause,omitempty"`
	MayDecide     bool          `json:"mayDecide"`
}

// ListChangeRequests lists the caller's requests and those of the projects
// they administer. Empty arguments don't filter.
func (k *KusoClient) ListChangeRequests(project, status string, mine bool) (*resty.Response, error) {
	q := url.Values{}
	if project != "" {
		q.Set("project", project)
	}
	if status != "" {
		q.Set("status", status)
	}
	if mine {
		q.Set("mine", "1")
	}
	path := "/api/change-requests"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	return k.client.Get(path)
}

func (k *KusoClient) GetChangeRequest(id string) (*resty.Response, error) {
	return k.client.Get("/api/change-requests/" + esc(id))
}

// ApproveChangeRequest applies the request as the caller.
func (k *KusoClient) ApproveChangeRequest(id, note string) (*resty.Response, error) {
	k.client.SetBody(map[string]string{"note": note})
	return k.client.Post("/api/change-requests/" + esc(id) + "/approve")
}

// RejectChangeRequest turns a request down, or withdraws the caller's own.
func (k *KusoClient) RejectChangeRequest(id, note string) (*resty.Response, error) {
	k.client.SetBody(map[string]string{"note": note})
	return k.client.Post("/api/change-requests/" + esc(id) + "/reject")
}

// TrashItem is one deleted object in a project's recycle bin.
type TrashItem struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	Project   string `json:"project"`
	Name      string `json:"name"`
	PurgeData bool   `json:"purgeData"`
	DeletedBy string `json:"deletedBy"`
	// DeletedByName is DeletedBy's username, from a server that sends it.
	DeletedByName string    `json:"deletedByName,omitempty"`
	DeletedAt     time.Time `json:"deletedAt"`
	PurgeAt       time.Time `json:"purgeAt"`
	LastError     string    `json:"lastError,omitempty"`
	Restore       string    `json:"restore"`
	// Label is how a person reads Name ("web · staging"), from a server
	// that sends it.
	Label string `json:"label,omitempty"`
	// Environments are the env groups whose copies of a service go with it,
	// from a server that sends them.
	Environments []string `json:"environments,omitempty"`
}

// ListTrash lists a project's recycle bin, or every visible project's
// when project is "".
func (k *KusoClient) ListTrash(project string) (*resty.Response, error) {
	if project == "" {
		return k.client.Get("/api/trash")
	}
	return k.client.Get("/api/projects/" + esc(project) + "/trash")
}

// RestoreTrash brings an item back; ref is its id or "<kind>/<name>".
func (k *KusoClient) RestoreTrash(project, ref string) (*resty.Response, error) {
	return k.client.Post("/api/projects/" + esc(project) + "/trash/" + esc(ref) + "/restore")
}

// PurgeTrash deletes an item for good now; confirm is its name.
// force purges an addon that variables still reference.
func (k *KusoClient) PurgeTrash(project, ref, confirm string, force bool) (*resty.Response, error) {
	path := "/api/projects/" + esc(project) + "/trash/" + esc(ref) + "?confirm=" + url.QueryEscape(confirm)
	if force {
		path += "&force=true"
	}
	return k.client.Delete(path)
}
