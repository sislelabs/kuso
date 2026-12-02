package kusoApi

import (
	"encoding/json"
	"net/url"
	"strconv"

	"github.com/go-resty/resty/v2"
)

// VerifyPatch is the `verify` block of a service PATCH: the deploy check.
// Nil fields are left alone; Checks replaces the whole list.
type VerifyPatch struct {
	Window *string        `json:"window,omitempty"`
	Guard  *bool          `json:"guard,omitempty"`
	Checks *[]VerifyCheck `json:"checks,omitempty"`
}

// VerifyCheck is one HTTP check the new version must pass.
type VerifyCheck struct {
	Path           string `json:"path"`
	Status         int    `json:"status,omitempty"`
	Contains       string `json:"contains,omitempty"`
	TimeoutSeconds int    `json:"timeoutSeconds,omitempty"`
}

// ServiceVerify is spec.verify as GET .../services/{s} returns it.
type ServiceVerify struct {
	Window string        `json:"window,omitempty"`
	Guard  bool          `json:"guard,omitempty"`
	Checks []VerifyCheck `json:"checks,omitempty"`
}

// DeployCheck is one verdict of GET .../deploy-checks.
type DeployCheck struct {
	ID            int64           `json:"id"`
	Service       string          `json:"service"`
	Environment   string          `json:"environment"`
	Build         string          `json:"build,omitempty"`
	PreviousBuild string          `json:"previousBuild,omitempty"`
	Image         string          `json:"image,omitempty"`
	PreviousImage string          `json:"previousImage,omitempty"`
	DeployedAt    string          `json:"deployedAt"`
	ServingSince  string          `json:"servingSince"`
	WindowEndsAt  string          `json:"windowEndsAt"`
	State         string          `json:"state"`
	Summary       string          `json:"summary,omitempty"`
	Evidence      json.RawMessage `json:"evidence"`
	Signals       json.RawMessage `json:"signals"`
	Checks        json.RawMessage `json:"checks"`
	Guard         string          `json:"guard,omitempty"`
	GuardDetail   string          `json:"guardDetail,omitempty"`
	DecidedAt     string          `json:"decidedAt,omitempty"`
}

// DeployEvidence is one finding of a verdict.
type DeployEvidence struct {
	Kind      string `json:"kind"`
	Regressed bool   `json:"regressed"`
	Summary   string `json:"summary"`
}

// FixBrief is GET .../fix-brief: the difference between the last good
// build and the first bad one, and the one thing to do next.
type FixBrief struct {
	Status   string         `json:"status"`
	Problem  string         `json:"problem,omitempty"`
	FirstBad *FixBriefBuild `json:"firstBad,omitempty"`
	LastGood *FixBriefBuild `json:"lastGood,omitempty"`
	// CommitRange is "<good>..<bad>".
	CommitRange string `json:"commitRange,omitempty"`
	Commits     []struct {
		SHA     string `json:"sha"`
		Message string `json:"message"`
		Author  string `json:"author,omitempty"`
	} `json:"commits"`
	Files         []string `json:"files"`
	CompareNote   string   `json:"compareNote,omitempty"`
	ConfigChanges []struct {
		At      string   `json:"at"`
		Actor   string   `json:"actor,omitempty"`
		Summary string   `json:"summary"`
		Names   []string `json:"names,omitempty"`
	} `json:"configChanges"`
	ImageFrom    string `json:"imageFrom,omitempty"`
	ImageTo      string `json:"imageTo,omitempty"`
	AddonUpdates []struct {
		Name      string `json:"name"`
		Kind      string `json:"kind"`
		Version   string `json:"version,omitempty"`
		Image     string `json:"image,omitempty"`
		UpdatedAt string `json:"updatedAt,omitempty"`
	} `json:"addonUpdates"`
	Nodes []string `json:"nodes"`
	Next  struct {
		Kind    string `json:"kind"`
		Target  string `json:"target,omitempty"`
		Command string `json:"command,omitempty"`
		Why     string `json:"why"`
	} `json:"next"`
}

type FixBriefBuild struct {
	ID      string `json:"id"`
	Status  string `json:"status"`
	Branch  string `json:"branch,omitempty"`
	Commit  string `json:"commit,omitempty"`
	Message string `json:"message,omitempty"`
	Image   string `json:"image,omitempty"`
	Verdict string `json:"verdict,omitempty"`
}

// ListDeployChecks returns a service's verdicts, newest first. env "" is
// every environment; limit <= 0 is the server default.
func (k *KusoClient) ListDeployChecks(project, service, env string, limit int) (*resty.Response, error) {
	q := url.Values{}
	if env != "" {
		q.Set("env", env)
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	path := "/api/projects/" + esc(project) + "/services/" + esc(service) + "/deploy-checks"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	return k.client.Get(path)
}

// GetFixBrief returns what changed between the last good build and the
// first bad one, with one next action. build "" picks the first bad one.
func (k *KusoClient) GetFixBrief(project, service, env, build string) (*resty.Response, error) {
	q := url.Values{}
	if env != "" {
		q.Set("env", env)
	}
	if build != "" {
		q.Set("build", build)
	}
	path := "/api/projects/" + esc(project) + "/services/" + esc(service) + "/fix-brief"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	return k.client.Get(path)
}
