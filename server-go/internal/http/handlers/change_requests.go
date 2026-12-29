package handlers

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/go-chi/chi/v5"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	apiv1 "github.com/sislelabs/kuso/api/apiv1"

	"kuso/server/internal/addons"
	"kuso/server/internal/audit"
	"kuso/server/internal/auth"
	"kuso/server/internal/builds"
	"kuso/server/internal/db"
	"kuso/server/internal/kube"
	"kuso/server/internal/notify"
	"kuso/server/internal/projects"
	"kuso/server/internal/redact"
)

// A change request is a change the production rule refused, kept for a
// project admin. The caller asks for one with ?propose=1 (and an optional
// ?proposeReason=); approving replays the request as the approver, so
// every check runs again.

// ChangeRequestTTL is how long a request waits for a decision.
const ChangeRequestTTL = 7 * 24 * time.Hour

// RefusedMidwayHeader marks a 403 the write judge gave while the handler
// was already writing.
const RefusedMidwayHeader = "X-Kuso-Refused-Midway"

// proposable are the routes whose refused changes may become requests,
// with what each does ({param} is the URL parameter). Anything else is
// refused as before, with the reason.
var proposable = func() map[string]string {
	const (
		p     = "/api/projects/{project}"
		svc   = p + "/services/{service}"
		env   = svc + "/envs/{env}"
		addon = p + "/addons/{addon}"
	)
	return map[string]string{
		"PATCH " + p:                         "change the settings of project {project}",
		"DELETE " + p:                        "delete project {project}",
		"POST " + p + "/services":            "add a service to {project}",
		"POST " + p + "/addons":              "add an addon to {project}",
		"DELETE " + p + "/envs/{env}":        "delete environment {env}",
		"POST " + p + "/trash/{id}/restore":  "restore {id} from the recycle bin",
		"PATCH " + svc:                       "change the settings of {service}",
		"DELETE " + svc:                      "delete service {service}",
		"POST " + svc + "/changes":           "change variables and settings of {service}",
		"PUT " + svc + "/env-vars/{name}":    "set variable {name} on {service}",
		"DELETE " + svc + "/env-vars/{name}": "remove variable {name} from {service}",
		"DELETE " + svc + "/secrets/{key}":   "remove secret {key} from {service}",
		"POST " + svc + "/domains":           "add a domain to {service}",
		"DELETE " + svc + "/domains/{host}":  "remove domain {host} from {service}",
		"PUT " + svc + "/subscribed-addons":  "change which addons {service} uses",
		"PUT " + svc + "/shared-env-keys":    "change which shared variables {service} uses",
		"POST " + svc + "/stop":              "stop {service}",
		"POST " + svc + "/start":             "start {service}",
		"PUT " + env + "/env-vars/{name}":    "set variable {name} on {service} in {env}",
		"DELETE " + env + "/env-vars/{name}": "remove variable {name} from {service} in {env}",
		"POST " + env + "/domains":           "add a domain to {service} in {env}",
		"PUT " + env + "/domains":            "set the domains of {service} in {env}",
		"DELETE " + env + "/domains/{host}":  "remove domain {host} from {service} in {env}",
		"PUT " + env + "/maintenance":        "turn the maintenance page of {service} in {env} on or off",
		"PUT " + env + "/ip-allowlist":       "limit who can reach {service} in {env}",
		"DELETE " + env + "/ip-allowlist":    "let anyone reach {service} in {env}",
		"DELETE " + env + "/password":        "remove the password of {service} in {env}",
		"PATCH " + addon:                     "change addon {addon}",
		"DELETE " + addon:                    "delete addon {addon}",
		"PUT " + addon + "/placement":        "move addon {addon} to other servers",
		"POST " + addon + "/restart":         "restart addon {addon}",
		"POST " + addon + "/backups/run":     "back up addon {addon} now",
	}
}()

// proposableQuery are the query keys a request may carry, per route; any
// other key is refused, so what is approved is what the summary says. A
// delete that skips the recycle bin (now) or drops data (purgeData) is
// never proposed: purge it from the bin once it is there.
var proposableQuery = map[string][]string{
	"DELETE /api/projects/{project}/addons/{addon}":                   {"confirm"},
	"DELETE /api/projects/{project}/services/{service}":               {"withEnvironments"},
	"DELETE /api/projects/{project}/services/{service}/secrets/{key}": {"env"},
}

// ProposableRoutes returns a copy of the routes a request can be made for.
func ProposableRoutes() map[string]string {
	out := make(map[string]string, len(proposable))
	for k, v := range proposable {
		out[k] = v
	}
	return out
}

// secretKeys are body fields whose values are secrets: substrings of the
// lowercased key, and whole keys.
var (
	secretKeyParts = []string{"password", "token", "credential", "apikey", "accesskey", "privatekey", "dsn", "buildargs", "buildenv"}
	secretKeys     = map[string]bool{"value": true, "values": true, "secret": true, "secrets": true, "secretvalue": true, "files": true, "content": true, "set": true}
	varRef         = regexp.MustCompile(`^\$\{\{\s*[A-Za-z0-9_.\-]+\s*\}\}$`)
)

// plainVarRoutes set variables: a value there next to a variable name (the
// {name} of the route, or a "name" beside it) is the variable's value.
var plainVarRoutes = map[string]bool{
	"PUT /api/projects/{project}/services/{service}/env-vars/{name}":            true,
	"PUT /api/projects/{project}/services/{service}/envs/{env}/env-vars/{name}": true,
	"POST /api/projects/{project}/services/{service}/changes":                   true,
}

// commandKeys are the fields that hold a command, folded; reads mask the
// credentials typed in one.
var commandKeys = map[string]bool{"COMMAND": true, "BUILDCMD": true, "SEED": true}

// commandSecret reports whether v is a command with a credential in it.
func commandSecret(v any) bool {
	switch t := v.(type) {
	case string:
		return redact.HoldsSecret([]string{"sh", "-c", t})
	case []any:
		argv := make([]string, len(t))
		for i, a := range t {
			argv[i], _ = a.(string)
		}
		return redact.HoldsSecret(argv)
	}
	return false
}

