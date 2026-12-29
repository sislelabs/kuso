package http

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/addons"
	"kuso/server/internal/audit"
	"kuso/server/internal/auth"
	"kuso/server/internal/buildkittls"
	"kuso/server/internal/builds"
	"kuso/server/internal/config"
	"kuso/server/internal/crons"
	"kuso/server/internal/db"
	"kuso/server/internal/github"
	httphandlers "kuso/server/internal/http/handlers"
	"kuso/server/internal/incidents"
	"kuso/server/internal/instancepg"
	"kuso/server/internal/instancesecrets"
	"kuso/server/internal/kube"
	"kuso/server/internal/logs"
	"kuso/server/internal/podusage"
	"kuso/server/internal/projects"
	"kuso/server/internal/projectsecrets"
	"kuso/server/internal/registryauth"
	"kuso/server/internal/rehearsal"
	"kuso/server/internal/runs"
	"kuso/server/internal/secrets"
	"kuso/server/internal/status"
)

// publicRoutes verify no JWT (logout verifies one only to revoke it).
// Adding a route here means it has been checked that a scoped token can't
// do more on it than an anonymous caller.
var publicRoutes = []string{
	"GET /api/auth/github",
	"GET /api/auth/github/callback",
	"GET /api/auth/methods",
	"GET /api/auth/oauth2",
	"GET /api/auth/oauth2/callback",
	"GET /api/github/manifest-callback",
	"GET /api/github/setup-callback",
	"GET /api/invites/lookup/{token}",
	"GET /api/invites/redeem/oauth/start",
	"GET /api/marketplace/{app}/icon",
	"GET /api/reviews/{token}",
	"GET /bootstrap",
	"GET /healthz",
	"GET /install-cli.sh",
	"GET /install.sh",
	"GET /readyz",
	"POST /api/auth/login",
	"POST /api/auth/logout",
	"POST /api/github/webhook",
	"POST /api/hooks/deploy/{project}/{service}/{token}",
	"POST /api/incidents/{id}/findings",
	"POST /api/incidents/{id}/pr",
	"POST /api/invites/redeem",
	"POST /api/reviews/{token}/decision",
	"POST /api/webhooks/github",
	"POST /bootstrap/register-node",
}

// deployRoutes is everything a deploy token may do beyond reading.
var deployRoutes = []string{
	"POST /api/projects/{project}/services/{service}/builds",
	"POST /api/projects/{project}/services/{service}/builds/{build}/cancel",
	"POST /api/projects/{project}/services/{service}/builds/{build}/retry-release",
	"POST /api/projects/{project}/services/{service}/builds/{build}/rollback",
	"POST /api/projects/{project}/services/{service}/envs/{env}/domains/{host}/reissue",
	"POST /api/projects/{project}/services/{service}/promote",
	"POST /api/projects/{project}/services/{service}/restart",
	"PUT /api/projects/{project}/services/{service}/envs/{env}/image",
}

// readMutations are the non-GET routes open to read tokens: the ones that
// re-dispatch every call they make through the router (checked again
// there), the caller's own view of the "Needs you" list and a token's
// own renewal, and a SQL query, which the server runs in a read-only
// transaction.
var readMutations = []string{
	"POST /api/projects/{project}/addons/{addon}/sql/query",
	"POST /api/ws/ticket",
	"POST /mcp",
	"POST /api/tokens/self/renew",
	"POST /api/projects/{project}/fixes/{playbook}",
	"POST /api/needs/{id}/dismiss",
	"DELETE /api/needs/{id}/dismiss",
}

// redispatchMutations need more than read access but change nothing
// themselves: each step is its own request through the router, checked
// against both tables again.
var redispatchMutations = []string{
	"POST /api/sessions/{session}/undo",
}

