package kusoApi

import (
	"strconv"
	"time"

	"github.com/go-resty/resty/v2"
)

// RehearsalRequest mirrors the server's rehearsal.Request. Without Build
// or Image it rehearses what is waiting to be deployed.
type RehearsalRequest struct {
	Build string `json:"build,omitempty"`
	Image string `json:"image,omitempty"`
	Env   string `json:"env,omitempty"`
}

// RehearsalLock is a lock the hook held on the copy.
type RehearsalLock struct {
	Table       string `json:"table"`
	Mode        string `json:"mode"`
	HeldSeconds int    `json:"heldSeconds"`
}

// RehearsalCopy is one database copied for a rehearsal.
type RehearsalCopy struct {
	Source   string     `json:"source"`
	Copy     string     `json:"copy"`
	Method   string     `json:"method"`
	DataAsOf *time.Time `json:"dataAsOf,omitempty"`
}

// RehearsalResult is what a rehearsal observed.
type RehearsalResult struct {
	Copies                    []RehearsalCopy `json:"copies,omitempty"`
	NotMounted                []string        `json:"notMounted,omitempty"`
	Job                       string          `json:"job,omitempty"`
	ExitCode                  *int32          `json:"exitCode,omitempty"`
	DurationMs                int64           `json:"durationMs,omitempty"`
	Output                    string          `json:"output,omitempty"`
	Locks                     []RehearsalLock `json:"locks,omitempty"`
	LongestTransactionSeconds int             `json:"longestTransactionSeconds,omitempty"`
	Samples                   int             `json:"samples,omitempty"`
}

// Rehearsal mirrors the server's db.Rehearsal; Report is only set by
// GetRehearsal.
type Rehearsal struct {
	ID          int64           `json:"id"`
	Project     string          `json:"project"`
	Service     string          `json:"service"`
	Env         string          `json:"env"`
	Image       string          `json:"image"`
	Build       string          `json:"build,omitempty"`
	Status      string          `json:"status"`
	Step        string          `json:"step,omitempty"`
	Message     string          `json:"message,omitempty"`
	Result      RehearsalResult `json:"result"`
	Superseded  bool            `json:"superseded,omitempty"`
	Cleaned     bool            `json:"cleaned"`
	RequestedBy string          `json:"requestedBy,omitempty"`
	CreatedAt   time.Time       `json:"createdAt"`
	FinishedAt  *time.Time      `json:"finishedAt,omitempty"`
	Report      string          `json:"report,omitempty"`
}

func rehearsalsPath(project, service string) string {
	return "/api/projects/" + esc(project) + "/services/" + esc(service) + "/rehearsals"
}

func (k *KusoClient) StartRehearsal(project, service string, req RehearsalRequest) (*resty.Response, error) {
	k.client.SetBody(req)
	return k.client.Post(rehearsalsPath(project, service))
}

func (k *KusoClient) ListRehearsals(project, service, env string) (*resty.Response, error) {
	return k.client.Get(rehearsalsPath(project, service) + envQuery(env))
}

func (k *KusoClient) GetRehearsal(project, service string, id int64, env string) (*resty.Response, error) {
	return k.client.Get(rehearsalsPath(project, service) + "/" + strconv.FormatInt(id, 10) + envQuery(env))
}