// foldKey is the form under which encoding/json matches an object key to a
// field: the smallest rune of each case-folding orbit, so "ſ" is an "s".
func foldKey(k string) string {
	return strings.Map(func(r rune) rune {
		for {
			next := unicode.SimpleFold(r)
			if next <= r {
				return next
			}
			r = next
		}
	}, k)
}

// repeatedKey is a key that some object of the JSON body holds twice, or "".
// A map keeps the last of the two, a struct merges them, so what a summary
// shows is not what the change does.
func repeatedKey(body []byte) string {
	if !json.Valid(body) {
		return ""
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	var walk func() string
	walk = func() string {
		tok, _ := dec.Token()
		open, ok := tok.(json.Delim)
		if !ok {
			return ""
		}
		seen := map[string]bool{}
		for dec.More() {
			if open == '{' {
				k, _ := dec.Token()
				key, _ := k.(string)
				if seen[foldKey(key)] {
					return key
				}
				seen[foldKey(key)] = true
			}
			if key := walk(); key != "" {
				return key
			}
		}
		_, _ = dec.Token()
		return ""
	}
	return walk()
}

// secretIn names a field of the JSON body that holds a secret value, or
// returns "". A variable value counts as one unless name says which
// variable it is (varName) and neither name nor value looks like a
// credential (builds.IsCredentialLiteral, the rule that masks env values):
// LOG_LEVEL=debug can be proposed, API_KEY=… and a URL with a password
// can't. A reference (${{ addon.KEY }}) is not a value. A body that isn't
// JSON can't be checked, so it counts as one too. varName is "" on a route
// that doesn't set variables.
func secretIn(body []byte, varRoute bool, varName string) string {
	if len(bytes.TrimSpace(body)) == 0 {
		return ""
	}
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		return "the body"
	}
	return secretWalk("", v, varRoute, varName)
}

func secretWalk(path string, v any, varRoute bool, varName string) string {
	switch t := v.(type) {
	case map[string]any:
		name := ""
		if varRoute {
			name = varName
			if n, ok := t["name"].(string); ok {
				name = n
			}
		}
		for k, sub := range t {
			p := strings.TrimPrefix(path+"."+k, ".")
			if isSecretKey(k) && !emptyOrRef(sub) && !plainVarValue(k, name, sub) {
				return p
			}
			if commandKeys[foldKey(k)] && commandSecret(sub) {
				return p
			}
			if got := secretWalk(p, sub, varRoute, ""); got != "" {
				return got
			}
		}
	case []any:
		for i, sub := range t {
			if got := secretWalk(fmt.Sprintf("%s[%d]", path, i), sub, varRoute, ""); got != "" {
				return got
			}
		}
	case string:
		if u, err := url.Parse(t); err == nil && u.User != nil {
			if _, ok := u.User.Password(); ok {
				return path
			}
		}
		if kube.RepoURLHasCredentials(t) {
			return path
		}
	}
	return ""
}

// plainVarValue: field k is the value of variable name, and neither looks
// like a credential.
func plainVarValue(k, name string, v any) bool {
	s, ok := v.(string)
	return ok && name != "" && strings.EqualFold(k, "value") && validEnvName(name) && !builds.IsCredentialLiteral(name, s)
}

func isSecretKey(k string) bool {
	k = strings.ToLower(foldKey(strings.NewReplacer("_", "", "-", "").Replace(k)))
	if secretKeys[k] {
		return true
	}
	for _, p := range secretKeyParts {
		if strings.Contains(k, p) {
			return true
		}
	}
	return false
}

func emptyOrRef(v any) bool {
	switch t := v.(type) {
	case nil:
		return true
	case string:
		return t == "" || varRef.MatchString(strings.TrimSpace(t))
	case bool:
		return !t
	case map[string]any:
		return len(t) == 0
	case []any:
		return len(t) == 0
	}
	return false
}

// whyNotProposable says why a refused request can't become a change
// request, or "" when it can.
func whyNotProposable(route string, query url.Values, body []byte, varName string) string {
	if _, ok := proposable[route]; !ok {
		return "this kind of change can't be proposed; ask a project admin to make it"
	}
	for k := range query {
		if !slices.Contains(proposableQuery[route], k) {
			return fmt.Sprintf("the query parameter %q changes what the request does, and a change request doesn't carry it; ask a project admin to make it", k)
		}
	}
	if k := repeatedKey(body); k != "" {
		return fmt.Sprintf("the body holds %q more than once; send it once", k)
	}
	if f := secretIn(body, plainVarRoutes[route], varName); f != "" {
		return fmt.Sprintf("%s holds a secret value, and a change request never stores one; ask a project admin to set it, or propose a reference such as ${{ addon.KEY }}", f)
	}
	return unknownBodyField(route, body)
}

// summaryCap bounds the shown fields of a stored summary. A field that
// doesn't fit is left out by name and counted, never silently.
const summaryCap = 1500

// summaryTailRoom is kept free under summaryCap for naming what was left out.
const summaryTailRoom = 300

// describeChange says what the request does, from the fields it will
// replay: the route, then every query and body value in full. It returns
// how many fields didn't fit under summaryCap; the summary names them.
func describeChange(route string, params map[string]string, query url.Values, body []byte) (string, int) {
	out := describeAction(route, params)
	var parts []string
	for _, k := range slices.Sorted(maps.Keys(query)) {
		vals := make([]string, len(query[k]))
		for i, v := range query[k] {
			vals[i] = v
			if !plainWord.MatchString(v) {
				vals[i] = showString(v)
			}
		}
		parts = append(parts, k+"="+strings.Join(vals, ","))
	}
	var v any
	if json.Unmarshal(body, &v) == nil {
		parts = append(parts, bodyFields("", v)...)
	}
	if len(parts) == 0 {
		return out, 0
	}
	out += ": "
	shown, omitted := []string{}, []string{}
	room := summaryCap - len(out) - summaryTailRoom
	for _, part := range parts {
		if len(part)+2 > room {
			name, _, _ := strings.Cut(part, "=")
			omitted = append(omitted, name)
			continue
		}
		room -= len(part) + 2
		shown = append(shown, part)
	}
	out += strings.Join(shown, ", ")
	if len(omitted) > 0 {
		out += fmt.Sprintf(" ... and %d more fields too long to show here (%s); review the full change with kuso request show", len(omitted), strings.Join(omitted, ", "))
	}
	return out, len(omitted)
}

