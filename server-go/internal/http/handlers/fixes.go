package handlers

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"k8s.io/apimachinery/pkg/api/resource"

	"kuso/server/internal/audit"
	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	"kuso/server/internal/kube"
	"kuso/server/internal/playbooks"
	"kuso/server/internal/projects"
)

// fixRequest is the body of POST /api/projects/{project}/fixes/{playbook}.
type fixRequest struct {
	Target string `json:"target"`
	Env    string `json:"env,omitempty"`
	Host   string `json:"host,omitempty"`
	Key    string `json:"key,omitempty"`
	Value  string `json:"value,omitempty"`
	Size   string `json:"size,omitempty"`
	DryRun bool   `json:"dryRun,omitempty"`
	// PlanID is the dry run's planId: the fix runs only while its plan is
	// still the one shown. Required for every fix that isn't safe.
	PlanID string `json:"planId,omitempty"`
}

// fixCall is the API call a fix stands for.
type fixCall struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	body   any
}

// fixResponse is what a fix (or its dry run) answers.
type fixResponse struct {
	Playbook playbooks.ID `json:"playbook"`
	Title    string       `json:"title"`
	What     string       `json:"what"`
	Safe     bool         `json:"safe"`
	DryRun   bool         `json:"dryRun"`
	// Plan says what this run does (or did) to this target.
	Plan string `json:"plan"`
	// PlanID names this plan; a run sends it back.
	PlanID string `json:"planId"`
	// Call is the API call it makes; the same call works by hand.
	Call fixCall `json:"call"`
	// Preview is the underlying endpoint's own dry run, when it has one.
	Preview json.RawMessage `json:"preview,omitempty"`
	// Status and Result are the underlying call's answer (not on a dry run).
	Status int             `json:"status,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	CLI    string          `json:"cli"`
	MCP    string          `json:"mcp"`
}

// ListFixes is GET /api/fixes: every playbook.
func (h *ProjectsHandler) ListFixes(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, playbooks.All)
}

// RunFix is POST /api/projects/{project}/fixes/{playbook}. It works out
// the API call the playbook stands for and makes it through the router
// with the caller's own credentials, so every permission, production and
// scope rule of that call applies unchanged. dryRun returns the plan (and
// the underlying dry run where one exists) without changing anything.
func (h *ProjectsHandler) RunFix(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	if h.Dispatch == nil {
		writeErr(w, http.StatusServiceUnavailable, "fixes are unavailable on this server")
		return
	}
	project := chi.URLParam(r, "project")
	pb, known := playbooks.Get(playbooks.ID(chi.URLParam(r, "playbook")))
	claims, _ := auth.ClaimsFromContext(ctx)
	envLimited := claims.EnvLimited(project)
	// Viewers and outsiders get the commands from the list, not the button;
	// each call a fix makes is judged again on its own. The role comes
	// before the body, unless the environment the body names decides it.
	if !envLimited && !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	var req fixRequest
	if err := decodeStrict(r.Body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	t := playbooks.Target{Project: project, Name: req.Target, Env: req.Env, Host: req.Host, Key: req.Key, Value: req.Value, Size: req.Size}
	if t.Env == "" && pb.On == playbooks.OnService {
		t.Env = "production"
	}
	// A caller limited to environments may fix a service in one of them;
	// an addon's fix is about what every environment of it shares.
	if envLimited {
		targets := func(context.Context) ([]string, error) { return nil, errors.New("not one environment's") }
		if pb.On == playbooks.OnService {
			targets = serviceEnvTarget(h.Kube, h.Namespace, project, t.Name, t.Env)
		}
		if !requireEnvScope(ctx, w, project, targets) || !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
			return
		}
	}
	if !known {
		writeErr(w, http.StatusNotFound, "no such fix; GET /api/fixes lists them")
		return
	}
	needed := t
	if req.DryRun && needed.Value == "" {
		needed.Value = "<value>" // the dashboard shows the plan where it asks for it
	}
	if err := pb.Check(needed); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	shown := t
	shown.Value = ""
	if t.Key != "" {
		shown.Value = "<value>"
	}
	out := fixResponse{Playbook: pb.ID, Title: pb.Title, What: pb.What, Safe: pb.Safe, DryRun: req.DryRun, CLI: pb.CLI(shown), MCP: pb.MCP(shown)}
	sub := subCaller{h: h.Dispatch, r: r.WithContext(ctx)}
	plan, call, preview, status, msg := planFix(sub, pb, t)
	if status != 0 {
		writeErr(w, status, msg)
		return
	}
	out.Plan, out.Call, out.Preview = plan, call, preview
	out.PlanID = fixPlanID(plan, call, t.Value)
	if req.DryRun {
		audit.NothingToLog(ctx)
		writeJSON(w, http.StatusOK, out)
		return
	}
	if req.PlanID == "" && !pb.Safe {
		writeErr(w, http.StatusBadRequest, "run it with dryRun first and send back its planId, so what runs is the plan you saw")
		return
	}
	// The plan of a dry run without the value stands for any value.
	if req.PlanID != "" && req.PlanID != out.PlanID && req.PlanID != fixPlanID(plan, call, "") {
		writeErrExtra(w, http.StatusConflict, "the plan changed since the dry run: "+plan+" Look at it again before running it.", "plan_changed", map[string]any{"plan": plan, "planId": out.PlanID})
		return
	}
	code, body := sub.call(call.Method, call.Path, call.body)
	out.Status, out.Result = code, jsonOrString(body)
	if h.Audit != nil {
		sev := "normal"
		if code >= 400 {
			sev = "warn"
		}
		h.Audit.Log(ctx, audit.Entry{
			User: auditUser(ctx), Severity: sev, Action: "fix." + string(pb.ID), Pipeline: t.Project, App: t.Name,
			Resource: "fix", Message: fmt.Sprintf("%s: %s → %d", pb.Title, plan, code),
		})
	}
	if code >= 400 {
		writeErrExtra(w, code, fmt.Sprintf("%s failed: %s", pb.Title, errorText(body)), "fix_failed", map[string]any{"plan": plan, "call": call})
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// fixPlanID fingerprints a plan: the same text, call and value give the same
// id, so a teammate's rollback or grow since the dry run changes it.
func fixPlanID(plan string, call fixCall, value string) string {
	sum := sha256.Sum256([]byte(plan + "\x00" + call.Method + "\x00" + call.Path + "\x00" + value))
	return hex.EncodeToString(sum[:8])
}

// planFix works out what pb does to t. A non-zero status is a refusal
// with msg.
func planFix(sub subCaller, pb playbooks.Playbook, t playbooks.Target) (plan string, call fixCall, preview json.RawMessage, status int, msg string) {
	p := url.PathEscape(t.Project)
	svc := "/api/projects/" + p + "/services/" + url.PathEscape(t.Name)
	addon := "/api/projects/" + p + "/addons/" + url.PathEscape(t.Name)
	where := fmt.Sprintf("%s (%s)", t.Name, t.Env)
	switch pb.ID {
	case playbooks.Restart:
		return "Restart " + where + ": its pods are replaced one at a time.",
			fixCall{Method: http.MethodPost, Path: svc + "/restart", body: map[string]string{"env": t.Env}}, nil, 0, ""
	case playbooks.Wake:
		return "Wake " + where + " now.", fixCall{Method: http.MethodPost, Path: svc + "/wake?env=" + url.QueryEscape(t.Env)}, nil, 0, ""
	case playbooks.Rollback:
		prev, live, status, msg := rollbackBuilds(sub, t)
		if status != 0 {
			return "", fixCall{}, nil, status, msg
		}
		plan = fmt.Sprintf("Roll %s back from build %s to build %s", where, live.ID, prev.ID)
		if m := firstLine(prev.CommitMessage); m != "" {
			plan += fmt.Sprintf(" (%q)", m)
		}
		return plan + ". Its pods restart on the older image.",
			fixCall{Method: http.MethodPost, Path: svc + "/builds/" + url.PathEscape(prev.ID) + "/rollback", body: map[string]string{"env": t.Env}}, nil, 0, ""
	case playbooks.RevertConfig:
		rev, status, msg := configChangeToUndo(sub, t)
		if status != 0 {
			return "", fixCall{}, nil, status, msg
		}
		path := "/api/projects/" + p + "/revisions/" + url.PathEscape(rev.ID) + "/revert?mode=undo"
		code, prevBody := sub.call(http.MethodPost, path+"&dryRun=true", nil)
		if code >= 400 {
			return "", fixCall{}, nil, code, errorText(prevBody)
		}
		plan = fmt.Sprintf("Undo the change of %s made %s by %s", t.Name, rev.CreatedAt, orSomeone(rev.Actor))
		if rev.Summary != "" {
			plan += fmt.Sprintf(" (%s)", rev.Summary)
		}
		return plan + ".", fixCall{Method: http.MethodPost, Path: path}, jsonOrString(prevBody), 0, ""
	case playbooks.AddMissingVar:
		key := strings.TrimSpace(t.Key)
		if !validEnvName(key) {
			return "", fixCall{}, nil, http.StatusBadRequest, "key must be a variable name like DATABASE_URL"
		}
		if t.Env != "production" {
			return fmt.Sprintf("%s on %s for %s only, then roll its pods.", setOrReplace(sub, svc+"/env?view=effective&env="+url.QueryEscape(t.Env), key), t.Name, t.Env),
				fixCall{Method: http.MethodPut, Path: svc + "/envs/" + url.PathEscape(t.Env) + "/env-vars/" + url.PathEscape(key), body: map[string]any{"value": t.Value}}, nil, 0, ""
		}
		return fmt.Sprintf("%s on %s, then roll its pods. kuso keeps it as a secret unless the build needs it.", setOrReplace(sub, svc+"/env", key), t.Name),
			fixCall{Method: http.MethodPut, Path: svc + "/env-vars/" + url.PathEscape(key), body: map[string]any{"value": t.Value, "auto": true}}, nil, 0, ""
	case playbooks.ReissueCert:
		code, body := sub.call(http.MethodGet, svc+"/envs/"+url.PathEscape(t.Env)+"/domains/status", nil)
		if code >= 400 {
			return "", fixCall{}, nil, code, errorText(body)
		}
		return fmt.Sprintf("Throw away the certificate of %s and request a new one now. Until it arrives (usually within two minutes) visitors see a certificate warning.", t.Host),
			fixCall{Method: http.MethodPost, Path: svc + "/envs/" + url.PathEscape(t.Env) + "/domains/" + url.PathEscape(t.Host) + "/reissue"}, jsonOrString(body), 0, ""
	case playbooks.GrowDisk:
		code, body := sub.call(http.MethodGet, "/api/projects/"+p+"/addons", nil)
		if code >= 400 {
			return "", fixCall{}, nil, code, errorText(body)
		}
		var list []kube.KusoAddon
		if err := json.Unmarshal(body, &list); err != nil {
			return "", fixCall{}, nil, http.StatusBadGateway, "decode addons: " + err.Error()
		}
		var a *kube.KusoAddon
		for i := range list {
			if shortAddon(t.Project, list[i].Name) == t.Name {
				a = &list[i]
			}
		}
		if a == nil {
			return "", fixCall{}, nil, http.StatusNotFound, "no addon " + t.Name + " in " + t.Project
		}
		if a.Spec.External != nil || a.Spec.UseInstanceAddon != "" {
			return "", fixCall{}, nil, http.StatusConflict, t.Name + " has no disk of its own to grow"
		}
		cur := currentStorage(a)
		size := t.Size
		if size == "" {
			size = grownSize(cur.Value())
		}
		q, err := resource.ParseQuantity(size)
		if err != nil {
			return "", fixCall{}, nil, http.StatusBadRequest, "size must look like 20Gi"
		}
		if q.Cmp(cur) <= 0 {
			return "", fixCall{}, nil, http.StatusBadRequest, fmt.Sprintf("%s is not bigger than the disk's %s; a disk can't shrink", size, cur.String())
		}
		return fmt.Sprintf("Grow the disk of %s from %s to %s without stopping it.", t.Name, cur.String(), size),
			fixCall{Method: http.MethodPatch, Path: addon, body: map[string]any{"storageSize": size}}, nil, 0, ""
	case playbooks.RerunBackup:
		return "Back up " + t.Name + " now.", fixCall{Method: http.MethodPost, Path: addon + "/backups/run"}, nil, 0, ""
	}
	return "", fixCall{}, nil, http.StatusNotImplemented, "fix " + string(pb.ID) + " is not wired"
}

// setOrReplace starts a variable's plan; list is the GET of the variables
// that are there now.
func setOrReplace(sub subCaller, list, key string) string {
	code, body := sub.call(http.MethodGet, list, nil)
	var out struct {
		EnvVars []projects.EnvVar `json:"envVars"`
	}
	if code >= 400 || json.Unmarshal(body, &out) != nil {
		return "Set " + key + " (replacing its value if it has one)"
	}
	if slices.ContainsFunc(out.EnvVars, func(v projects.EnvVar) bool { return v.Name == key }) {
		return "Replace the value " + key + " already has"
	}
	return "Set " + key
}

// rollbackBuilds is the rollback's precondition: the build live on t.Env
// and an earlier good one to go back to. A non-zero status is a refusal.
func rollbackBuilds(sub subCaller, t playbooks.Target) (prev, live fixBuild, status int, msg string) {
	code, body := sub.call(http.MethodGet, "/api/projects/"+url.PathEscape(t.Project)+"/services/"+url.PathEscape(t.Name)+"/builds", nil)
	if code >= 400 {
		return prev, live, code, errorText(body)
	}
	var builds []fixBuild
	if err := json.Unmarshal(body, &builds); err != nil {
		return prev, live, http.StatusBadGateway, "decode builds: " + err.Error()
	}
	prev, live, err := previousGoodBuild(builds, t.Env)
	if err != nil {
		return prev, live, http.StatusConflict, err.Error()
	}
	return prev, live, 0, ""
}

// configChangeToUndo is revert-config's precondition: the newest change
// of t's config. A non-zero status is a refusal.
func configChangeToUndo(sub subCaller, t playbooks.Target) (fixRevision, int, string) {
	code, body := sub.call(http.MethodGet, "/api/projects/"+url.PathEscape(t.Project)+"/revisions/service/"+url.PathEscape(t.Name), nil)
	if code >= 400 {
		return fixRevision{}, code, errorText(body)
	}
	var revs []fixRevision
	if err := json.Unmarshal(body, &revs); err != nil {
		return fixRevision{}, http.StatusBadGateway, "decode revisions: " + err.Error()
	}
	rev, ok := newestConfigChange(revs)
	if !ok {
		return fixRevision{}, http.StatusConflict, "no config change of " + t.Name + " to undo"
	}
	return rev, 0, ""
}

// fixApplies reports whether the fix handler would get past its own
// precondition for pb on t, so a list only offers fixes that can run.
// Playbooks without one always apply.
func fixApplies(sub subCaller, pb playbooks.ID, t playbooks.Target) bool {
	switch pb {
	case playbooks.Rollback:
		_, _, status, _ := rollbackBuilds(sub, t)
		return status == 0
	case playbooks.RevertConfig:
		_, status, _ := configChangeToUndo(sub, t)
		return status == 0
	}
	return true
}

// currentStorage is the addon's disk size: its storageSize, else the size
// preset's default (kusoaddon.storageSize).
func currentStorage(a *kube.KusoAddon) resource.Quantity {
	if q, err := resource.ParseQuantity(a.Spec.StorageSize); err == nil {
		return q
	}
	switch a.Spec.Size {
	case "medium":
		return resource.MustParse("20Gi")
	case "large":
		return resource.MustParse("100Gi")
	}
	return resource.MustParse("5Gi")
}

func orSomeone(s string) string {
	if s == "" {
		return "someone"
	}
	return s
}

// fixBuild is the slice of a builds-list row a rollback needs.
type fixBuild struct {
	ID            string   `json:"id"`
	Branch        string   `json:"branch"`
	Status        string   `json:"status"`
	ImageTag      string   `json:"imageTag"`
	CommitMessage string   `json:"commitMessage"`
	LiveEnvs      []string `json:"liveEnvs"`
	PromotedFrom  string   `json:"promotedFrom"`
	DeployChecks  []struct {
		Environment string `json:"environment"`
		State       string `json:"state"`
	} `json:"deployChecks"`
}

// deployCheck is the state of the build's deploy check on env. A check starts
// once the build's pods serve, so "" means it never did (or predates checks).
func (b fixBuild) deployCheck(env string) string {
	for _, c := range b.DeployChecks {
		if c.Environment == env {
			return c.State
		}
	}
	return ""
}

// previousGoodBuild is the newest succeeded build of the same branch that
// served env without a regression, older than the one live on it (builds
// newest first); without such a build, the newest succeeded one. It mirrors
// `kuso build rollback --previous`.
func previousGoodBuild(builds []fixBuild, env string) (prev, live fixBuild, err error) {
	at := -1
	for i, b := range builds {
		for _, e := range b.LiveEnvs {
			if e == env {
				at = i
				break
			}
		}
		if at >= 0 {
			break
		}
	}
	if at < 0 {
		return prev, live, fmt.Errorf("no build is live on %s, so there is nothing to roll back from", env)
	}
	live = builds[at]
	for _, b := range builds[at+1:] {
		if b.Status != "succeeded" || b.ImageTag == "" || (live.PromotedFrom == "" && b.Branch != live.Branch) {
			continue
		}
		if c := b.deployCheck(env); c != "" && c != "regressed" {
			return b, live, nil
		}
		if prev.ID == "" {
			prev = b
		}
	}
	if prev.ID != "" {
		return prev, live, nil
	}
	return prev, live, fmt.Errorf("no earlier good build of branch %q to roll %s back to", live.Branch, env)
}

// fixRevision is the slice of a revision row an undo needs.
type fixRevision struct {
	ID        string `json:"id"`
	Summary   string `json:"summary"`
	Actor     string `json:"actor"`
	CreatedAt string `json:"createdAt"`
	Snapshot  struct {
		Informational bool `json:"informational"`
	} `json:"snapshot"`
}

// newestConfigChange is the newest revision that changed something
// (revisions come newest first; informational rows only record).
func newestConfigChange(revs []fixRevision) (fixRevision, bool) {
	best := -1
	var bestAt time.Time
	for i, r := range revs {
		if r.Snapshot.Informational {
			continue
		}
		at, err := time.Parse(time.RFC3339, r.CreatedAt)
		if err != nil {
			continue
		}
		if best < 0 || at.After(bestAt) {
			best, bestAt = i, at
		}
	}
	if best < 0 {
		return fixRevision{}, false
	}
	return revs[best], true
}

func validEnvName(k string) bool {
	if k == "" || len(k) > 256 || (k[0] >= '0' && k[0] <= '9') {
		return false
	}
	for _, c := range k {
		if !(c == '_' || c == '.' || c == '-' || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')) {
			return false
		}
	}
	return true
}

func jsonOrString(b []byte) json.RawMessage {
	b = bytes.TrimSpace(b)
	if len(b) == 0 {
		return nil
	}
	if json.Valid(b) {
		return b
	}
	s, _ := json.Marshal(string(b))
	return s
}

// errorText pulls the message out of an error body.
func errorText(b []byte) string {
	var e struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if json.Unmarshal(b, &e) == nil {
		if e.Error != "" {
			return e.Error
		}
		if e.Message != "" {
			return e.Message
		}
	}
	if t := strings.TrimSpace(string(b)); t != "" {
		return t
	}
	return "no answer"
}

// subCaller makes API calls through the router as the original caller.
type subCaller struct {
	h http.Handler
	r *http.Request
}

// forwardHeaders are the request headers a sub-call carries over: the
// credentials and the browser's origin, so the auth, scope, CSRF and
// production checks judge it exactly as they would the caller's own call.
var forwardHeaders = []string{"Authorization", "Cookie", "Origin", "Referer", "User-Agent", "X-Forwarded-For", "X-Forwarded-Proto", "X-Real-Ip"}

func (s subCaller) call(method, path string, body any) (int, []byte) {
	var rd *bytes.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return http.StatusInternalServerError, []byte(`{"error":"encode request"}`)
		}
		rd = bytes.NewReader(b)
	} else {
		rd = bytes.NewReader(nil)
	}
	// A fresh routing context: chi reuses one it finds in the context.
	ctx := context.WithValue(s.r.Context(), chi.RouteCtxKey, nil)
	req, err := http.NewRequestWithContext(ctx, method, path, rd)
	if err != nil {
		return http.StatusInternalServerError, []byte(`{"error":"build request"}`)
	}
	for _, k := range forwardHeaders {
		if v := s.r.Header.Values(k); len(v) > 0 {
			req.Header[k] = append([]string(nil), v...)
		}
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Host, req.RemoteAddr, req.TLS = s.r.Host, s.r.RemoteAddr, s.r.TLS
	rec := &bufferWriter{header: http.Header{}}
	s.h.ServeHTTP(rec, req)
	if rec.code == 0 {
		rec.code = http.StatusOK
	}
	return rec.code, rec.buf.Bytes()
}

// bufferWriter captures a sub-call's response.
type bufferWriter struct {
	header http.Header
	code   int
	buf    bytes.Buffer
}

func (b *bufferWriter) Header() http.Header { return b.header }
func (b *bufferWriter) WriteHeader(code int) {
	if b.code == 0 {
		b.code = code
	}
}
func (b *bufferWriter) Write(p []byte) (int, error) {
	if b.code == 0 {
		b.code = http.StatusOK
	}
	if b.buf.Len() > 1<<20 {
		return len(p), nil
	}
	return b.buf.Write(p)
}