// globalRoutes name no project. The list ones filter their answer.
var globalRoutes = []string{
	"DELETE /api/needs/{id}/dismiss",
	"GET /api/auth/session",
	"GET /api/capacity",
	"GET /api/change-requests",
	"GET /api/change-requests/{id}",
	"GET /api/cost",
	"GET /api/domains/status",
	"GET /api/errors/summary",
	"GET /api/fixes",
	"GET /api/insights",
	"GET /api/kubernetes/envs/{env}/metrics",
	"GET /api/kubernetes/envs/{env}/timeseries",
	"GET /api/needs",
	"GET /api/openapi.json",
	"GET /api/projects",
	"GET /api/projects/pulse",
	"GET /api/projects/summary",
	"GET /api/sessions",
	"GET /api/sessions/{session}",
	"GET /api/status",
	"GET /api/system/version",
	"GET /api/trash",
	"GET /api/uptime",
	"GET /api/users/profile",
	"GET /api/vulns",
	"POST /api/change-requests/{id}/approve",
	"POST /api/change-requests/{id}/reject",
	"POST /api/needs/{id}/dismiss",
	"POST /api/sessions/{session}/undo",
	"POST /api/tokens/self/renew",
	"POST /api/ws/ticket",
	"POST /mcp",
}

// unscopedRoutes name a project or open a WebSocket and are closed to every
// limited token on purpose. TestScopedTokenRoutes only proves an unlisted
// route refuses scoped tokens, which is how kuso exec stayed closed to them
// by accident; TestProjectRoutesClassified makes each one a decision.
var unscopedRoutes = map[string]string{
	// The addon's own web UI, proxied for a browser session.
	"/api/projects/{project}/addons/{addon}/webui":   "browser",
	"/api/projects/{project}/addons/{addon}/webui/*": "browser",
	// Who may use the project: a token never grants access.
	"/api/projects/{project}/grants":           "grants",
	"/api/projects/{project}/grants/{grantId}": "grants",
	// Instance-wide backup settings.
	"/api/admin/backup-settings/projects/{project}":        "instance",
	"/api/admin/backup-settings/projects/{project}/policy": "instance",
	// The person's own view.
	"/api/me/project-prefs/{project}": "person",
}

// TestProjectRoutesClassified: a route that names a project, and every
// WebSocket, is in the scope table, public, or in unscopedRoutes.
func TestProjectRoutesClassified(t *testing.T) {
	r, _ := fullRouter(t)
	table := auth.ScopedRoutes()
	seen := map[string]bool{}
	for _, rt := range walkRoutes(t, r) {
		key := rt.String()
		if !strings.Contains(rt.pattern, "{project}") && !strings.HasPrefix(rt.pattern, "/ws/") {
			continue
		}
		if _, ok := unscopedRoutes[rt.pattern]; ok {
			seen[rt.pattern] = true
			continue
		}
		if _, ok := table[key]; !ok && !slices.Contains(publicRoutes, key) {
			t.Errorf("%s is in no scope table: classify it in auth.scopedRoutes and envRoutes, or add it to unscopedRoutes", key)
		}
	}
	for p := range unscopedRoutes {
		if !seen[p] {
			t.Errorf("unscopedRoutes lists %s, which the router doesn't mount", p)
		}
	}
}