// bodyFields lists a JSON body as path=value, objects flattened.
func bodyFields(path string, v any) []string {
	m, ok := v.(map[string]any)
	if !ok || len(m) == 0 {
		return []string{strings.TrimPrefix(path+"=", "=") + showValue(v)}
	}
	var out []string
	for _, k := range slices.Sorted(maps.Keys(m)) {
		out = append(out, bodyFields(strings.TrimPrefix(path+"."+k, "."), m[k])...)
	}
	return out
}

// DescribeRoute is what a proposable route does, with its URL parameters,
// or "" for any other route.
func DescribeRoute(route string, params map[string]string) string {
	return describeAction(route, params)
}

// describeAction is what the route does, with its URL parameters.
func describeAction(route string, params map[string]string) string {
	out := proposable[route]
	for k, v := range params {
		out = strings.ReplaceAll(out, "{"+k+"}", v)
	}
	return out
}

// showValue renders a JSON value with every string in it through
// showString, so a list or an object hides nothing either.
func showValue(v any) string {
	switch t := v.(type) {
	case string:
		return showString(t)
	case []any:
		items := make([]string, len(t))
		for i, item := range t {
			items[i] = showValue(item)
		}
		return "[" + strings.Join(items, ", ") + "]"
	case map[string]any:
		items := make([]string, 0, len(t))
		for _, k := range slices.Sorted(maps.Keys(t)) {
			items = append(items, showString(k)+": "+showValue(t[k]))
		}
		return "{" + strings.Join(items, ", ") + "}"
	}
	b, _ := json.Marshal(v)
	return string(b)
}

var (
	whitespaceRun = regexp.MustCompile(` {3,}`)
	plainWord     = regexp.MustCompile(`^[A-Za-z0-9_.\-]*$`)
)

// showString quotes a value so nothing in it can hide the rest: control
// and invisible characters are escaped, and a run of spaces is counted.
func showString(s string) string {
	return whitespaceRun.ReplaceAllStringFunc(strconv.Quote(s), func(run string) string {
		return fmt.Sprintf("<%d spaces>", len(run))
	})
}

// proposalBodies are the request types of the proposable routes that take
// a body, the same ones their handlers decode. A proposal's body must
// decode into its route's type with no unknown field, so nothing rides
// along that the summary shows but the handler ignores; a route not
// listed takes no body.
var proposalBodies = map[string]func() any{
	"PATCH /api/projects/{project}":                                             func() any { return new(apiv1.UpdateProjectRequest) },
	"POST /api/projects/{project}/services":                                     func() any { return new(apiv1.CreateServiceRequest) },
	"POST /api/projects/{project}/addons":                                       func() any { return new(apiv1.CreateAddonRequest) },
	"PATCH /api/projects/{project}/services/{service}":                          func() any { return new(projects.PatchServiceRequest) },
	"POST /api/projects/{project}/services/{service}/changes":                   func() any { return new(projects.ServiceChangesRequest) },
	"PUT /api/projects/{project}/services/{service}/env-vars/{name}":            func() any { return new(apiv1.SetEnvVarRequest) },
	"POST /api/projects/{project}/services/{service}/domains":                   func() any { return new(apiv1.AddDomainRequest) },
	"PUT /api/projects/{project}/services/{service}/subscribed-addons":          func() any { return new(setSubscribedAddonsRequest) },
	"PUT /api/projects/{project}/services/{service}/shared-env-keys":            func() any { return new(setSharedEnvKeysRequest) },
	"PUT /api/projects/{project}/services/{service}/envs/{env}/env-vars/{name}": func() any { return new(apiv1.SetEnvVarRequest) },
	"POST /api/projects/{project}/services/{service}/envs/{env}/domains":        func() any { return new(addEnvDomainRequest) },
	"PUT /api/projects/{project}/services/{service}/envs/{env}/domains":         func() any { return new(setEnvDomainsRequest) },
	"PUT /api/projects/{project}/services/{service}/envs/{env}/maintenance":     func() any { return new(projects.EnvMaintenance) },
	"PUT /api/projects/{project}/services/{service}/envs/{env}/ip-allowlist":    func() any { return new(projects.SetEnvIPAllowListRequest) },
	"PATCH /api/projects/{project}/addons/{addon}":                              func() any { return new(apiv1.UpdateAddonRequest) },
	"PUT /api/projects/{project}/addons/{addon}/placement":                      func() any { return new(kube.KusoPlacement) },
}

// unknownBodyField says why a proposal's body isn't one its route's
// handler reads in full, or "" when it is.
func unknownBodyField(route string, body []byte) string {
	trimmed := bytes.TrimSpace(body)
	newBody, ok := proposalBodies[route]
	if !ok {
		if len(trimmed) == 0 || string(trimmed) == "{}" || string(trimmed) == "null" {
			return ""
		}
		return "this change takes no body, and one was sent"
	}
	if len(trimmed) == 0 {
		return ""
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(newBody()); err != nil {
		return "the body isn't one this change reads in full: " + err.Error()
	}
	if dec.More() {
		return "the body holds more than one JSON value"
	}
	return ""
}

// ChangeRequests is the change request store and its HTTP surface.
type ChangeRequests struct {
	DB        *db.DB
	Kube      *kube.Client
	Namespace string
	Audit     *audit.Service
	Notify    *notify.Dispatcher
	Logger    *slog.Logger
	// Replay serves an approved request; the API's own router.
	Replay http.Handler
	// Projects runs a proposed change's validation before it is stored,
	// for the routes validateProposal knows. nil stores it unchecked.
	Projects *projects.Service
}

// validateProposal runs the checks the direct write would, so a change
// that can't be made is refused now rather than at approval. Only the
// service settings patch has a write-free validator; other routes pass.
func (c *ChangeRequests) validateProposal(ctx context.Context, route string, params map[string]string, body []byte) error {
	if c.Projects == nil || route != "PATCH /api/projects/{project}/services/{service}" {
		return nil
	}
	var req projects.PatchServiceRequest
	if err := json.Unmarshal(body, &req); err != nil {
		return fmt.Errorf("%w: %s", projects.ErrInvalid, err.Error())
	}
	return c.Projects.ValidatePatch(ctx, params["project"], params["service"], req)
}

// Propose turns an opted-in request the production rule refuses into a
// change request. Runs after authentication, outside the production gate.
func (c *ChangeRequests) Propose(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions {
			next.ServeHTTP(w, r)
			return
		}
		if !truthy(q.Get("propose")) || c.DB == nil {
			c.markUnproposable(next, w, r)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			writeErr(w, http.StatusRequestEntityTooLarge, "read body: "+err.Error())
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		reason := strings.TrimSpace(q.Get("proposeReason"))
		q.Del("propose")
		q.Del("proposeReason")
		r.URL.RawQuery = q.Encode()
		pw := &proposeWriter{ResponseWriter: w}
		next.ServeHTTP(pw, r)
		if !pw.held {
			return
		}
		var refusal struct {
			Error string `json:"error"`
			Code  string `json:"code"`
		}
		_ = json.Unmarshal(pw.buf.Bytes(), &refusal)
		rc := chi.RouteContext(r.Context())
		claims, _ := auth.ClaimsFromContext(r.Context())
		if (refusal.Code != ProductionAccessCode && !envLimitedRefusal(r, claims, refusal.Code)) || rc == nil {
			pw.release()
			return
		}
		route := r.Method + " " + rc.RoutePattern()
		why := whyNotProposable(route, q, body, rc.URLParam("name"))
		if pw.Header().Get(RefusedMidwayHeader) != "" {
			// Writes before the refused one may have landed: a replay
			// would not be the change that was asked for.
			why = "it was refused while being applied, and part of it may have been made; ask a project admin to make it"
		}
		pw.Header().Del(RefusedMidwayHeader)
		pw.Header().Del("Content-Length")
		c.record(w, r, claims, rc, body, reason, refusal.Error, why)
	})
}

// proposeHint ends the refusal of a write an env-limited token's owner
// could send to a project admin as it is.
const proposeHint = "; or propose it to a project admin: rerun with --propose (kuso CLI) or use change_requests action=propose (MCP)"

// envLimitedRefusal reports whether a refusal is an env-limited token's
// handler refusing what is outside its environments; its owner's change
// goes to an admin all the same.
func envLimitedRefusal(r *http.Request, claims *auth.Claims, code any) bool {
	return claims != nil && claims.Scope.EnvLimited() && code == "forbidden" && claims.OwnerEdits(chi.URLParam(r, "project"))
}

// bodyCopy keeps the first proposeBodyCap bytes of a request body.
type bodyCopy struct {
	bytes.Buffer
	over bool
}

const proposeBodyCap = 1 << 20

func (b *bodyCopy) Write(p []byte) (int, error) {
	if room := proposeBodyCap - b.Len(); len(p) > room {
		b.over = true
		b.Buffer.Write(p[:max(room, 0)])
		return len(p), nil
	}
	return b.Buffer.Write(p)
}

// readBody is the body the handler read through tee, then the rest of it.
func readBody(r *http.Request, tee *bodyCopy) ([]byte, bool) {
	_, err := io.Copy(tee, r.Body)
	return tee.Bytes(), err == nil && !tee.over
}

// markUnproposable serves a request made without ?propose=1. A production
// refusal of a route or query that can't become a change request says
// proposable:false, so a client doesn't offer to send it for approval.
// The body isn't read here; a secret in it is found on the retry. An
// env-limited token's refusal of what it could propose says so instead.
func (c *ChangeRequests) markUnproposable(next http.Handler, w http.ResponseWriter, r *http.Request) {
	pw := &proposeWriter{ResponseWriter: w}
	tee := &bodyCopy{}
	if r.Body != nil && c.DB != nil {
		r.Body = struct {
			io.Reader
			io.Closer
		}{io.TeeReader(r.Body, tee), r.Body}
	}
	next.ServeHTTP(pw, r)
	if !pw.held {
		return
	}
	var refusal map[string]any
	rc := chi.RouteContext(r.Context())
	if json.Unmarshal(pw.buf.Bytes(), &refusal) != nil || rc == nil {
		pw.release()
		return
	}
	if claims, _ := auth.ClaimsFromContext(r.Context()); c.DB != nil && envLimitedRefusal(r, claims, refusal["code"]) {
		msg, _ := refusal["error"].(string)
		if body, whole := readBody(r, tee); whole && pw.Header().Get(RefusedMidwayHeader) == "" && msg != "" &&
			whyNotProposable(r.Method+" "+rc.RoutePattern(), r.URL.Query(), body, rc.URLParam("name")) == "" {
			refusal["error"] = msg + proposeHint
			c.rewrite(pw, refusal)
			return
		}
	}
	if refusal["code"] != ProductionAccessCode {
		pw.release()
		return
	}
	if _, set := refusal["proposable"]; set {
		pw.release()
		return
	}
	if pw.Header().Get(RefusedMidwayHeader) == "" && whyNotProposable(r.Method+" "+rc.RoutePattern(), r.URL.Query(), nil, "") == "" {
		pw.release()
		return
	}
	refusal["proposable"] = false
	c.rewrite(pw, refusal)
}