// fullRouter mounts every conditional handler. The dependencies are zero
// values, so only requests refused before a handler may be served.
func fullRouter(t *testing.T) (chi.Router, *auth.Issuer) {
	t.Helper()
	t.Setenv("GITHUB_CLIENT_ID", "x")
	t.Setenv("GITHUB_CLIENT_SECRET", "x")
	t.Setenv("GITHUB_CLIENT_CALLBACKURL", "https://x/cb")
	t.Setenv("OAUTH2_CLIENT_ID", "x")
	t.Setenv("OAUTH2_CLIENT_CALLBACKURL", "https://x/cb")
	t.Setenv("OAUTH2_CLIENT_AUTH_URL", "https://x/a")
	t.Setenv("OAUTH2_CLIENT_TOKEN_URL", "https://x/t")
	t.Setenv("OAUTH2_CLIENT_SECRET", "x")
	iss, err := auth.NewIssuer("test-secret", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	kc := &kube.Client{
		Clientset: kubefake.NewSimpleClientset(),
		Dynamic:   dynamicfake.NewSimpleDynamicClient(runtime.NewScheme()),
	}
	t.Cleanup(func() { httphandlers.SetRateLimiterDB(nil) })
	h := NewRouter(Deps{
		DB: &db.DB{}, LogDB: &db.LogDB{}, Issuer: iss, Kube: kc, Namespace: "kuso",
		Projects: &projects.Service{}, Secrets: &secrets.Service{},
		Builds: &builds.Service{BuildkitTLS: &buildkittls.Store{}},
		Logs:   &logs.Service{Kube: kc, Namespace: "kuso"}, Config: &config.Service{},
		Status: &status.Service{}, Addons: &addons.Service{}, Crons: &crons.Service{},
		Rehearsals: &rehearsal.Service{Kube: kc, HomeNS: "kuso"},
		Runs:       &runs.Service{}, ProjectSecrets: &projectsecrets.Service{},
		InstanceSecrets: &instancesecrets.Service{}, InstancePG: &instancepg.Service{},
		Audit: &audit.Service{}, Incidents: &incidents.Manager{},
		Github:       &GithubDeps{Cfg: &github.Config{}},
		RegistryAuth: &registryauth.Store{}, UsageHistory: &podusage.Store{},
		Logger: slog.New(slog.DiscardHandler), BaseCtx: t.Context(),
	})
	return h.(chi.Router), iss
}

type route struct{ method, pattern string }

func (r route) String() string { return r.method + " " + r.pattern }

func walkRoutes(t *testing.T, r chi.Router) []route {
	t.Helper()
	out := allRoutes(t, r)
	if len(out) < 300 {
		t.Fatalf("only %d routes mounted; the test router is missing handlers", len(out))
	}
	return out
}

func allRoutes(t *testing.T, r chi.Router) []route {
	t.Helper()
	var out []route
	if err := chi.Walk(r, func(method, pattern string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		out = append(out, route{method, pattern})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

var routeParam = regexp.MustCompile(`\{[^}]+\}`)

var unknownField = regexp.MustCompile(`unknown field \\?"([^"\\]+)`)

// callKnown is call for a sweep that sends one body to many routes: a field
// the route's body doesn't have is dropped and the rest sent again, so the
// answer is about the fields it does have.
func callKnown(h http.Handler, tok, method, target, body string) *httptest.ResponseRecorder {
	for {
		w := call(h, tok, method, target, body)
		m := unknownField.FindStringSubmatch(w.Body.String())
		var fields map[string]any
		if w.Code != http.StatusBadRequest || m == nil || json.Unmarshal([]byte(body), &fields) != nil {
			return w
		}
		if _, ok := fields[m[1]]; !ok {
			return w
		}
		delete(fields, m[1])
		b, _ := json.Marshal(fields)
		body = string(b)
	}
}

func call(h http.Handler, tok, method, target, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+tok)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

// TestScopedTokenRoutes walks the real router: every route is either in
// the scope table, public, or refuses scoped tokens, and the mutations
// open to read and deploy tokens are exactly the ones listed above.
func TestScopedTokenRoutes(t *testing.T) {
	r, iss := fullRouter(t)
	routes := walkRoutes(t, r)
	table := auth.ScopedRoutes()
	token := func(a auth.Access, projects ...string) string {
		tok, err := iss.Sign(auth.Claims{
			UserID: "admin", Permissions: []string{"settings:admin"},
			Scope: &auth.TokenScope{Access: a, Projects: projects},
		})
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
	rank := map[auth.Access]int{auth.AccessRead: 1, auth.AccessDeploy: 2, auth.AccessFull: 3}

	mounted := map[string]bool{}
	var deploy, global, public []string
	for _, rt := range routes {
		key := rt.String()
		mounted[key] = true
		target := routeParam.ReplaceAllString(rt.pattern, "x1")
		need, inTable := table[key]
		if slices.Contains(publicRoutes, key) {
			public = append(public, key)
			if inTable {
				t.Errorf("%s is public and in the scope table", key)
			}
			continue
		}
		if inTable && need == auth.AccessRead && rt.method != http.MethodGet && !slices.Contains(readMutations, key) {
			t.Errorf("%s mutates and is open to read tokens", key)
		}
		if inTable && need == auth.AccessDeploy {
			deploy = append(deploy, key)
		}
		if inTable && !strings.Contains(rt.pattern, "{project}") {
			global = append(global, key)
		}
		for a, n := range rank {
			tokens := map[string]string{"": token(a, "other")}
			if a != auth.AccessFull {
				tokens["unlimited "] = token(a)
			}
			for label, tok := range tokens {
				allowed := inTable && n >= rank[need] &&
					(label != "" || !strings.Contains(rt.pattern, "{project}"))
				if allowed {
					continue
				}
				w := call(r, tok, rt.method, target, "{}")
				if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "API token's scope") {
					t.Errorf("%s with a %s%s token: %d %s", key, label, a, w.Code, w.Body)
				}
			}
		}
	}
	for key := range table {
		if !mounted[key] {
			t.Errorf("scope table lists %s, which the router doesn't mount", key)
		}
	}
	for _, c := range []struct {
		name      string
		got, want []string
	}{{"deploy", deploy, deployRoutes}, {"global", global, globalRoutes}, {"public", public, publicRoutes}} {
		slices.Sort(c.got)
		if !slices.Equal(c.got, c.want) {
			t.Errorf("%s routes:\n got %s\nwant %s", c.name, strings.Join(c.got, "\n     "), strings.Join(c.want, "\n     "))
		}
	}
}

func TestScopedTokenTicket(t *testing.T) {
	r, iss := fullRouter(t)
	tok, _ := iss.Sign(auth.Claims{UserID: "u", Scope: &auth.TokenScope{Access: auth.AccessRead, Projects: []string{"a"}}})
	for path, want := range map[string]int{
		"/ws/projects/a/services/s/logs":     200,
		"/ws/projects/b/services/s/logs":     403,
		"/ws/projects/a/services/s/terminal": 403,
	} {
		if w := call(r, tok, "POST", "/api/ws/ticket", `{"path":"`+path+`"}`); w.Code != want {
			t.Errorf("ticket for %s: %d, want %d (%s)", path, w.Code, want, w.Body)
		}
	}
	// A ticket carries its scope, so the upgrade is judged by it too.
	c := auth.Claims{UserID: "u", Scope: &auth.TokenScope{Access: auth.AccessRead, Projects: []string{"a"}}}
	for _, path := range []string{"/ws/projects/b/services/s/logs", "/ws/projects/a/services/s/terminal", "/ws/projects/a/addons/d/portforward"} {
		ticket, _ := iss.SignWSTicket(c, path)
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("Sec-WebSocket-Protocol", "kuso.ticket, "+ticket)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "API token's scope") {
			t.Errorf("upgrade %s: %d %s", path, w.Code, w.Body)
		}
	}
}

// TestJWTVerifyCallSites pins the places that turn a token into claims.
// A new one has to go through Middleware or call auth.CheckTokenScope.
func TestJWTVerifyCallSites(t *testing.T) {
	t.Parallel()
	want := []string{
		"auth/identify.go",         // Identify, which names a caller for fair sharing and grants nothing
		"auth/middleware.go",       // Middleware, which checks the scope
		"auth/ws_ticket.go",        // ConsumeCallbackState, whose tokens name nobody
		"http/handlers/auth.go",    // Logout, which only revokes
		"http/handlers/ws_auth.go", // authenticateWS, which checks the scope
	}
	verify := regexp.MustCompile(`(?i)\b(i|iss|issuer)\.Verify\(`)
	var got []string
	for _, root := range []string{"..", "../../cmd"} {
		if err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return err
			}
			src, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			if verify.Match(src) {
				got = append(got, strings.TrimPrefix(filepath.ToSlash(p), "../"))
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("Issuer.Verify call sites: got %v, want %v", got, want)
	}
}