func (c *ChangeRequests) rewrite(pw *proposeWriter, refusal map[string]any) {
	b, err := json.Marshal(refusal)
	if err != nil {
		pw.release()
		return
	}
	pw.buf.Reset()
	pw.buf.Write(b)
	pw.Header().Del("Content-Length")
	pw.release()
}

// ProposeRefused is the auth.ScopeRefusalHandler: an opted-in request an
// env-limited token's scope refused, whose owner may edit the project,
// becomes a change request like one the production rule refused. Approval
// replays it as the admin, so nothing is decided on this token's word.
// Without ?propose=1 the refusal says it could be proposed, when it could.
func (c *ChangeRequests) ProposeRefused(w http.ResponseWriter, r *http.Request, claims *auth.Claims, err error) bool {
	q := r.URL.Query()
	if r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions || c.DB == nil {
		return false
	}
	rc := chi.RouteContext(r.Context())
	project := chi.URLParam(r, "project")
	if rc == nil || project == "" || !claims.RefusedOnlyForEnvironments(r.Method, rc.RoutePattern(), project) || !claims.OwnerEdits(project) {
		return false
	}
	if !truthy(q.Get("propose")) {
		body, whole := readBody(r, &bodyCopy{})
		if !whole || whyNotProposable(r.Method+" "+rc.RoutePattern(), q, body, rc.URLParam("name")) != "" {
			return false
		}
		writeErr(w, http.StatusForbidden, "forbidden: "+err.Error()+proposeHint)
		return true
	}
	body, rerr := io.ReadAll(r.Body)
	if rerr != nil {
		writeErr(w, http.StatusRequestEntityTooLarge, "read body: "+rerr.Error())
		return true
	}
	reason := strings.TrimSpace(q.Get("proposeReason"))
	q.Del("propose")
	q.Del("proposeReason")
	r.URL.RawQuery = q.Encode()
	r = r.WithContext(auth.ContextWithClaims(r.Context(), claims))
	c.record(w, r, claims, rc, body, reason, "forbidden: "+err.Error(), whyNotProposable(r.Method+" "+rc.RoutePattern(), q, body, rc.URLParam("name")))
	return true
}

// record stores a refused request as a change request and answers 202, or
// answers the refusal with why when it can't be one.
func (c *ChangeRequests) record(w http.ResponseWriter, r *http.Request, claims *auth.Claims, rc *chi.Context, body []byte, reason, refusal, why string) {
	if why != "" {
		writeErrExtra(w, http.StatusForbidden, refusal+". It can't be sent for approval: "+why, ProductionAccessCode, map[string]any{"proposable": false})
		return
	}
	route := r.Method + " " + rc.RoutePattern()
	params := map[string]string{}
	for i, k := range rc.URLParams.Keys {
		params[k] = rc.URLParams.Values[i]
	}
	if err := c.validateProposal(r.Context(), route, params, body); err != nil {
		switch {
		case errors.Is(err, projects.ErrInvalid):
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		case errors.Is(err, projects.ErrNotFound):
			writeErr(w, http.StatusNotFound, "service not found")
			return
		}
		// Not the change's fault: the approval replay checks it again.
		if c.Logger != nil {
			c.Logger.Warn("change request: validate before storing", "route", route, "err", err)
		}
	}
	targets, err := c.targets(r.Context(), route, params, r.URL.Query(), body)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "record the change request: "+err.Error())
		return
	}
	summary, omitted := describeChange(route, params, r.URL.Query(), body)
	cr := &db.ChangeRequest{
		// Escaped: a decoded %3F in a parameter would replay as a query.
		Project: params["project"], Method: r.Method, Path: r.URL.EscapedPath(), Query: r.URL.RawQuery, Route: route,
		Body: string(body), Summary: summary, Reason: reason,
		Targets:     targets,
		RequestedBy: claims.UserID, RequesterName: c.requesterName(r.Context(), claims),
		ExpiresAt: time.Now().UTC().Add(ChangeRequestTTL),
	}
	if len(cr.Reason) > 500 {
		cr.Reason = cr.Reason[:500]
	}
	ctx := context.WithoutCancel(r.Context())
	if err := c.DB.InsertChangeRequest(ctx, cr); err != nil {
		writeErr(w, http.StatusInternalServerError, "record the change request: "+err.Error())
		return
	}
	c.log(ctx, cr, "change_request.create", "info", fmt.Sprintf("%s asked to %s", cr.RequesterName, cr.Summary))
	c.emit(cr, "Change request: "+describeAction(route, params), createdNotice(cr, omitted))
	writeJSON(w, http.StatusAccepted, map[string]any{
		"changeRequest": cr,
		"message":       fmt.Sprintf("This needs a project admin, so it is now change request %s for the admins of %s. See it with: kuso request show %s", cr.ID, cr.Project, cr.ID),
	})
}

// createdNotice describes a new request for the admins. Channels cut a
// long description, so what to do comes first: the summary is never the
// whole review.
func createdNotice(cr *db.ChangeRequest, omitted int) string {
	desc := fmt.Sprintf("Read the full change with kuso request show %s, then approve it with kuso request approve %s.", cr.ID, cr.ID)
	if omitted > 0 {
		desc += fmt.Sprintf(" %d of its fields are not in this summary.", omitted)
	}
	return desc + fmt.Sprintf(" %s asks a project admin of %s to %s", cr.RequesterName, cr.Project, cr.Summary)
}

func truthy(v string) bool { return v == "1" || v == "true" || v == "yes" }

// requesterName is callerName, with the API token's name when the request
// came with one: an agent's request reads as the agent's, not its owner's.
func (c *ChangeRequests) requesterName(ctx context.Context, claims *auth.Claims) string {
	name := callerName(claims)
	if claims == nil || claims.Strategy != "token" || claims.ID == "" || c.DB == nil {
		return name
	}
	toks, err := c.DB.ListTokensForUser(ctx, claims.UserID)
	if err != nil {
		return name
	}
	for _, t := range toks {
		if t.ID == claims.ID && t.Name.Valid && t.Name.String != "" {
			return name + " (token " + t.Name.String + ")"
		}
	}
	return name
}

func callerName(c *auth.Claims) string {
	if c == nil {
		return ""
	}
	if c.Username != "" {
		return c.Username
	}
	return c.UserID
}

// proposeWriter holds back a 403, which may become a change request, and
// passes everything else straight through.
type proposeWriter struct {
	http.ResponseWriter
	held, wrote bool
	code        int
	buf         bytes.Buffer
}

func (p *proposeWriter) Unwrap() http.ResponseWriter { return p.ResponseWriter }

func (p *proposeWriter) WriteHeader(code int) {
	if p.wrote {
		return
	}
	if code < http.StatusOK {
		p.ResponseWriter.WriteHeader(code)
		return
	}
	p.wrote, p.code = true, code
	if code == http.StatusForbidden {
		p.held = true
		return
	}
	p.ResponseWriter.WriteHeader(code)
}

func (p *proposeWriter) Write(b []byte) (int, error) {
	if !p.wrote {
		p.WriteHeader(http.StatusOK)
	}
	if p.held {
		return p.buf.Write(b)
	}
	return p.ResponseWriter.Write(b)
}

func (p *proposeWriter) Flush() {
	if f, ok := p.ResponseWriter.(http.Flusher); ok && !p.held {
		f.Flush()
	}
}

func (p *proposeWriter) release() {
	p.ResponseWriter.WriteHeader(p.code)
	_, _ = p.ResponseWriter.Write(p.buf.Bytes())
}

// targets is what the change acts on, as it is now: the addon, the
// environment, the service or the project, whichever the path names most
// narrowly. A later change to it makes the request stale.
func (c *ChangeRequests) targets(ctx context.Context, route string, params map[string]string, query url.Values, body []byte) ([]db.ChangeTarget, error) {
	project := params["project"]
	if c.Kube == nil || project == "" {
		return []db.ChangeTarget{}, nil
	}
	ns := projectNamespace(ctx, c.Kube, c.Namespace, project)
	var kind, name string
	var gvr schema.GroupVersionResource
	switch {
	case params["addon"] != "":
		kind, name, gvr = "addon", addons.CRName(project, params["addon"]), kube.GVRAddons
	case params["service"] != "" && params["env"] != "":
		kind, gvr = "environment", kube.GVREnvironments
		if e, err := c.Kube.ResolveServiceEnv(ctx, ns, project, params["service"], params["env"]); err == nil {
			name = e.Name
		} else {
			name = kube.ServiceFQN(project, params["service"]) + "-" + params["env"]
		}
	case params["service"] != "":
		kind, name, gvr = "service", kube.ServiceFQN(project, params["service"]), kube.GVRServices
	case params["env"] != "":
		kind, name, gvr = "environment", params["env"], kube.GVREnvironments
	default:
		kind, name, gvr, ns = "project", project, kube.GVRProjects, c.Namespace
	}
	value, err := c.valueFingerprint(ctx, ns, params, query, changedVars(route, params, body))
	if err != nil {
		return nil, err
	}
	return []db.ChangeTarget{{Kind: kind, Name: name, Generation: c.generation(ctx, gvr, ns, name), Value: value}}, nil
}

// changedVars names the variables and secrets of a service that a request
// sets or removes, sorted.
func changedVars(route string, params map[string]string, body []byte) []string {
	var names []string
	switch {
	case params["service"] == "":
	case strings.HasSuffix(route, "/env-vars/{name}"):
		names = []string{params["name"]}
	case strings.HasSuffix(route, "/secrets/{key}"):
		names = []string{params["key"]}
	case strings.HasSuffix(route, "/changes"):
		var req projects.ServiceChangesRequest
		if json.Unmarshal(body, &req) != nil {
			return nil
		}
		for _, v := range req.EnvSet {
			names = append(names, v.Name)
		}
		names = append(names, req.EnvUnset...)
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// valueFingerprint hashes what the service's Secret, and the Secret of the
// environment the request names, hold for names. "" without names.
func (c *ChangeRequests) valueFingerprint(ctx context.Context, ns string, params map[string]string, query url.Values, names []string) (string, error) {
	if len(names) == 0 {
		return "", nil
	}
	project, env := params["project"], params["env"]
	if env == "" {
		env = query.Get("env")
	}
	service, _ := c.Kube.ServiceEnvTarget(ctx, ns, project, params["service"], env)
	service = strings.TrimPrefix(kube.ServiceFQN(project, service), project+"-")
	secrets := []string{kube.ServiceSecretName(project, service)}
	if env != "" {
		own := kube.EnvSecretName(project, service, env)
		e, err := c.Kube.ResolveServiceEnv(ctx, ns, project, params["service"], env)
		switch {
		case err == nil:
			own = kube.EnvWriteSecret(project, service, env, e)
		case !errors.Is(err, kube.ErrEnvNotFound):
			return "", fmt.Errorf("find the environment: %w", err)
		}
		secrets = append(secrets, own)
	}
	h := sha256.New()
	for _, secret := range secrets {
		sec, err := c.Kube.GetOwnedSecret(ctx, ns, project, secret)
		if err != nil && !kube.IsNotFoundOrNotOwned(err) {
			return "", fmt.Errorf("read the current value: %w", err)
		}
		for _, name := range names {
			var value []byte
			set := false
			if err == nil {
				value, set = sec.Data[name]
			}
			fmt.Fprintf(h, "%q %q %t %q\n", secret, name, set, value)
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (c *ChangeRequests) generation(ctx context.Context, gvr schema.GroupVersionResource, ns, name string) int64 {
	if ns == "" {
		ns = c.Namespace
	}
	u, err := c.Kube.Dynamic.Resource(gvr).Namespace(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return 0
	}
	// A CR without a status subresource bumps nothing on its own; the
	// annotations count too (the recycle bin marks objects there).
	g := u.GetGeneration()
	if g == 0 {
		g = 1
	}
	if kube.InBin(u.GetAnnotations()) {
		g = -g
	}
	return g
}

// stale names the target that changed since the request was made.
func (c *ChangeRequests) stale(ctx context.Context, cr *db.ChangeRequest) (string, error) {
	params := map[string]string{"project": cr.Project}
	rctx := chi.NewRouteContext()
	if c.Replay != nil {
		if rt, ok := c.Replay.(chi.Routes); ok && rt.Match(rctx, cr.Method, cr.Path) {
			for i, k := range rctx.URLParams.Keys {
				params[k] = rctx.URLParams.Values[i]
			}
		}
	}
	query, _ := url.ParseQuery(cr.Query)
	now, err := c.targets(ctx, cr.Route, params, query, []byte(cr.Body))
	if err != nil {
		return "", err
	}
	for i, t := range cr.Targets {
		if i >= len(now) {
			return t.Kind + " " + t.Name, nil
		}
		if t.Value != "" && now[i].Value != t.Value {
			return "the value of " + strings.Join(changedVars(cr.Route, params, []byte(cr.Body)), " or "), nil
		}
		now[i].Value = t.Value
		if now[i] != t {
			return t.Kind + " " + t.Name, nil
		}
	}
	return "", nil
}

func (c *ChangeRequests) log(ctx context.Context, cr *db.ChangeRequest, action, sev, msg string) {
	if c.Audit == nil {
		return
	}
	c.Audit.Log(ctx, audit.Entry{User: auditUser(ctx), Severity: sev, Action: action, Pipeline: cr.Project, Resource: "changerequest", Message: msg + " (" + cr.ID + ")"})
}

func (c *ChangeRequests) emit(cr *db.ChangeRequest, title, desc string) {
	if c.Notify == nil {
		return
	}
	c.Notify.Emit(notify.Event{
		Type: notify.EventChangeRequest, Timestamp: time.Now().UTC(), Project: cr.Project, Title: title, Description: desc,
		Severity: "info", URL: "/projects/" + url.PathEscape(cr.Project) + "/settings#requests",
		Extra: map[string]string{"changeRequest": cr.ID, "status": cr.Status, "requestedBy": cr.RequesterName},
	})
}

// Mount registers the change request routes.
func (c *ChangeRequests) Mount(r chi.Router) {
	r.Get("/api/change-requests", c.List)
	r.Get("/api/change-requests/{id}", c.Get)
	r.Post("/api/change-requests/{id}/approve", c.Approve)
	r.Post("/api/change-requests/{id}/reject", c.Reject)
}

// List shows the requests the caller made and those of the projects they
// administer (?project=, ?status=, ?mine=1).
func (c *ChangeRequests) List(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	claims, ok := auth.ClaimsFromContext(ctx)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	q := r.URL.Query()
	f := db.ChangeFilter{Status: q.Get("status"), RequestedBy: claims.UserID}
	if claims.Scope != nil {
		f.RequestedIn = claims.Scope.Projects
	}
	if !truthy(q.Get("mine")) {
		f.Projects = c.adminProjects(ctx, q.Get("project"))
	}
	out, err := c.DB.ListChangeRequests(ctx, f)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "list change requests: "+err.Error())
		return
	}
	if p := q.Get("project"); p != "" {
		kept := out[:0]
		for _, cr := range out {
			if cr.Project == p {
				kept = append(kept, cr)
			}
		}
		out = kept
	}
	writeJSON(w, http.StatusOK, out)
}

// adminProjects are the projects whose requests the caller decides.
func (c *ChangeRequests) adminProjects(ctx context.Context, only string) []string {
	var names []string
	if only != "" {
		names = []string{only}
	} else if c.Kube != nil {
		ps, err := c.Kube.ListKusoProjects(ctx, c.Namespace)
		if err != nil {
			return nil
		}
		for _, p := range ps {
			names = append(names, p.Name)
		}
	}
	out := []string{}
	for _, p := range names {
		if mayDecide(ctx, c.DB, p) {
			out = append(out, p)
		}
	}
	return out
}

// mayDecide: a project admin who may change production.
func mayDecide(ctx context.Context, d *db.DB, project string) bool {
	claims, ok := auth.ClaimsFromContext(ctx)
	return ok && callerRoleIn(ctx, d, project) == db.ProjectRoleAdmin && claims.MayChangeProduction(ctx, project)
}

func (c *ChangeRequests) load(w http.ResponseWriter, r *http.Request) (*db.ChangeRequest, bool) {
	ctx := r.Context()
	cr, err := c.DB.GetChangeRequest(ctx, chi.URLParam(r, "id"))
	if errors.Is(err, sql.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "no such change request")
		return nil, false
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return nil, false
	}
	claims, _ := auth.ClaimsFromContext(ctx)
	if claims == nil || !claims.Scope.AllowsProject(cr.Project) || cr.RequestedBy != claims.UserID && callerRoleIn(ctx, c.DB, cr.Project) == "" {
		writeErr(w, http.StatusNotFound, "no such change request")
		return nil, false
	}
	return cr, true
}

// Get shows one request, with whether its target changed since.
func (c *ChangeRequests) Get(w http.ResponseWriter, r *http.Request) {
	cr, ok := c.load(w, r)
	if !ok {
		return
	}
	out := map[string]any{"changeRequest": cr}
	if cr.Status == db.ChangePending {
		s, err := c.stale(r.Context(), cr)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		if s != "" {
			out["staleBecause"] = s + " changed since the request was made"
		}
		out["mayDecide"] = mayDecide(r.Context(), c.DB, cr.Project)
	}
	writeJSON(w, http.StatusOK, out)
}

type decision struct {
	Note string `json:"note"`
}

// readDecision reads the optional {note}; false when it has already answered.
func readDecision(w http.ResponseWriter, r *http.Request) (decision, bool) {
	var d decision
	if err := decodeStrict(io.LimitReader(r.Body, 4096), &d); err != nil && !errors.Is(err, io.EOF) {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return d, false
	}
	d.Note = strings.TrimSpace(d.Note)
	return d, true
}

// Reject turns a request down; its requester may withdraw it the same way.
func (c *ChangeRequests) Reject(w http.ResponseWriter, r *http.Request) {
	cr, ok := c.load(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	claims, _ := auth.ClaimsFromContext(ctx)
	status := db.ChangeRejected
	switch {
	case mayDecide(ctx, c.DB, cr.Project):
	case cr.RequestedBy == claims.UserID:
		status = db.ChangeWithdrawn
	default:
		writeErr(w, http.StatusForbidden, "forbidden: deciding a change request needs the project admin role of "+cr.Project)
		return
	}
	d, ok := readDecision(w, r)
	if !ok {
		return
	}
	if err := c.DB.ClaimChangeRequest(ctx, cr.ID, status, claims.UserID, callerName(claims), d.Note); err != nil {
		c.decideFail(w, err)
		return
	}
	cr, _ = c.DB.GetChangeRequest(ctx, cr.ID)
	c.log(ctx, cr, "change_request."+status, "info", fmt.Sprintf("%s %s the request of %s to %s", callerName(claims), status, cr.RequesterName, cr.Summary))
	c.emit(cr, "Change request "+status+": "+cr.Summary, fmt.Sprintf("%s %s it. %s", callerName(claims), status, d.Note))
	writeJSON(w, http.StatusOK, map[string]any{"changeRequest": cr})
}

func (c *ChangeRequests) decideFail(w http.ResponseWriter, err error) {
	if errors.Is(err, db.ErrChangeDecided) {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	writeErr(w, http.StatusInternalServerError, err.Error())
}

// Approve replays the request as the caller, who must be a project admin
// that may change production, unless its target changed since.
func (c *ChangeRequests) Approve(w http.ResponseWriter, r *http.Request) {
	cr, ok := c.load(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	claims, _ := auth.ClaimsFromContext(ctx)
	if !mayDecide(ctx, c.DB, cr.Project) {
		writeErr(w, http.StatusForbidden, "forbidden: approving a change request needs the project admin role of "+cr.Project)
		return
	}
	if cr.Status != db.ChangePending {
		writeErr(w, http.StatusConflict, fmt.Sprintf("this change request is %s", cr.Status))
		return
	}
	d, ok := readDecision(w, r)
	if !ok {
		return
	}
	s, err := c.stale(ctx, cr)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if s != "" {
		if err := c.DB.ClaimChangeRequest(ctx, cr.ID, db.ChangeStale, claims.UserID, callerName(claims), d.Note); err != nil {
			c.decideFail(w, err)
			return
		}
		cr, _ = c.DB.GetChangeRequest(ctx, cr.ID)
		c.emit(cr, "Change request out of date: "+cr.Summary, s+" changed after the request was made; it needs a new one.")
		writeErrCode(w, http.StatusConflict, fmt.Sprintf("%s changed after the request was made, so it was not applied; ask for a new one", s), "stale")
		return
	}
	if c.Replay == nil {
		writeErr(w, http.StatusServiceUnavailable, "change requests can't be applied on this server")
		return
	}
	if err := c.DB.ClaimChangeRequest(ctx, cr.ID, db.ChangeApplying, claims.UserID, callerName(claims), d.Note); err != nil {
		c.decideFail(w, err)
		return
	}
	status, msg := c.replay(r, cr)
	final := db.ChangeApplied
	if status >= 300 {
		final = db.ChangeFailed
	}
	bg := context.WithoutCancel(ctx)
	if err := c.DB.FinishChangeRequest(bg, cr.ID, final, status, msg); err != nil {
		writeErr(w, http.StatusInternalServerError, "applied, but recording that failed: "+err.Error())
		return
	}
	cr, _ = c.DB.GetChangeRequest(bg, cr.ID)
	sev := "warn"
	if final == db.ChangeFailed {
		sev = "error"
	}
	c.log(bg, cr, "change_request."+final, sev, fmt.Sprintf("%s approved the request of %s to %s: %d %s", callerName(claims), cr.RequesterName, cr.Summary, status, msg))
	c.emit(cr, "Change request "+final+": "+cr.Summary, fmt.Sprintf("%s approved the request of %s; the result was %d %s", callerName(claims), cr.RequesterName, status, msg))
	code := http.StatusOK
	if final == db.ChangeFailed {
		code = http.StatusUnprocessableEntity
	}
	writeJSON(w, code, map[string]any{"changeRequest": cr})
}

// replay sends the stored request through the API as the approver: with
// the approver's own credentials, through every middleware and check.
func (c *ChangeRequests) replay(r *http.Request, cr *db.ChangeRequest) (int, string) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	// A path stored decoded, before they were kept escaped, can carry a
	// query the summary didn't show.
	if strings.ContainsAny(cr.Path, "?#") {
		return http.StatusBadRequest, "the request's path holds a ? or #; make the request again"
	}
	// Stored before such a body was refused.
	if k := repeatedKey([]byte(cr.Body)); k != "" {
		return http.StatusBadRequest, fmt.Sprintf("the request's body holds %q more than once, and its summary shows only one of them; make the request again", k)
	}
	target := cr.Path
	if cr.Query != "" {
		target += "?" + cr.Query
	}
	req, err := http.NewRequestWithContext(ctx, cr.Method, target, strings.NewReader(cr.Body))
	if err != nil {
		return http.StatusInternalServerError, err.Error()
	}
	req.Header = r.Header.Clone()
	req.Header.Del("Content-Length")
	req.Header.Del("Accept-Encoding")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Kuso-Change-Request", cr.ID)
	req.RemoteAddr, req.Host = r.RemoteAddr, r.Host
	rec := httptest.NewRecorder()
	c.Replay.ServeHTTP(rec, req)
	var env struct {
		Error string `json:"error"`
	}
	if rec.Code >= 300 {
		_ = json.Unmarshal(rec.Body.Bytes(), &env)
		if env.Error == "" {
			env.Error = http.StatusText(rec.Code)
		}
		return rec.Code, env.Error
	}
	return rec.Code, "applied"
}
