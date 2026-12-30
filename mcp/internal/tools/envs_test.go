package tools

import (
	"io"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// web in staging is the env group's copy web-staging; qa is web's own.
const copyEnvs = `[
 {"metadata":{"name":"shop-web-production"},"spec":{"service":"shop-web","kind":"production"}},
 {"metadata":{"name":"shop-web-qa"},"spec":{"service":"shop-web","kind":"custom","additionalHosts":["qa.example.com"]}},
 {"metadata":{"name":"shop-web-staging-production","labels":{"kuso.sislelabs.com/env":"staging"},"annotations":{"kuso.sislelabs.com/env-group-source-service":"shop-web"}},
  "spec":{"service":"shop-web-staging","kind":"production","wildcardDomains":[{"host":"*.staging.example.com"}]}}]`

func serveEnvs(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodDelete:
		w.WriteHeader(http.StatusNoContent)
	case strings.HasSuffix(r.URL.Path, "/envs"):
		_, _ = io.WriteString(w, copyEnvs)
	case strings.HasSuffix(r.URL.Path, "/builds/latest"):
		_, _ = io.WriteString(w, `{}`)
	default:
		_, _ = io.WriteString(w, `[]`)
	}
}

// The server answers the removal of a host an environment doesn't have with
// success, so the tool said "removed" for a typo (clients-9).
func TestRemoveDomainNeedsTheDomain(t *testing.T) {
	sess, reqs := fullSession(t, false, serveEnvs)
	for _, c := range []struct {
		env, host string
		ok        bool
	}{
		{"qa", "QA.example.com", true},
		{"staging", "*.staging.example.com", true},
		{"qa", "typo.example.com", false},
		{"staging", "qa.example.com", false},
		{"nope", "qa.example.com", false},
	} {
		n := len(reqs())
		text, isErr, err := callText(t, sess, "manage_domain", map[string]any{
			"project": "shop", "service": "web", "action": "remove", "env": c.env, "host": c.host, "confirmName": c.host, "confirm": true})
		if err != nil {
			t.Fatal(err)
		}
		deleted := slices.ContainsFunc(reqs()[n:], func(r recordedReq) bool { return r.Method == http.MethodDelete })
		if isErr == c.ok || deleted != c.ok {
			t.Errorf("%s in %s: error=%v deleted=%v: %s", c.host, c.env, isErr, deleted, text)
		}
	}
}

func TestBuildStatusOfAnUnknownEnv(t *testing.T) {
	sess, _ := fullSession(t, true, serveEnvs)
	args := map[string]any{"project": "shop", "service": "web", "env": "nosuch"}
	if text, isErr, _ := callText(t, sess, "build_status", args); !isErr || !strings.Contains(text, "it has production, qa, staging") {
		t.Errorf("unknown env: error=%v %s", isErr, text)
	}
	args["env"] = "qa"
	if text, isErr, _ := callText(t, sess, "build_status", args); isErr || !strings.Contains(text, "no builds yet") {
		t.Errorf("env without builds: error=%v %s", isErr, text)
	}
}

const copyServices = `[{"metadata":{"name":"shop-web"}},{"metadata":{"name":"shop-api"}},
 {"metadata":{"name":"shop-web-staging","labels":{"kuso.sislelabs.com/env":"staging"},"annotations":{"kuso.sislelabs.com/env-group-source-service":"shop-web"}}}]`

func deletes(reqs []recordedReq) []string {
	var out []string
	for _, r := range reqs {
		if r.Method == http.MethodDelete {
			out = append(out, r.Path)
		}
	}
	return out
}

// An older server deletes the copies along without a word, so both ways to
// delete a service look for them first.
func TestDeleteServiceWithCopies(t *testing.T) {
	list, status, answer := copyServices, http.StatusOK, ""
	sess, reqs := fullSession(t, false, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/openapi.json":
			_, _ = io.WriteString(w, `{"paths":{"/api/projects/{project}/services/{service}":{"delete":{"summary":"Delete a service","x-kuso-scoped-token":"admin"}}}}`)
		case r.Method == http.MethodDelete:
			w.WriteHeader(status)
			_, _ = io.WriteString(w, answer)
		case list == "":
			w.WriteHeader(http.StatusInternalServerError)
		default:
			_, _ = io.WriteString(w, list)
		}
	})
	del := func(service string, with bool) map[string]any {
		return map[string]any{"project": "shop", "service": service, "action": "delete", "confirmName": service, "confirm": true, "withEnvironments": with}
	}
	raw := map[string]any{"method": "DELETE", "path": "/api/projects/shop/services/web", "confirm": true}
	for _, c := range []struct {
		name, tool   string
		args         map[string]any
		list         string
		status       int
		answer, want string
		sent         bool
	}{
		{"copies", "manage_service", del("web", false), copyServices, 204, "", "staging", false},
		{"copies, call_api", "call_api", raw, copyServices, 204, "", "staging", false},
		{"list fails", "manage_service", del("web", false), "", 204, "", "nothing was deleted", false},
		{"no copies", "manage_service", del("api", false), copyServices, 204, "", "deleted", true},
		{"the copy itself", "manage_service", del("web-staging", false), copyServices, 204, "", "deleted", true},
		{"with the flag", "manage_service", del("web", true), copyServices, 200, `{"inBin":true,"message":"service web is in the recycle bin until tomorrow"}`, "recycle bin until tomorrow", true},
		{"copy made meanwhile", "manage_service", del("api", false), copyServices, 409, `{"error":"deleting api also deletes it from the qa environment","code":"has_environments"}`, "withEnvironments=true", true},
	} {
		list, status, answer = c.list, c.status, c.answer
		n := len(reqs())
		text, isErr, err := callText(t, sess, c.tool, c.args)
		if err != nil {
			t.Fatal(err)
		}
		sent := deletes(reqs()[n:])
		if (len(sent) > 0) != c.sent || !strings.Contains(text, c.want) || isErr != (!c.sent || c.status >= 300) {
			t.Errorf("%s: sent %v, error=%v: %s", c.name, sent, isErr, text)
		}
	}
	list, status, answer = copyServices, http.StatusConflict, `{"error":"a rename of api is running in another environment","code":"conflict"}`
	if text, isErr, _ := callText(t, sess, "manage_service", del("api", false)); !isErr || strings.Contains(text, "withEnvironments") {
		t.Errorf("other 409: error=%v %s", isErr, text)
	}
}

// Without service the delete takes the environment from every service: it
// says what goes first, and a wrong service never leads there.
func TestDeleteWholeEnvironment(t *testing.T) {
	sess, reqs := fullSession(t, false, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/envs/"):
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":"environment not found","code":"not_found"}`)
		case strings.HasSuffix(r.URL.Path, "/services"):
			_, _ = io.WriteString(w, copyServices)
		case r.Method == http.MethodGet:
			_, _ = io.WriteString(w, `{"name":"staging","services":["web","api"],"addons":["db"]}`)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	})
	args := map[string]any{"project": "shop", "name": "staging", "action": "delete", "confirmName": "staging", "confirm": true}
	text, isErr, _ := callText(t, sess, "manage_environment", args)
	if !isErr || !strings.Contains(text, "web, api") || !strings.Contains(text, ": db") || !strings.Contains(text, "wholeProject=true") || len(deletes(reqs())) > 0 {
		t.Errorf("without wholeProject: error=%v, sent %v: %s", isErr, deletes(reqs()), text)
	}
	args["service"] = "web"
	text, isErr, _ = callText(t, sess, "manage_environment", args)
	if !isErr || !strings.Contains(text, "delete the service web-staging") || strings.Contains(text, "without service") || strings.Contains(text, "wholeProject") {
		t.Errorf("group environment by service: error=%v %s", isErr, text)
	}
	args["wholeProject"] = true
	n := len(reqs())
	if text, isErr, _ := callText(t, sess, "manage_environment", args); !isErr || len(reqs()) != n {
		t.Errorf("service and wholeProject: error=%v %s", isErr, text)
	}
}

// set refuses a name the server would drop and answer with success, and one
// it would take for a list that has its own tool.
func TestSettingNamesAreTheServersOwn(t *testing.T) {
	src, err := os.ReadFile("../../../server-go/internal/projects/services_ops.go")
	if err != nil {
		t.Fatal(err)
	}
	body := regexp.MustCompile(`(?ms)^type PatchServiceRequest struct \{\n(.*?)^\}`).FindSubmatch(src)
	if body == nil {
		t.Fatal("no PatchServiceRequest")
	}
	var names []string
	for _, m := range regexp.MustCompile("(?m)^\t\\w+ .*`json:\"([^\",]+)").FindAllSubmatch(body[1], -1) {
		if settingTools[string(m[1])] == "" {
			names = append(names, string(m[1]))
		}
	}
	slices.Sort(names)
	if !slices.Equal(names, settingNames) {
		t.Errorf("settingNames differs from PatchServiceRequest:\n got %v\nwant %v", settingNames, names)
	}
}

// A delete goes through the raw client, which has to ask for the change
// request like every other write.
func TestProposeADelete(t *testing.T) {
	var query string
	sess, _ := fullSession(t, false, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			_, _ = io.WriteString(w, `[]`)
			return
		}
		query = r.URL.RawQuery
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, `{"changeRequest":{"id":"cr1"},"message":"asked an admin"}`)
	})
	text, isErr, err := callText(t, sess, "change_requests", map[string]any{"action": "propose", "project": "shop", "tool": "manage_service", "reason": "unused",
		"arguments": map[string]any{"project": "shop", "service": "web", "action": "delete", "confirmName": "web", "confirm": true}})
	if err != nil || isErr || !strings.Contains(query, "propose=1") || !strings.Contains(text, "asked an admin") {
		t.Errorf("error=%v %v, query %q: %s", isErr, err, query, text)
	}
}

func TestApplyStartsFirstBuilds(t *testing.T) {
	var query, answer string
	sess, _ := fullSession(t, false, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("dryRun") == "1" {
			_, _ = io.WriteString(w, `{}`)
			return
		}
		query = r.URL.RawQuery
		_, _ = io.WriteString(w, answer)
	})
	for _, c := range []struct {
		noBuild       bool
		answer, query string
		want          []string
	}{
		{false, `{"plan":{"servicesToCreate":["api","web"]},"firstBuilds":{"api":{"triggered":true},"web":{"triggered":false,"error":"no such branch"}}}`, "firstBuild=1",
			[]string{"api: first build started", "call wait", "web: its first build did NOT start: no such branch"}},
		{false, `{"plan":{"servicesToCreate":["web"]}}`, "firstBuild=1", []string{"No first build was started for web", "call build"}},
		{true, `{"plan":{"servicesToCreate":["web"]}}`, "", []string{"(noBuild)"}},
	} {
		answer = c.answer
		text, isErr, err := callText(t, sess, "apply", map[string]any{"project": "shop", "yaml": "project: shop\n", "noBuild": c.noBuild})
		if err != nil || isErr || query != c.query {
			t.Errorf("error=%v %v, query %q: %s", isErr, err, query, text)
		}
		for _, w := range c.want {
			if !strings.Contains(text, w) {
				t.Errorf("no %q in:\n%s", w, text)
			}
		}
	}
}

// Every spec field of the server's CRs is in describe_project's projection
// or named here with why it isn't.
func TestDescribeProjectShowsEverySetting(t *testing.T) {
	left := map[string][]string{
		// get_env shows variables; github is the installation id, runtime
		// buildpacks isn't supported.
		"Service": {"envVars", "github"},
		// Copied from the service, or written by the server.
		"Environment": {
			"activatorBypass", "autoSleep", "autoscaling", "basicAuthMarker", "clusterIssuer", "command", "disableServiceLinks", "domainRoutes",
			"envFromSecrets", "envOverrides", "envScope", "envVars", "ephemeralStorageLimit", "files", "healthcheck", "ingressClassName",
			"minReadySeconds", "pendingImage", "placement", "platformApiEgress", "port", "privateEgress", "publicEnv", "release", "replicaCount",
			"requestLimits", "resources", "revisionHistoryLimit", "runtime", "secretsRev", "securityContext", "serviceConfig", "sharedEnvKeys",
			"sleep", "snapshotBeforeDeploy", "spreadPolicy", "stopGraceSeconds", "subscribedAddons", "tcpLiveness", "tlsEnabled", "ttl", "volumes", "waitScript", "workloadLabels",
		},
		"Addon": {"appRole", "envScope", "imagePin", "passwordSecret", "podHardening", "projectNetworkPolicy", "resources", "restoreFrom", "singleNode"},
		// Admin settings and plumbing.
		"Project": {"environments", "networkPolicy", "quota"},
	}
	fields := func(path, typ string) []string {
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		body := regexp.MustCompile(`(?ms)^type ` + typ + ` struct \{\n(.*?)^\}`).FindSubmatch(src)
		if body == nil {
			t.Fatalf("%s: no type %s", path, typ)
		}
		var out []string
		for _, m := range regexp.MustCompile("(?m)^\t(?:\\w+ .*|\\} )`json:\"([^\",]+)").FindAllSubmatch(body[1], -1) {
			out = append(out, string(m[1]))
		}
		return out
	}
	for kind, skip := range left {
		shown := fields("../types/v2.go", kind+"Spec")
		for _, f := range fields("../../../server-go/internal/kube/types.go", "Kuso"+kind+"Spec") {
			if slices.Contains(shown, f) == slices.Contains(skip, f) {
				t.Errorf("%s field %s: shown=%v, listed as left out=%v", kind, f, slices.Contains(shown, f), slices.Contains(skip, f))
			}
		}
	}
}

// An addon or one service's environment that went to the recycle bin was
// reported as "deleted with its data" and "deleted".
func TestDeleteSaysWhatTheServerDidWithIt(t *testing.T) {
	answer := ""
	sess, _ := fullSession(t, false, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete && answer == "" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		_, _ = io.WriteString(w, answer)
	})
	addon := map[string]any{"project": "shop", "action": "delete", "name": "db", "confirmName": "db", "confirm": true, "purgeData": true}
	env := map[string]any{"project": "shop", "action": "delete", "name": "qa", "service": "web", "confirmName": "qa", "confirm": true}
	for _, c := range []struct {
		tool         string
		args         map[string]any
		answer, want string
	}{
		{"manage_addon", addon, `{"inBin":true,"message":"addon db is in the recycle bin until tomorrow"}`, "recycle bin until tomorrow"},
		{"manage_addon", addon, "", "deleted with its data"},
		{"manage_environment", env, `{"inBin":true,"message":"environment shop-web-qa is in the recycle bin until tomorrow"}`, "recycle bin until tomorrow"},
		{"manage_environment", env, "", "environment shop-web-qa deleted"},
	} {
		answer = c.answer
		text, isErr, err := callText(t, sess, c.tool, c.args)
		if err != nil {
			t.Fatal(err)
		}
		if isErr || !strings.Contains(text, c.want) || (c.answer != "" && strings.Contains(text, "deleted")) {
			t.Errorf("%s, server said %q: error=%v %s", c.tool, c.answer, isErr, text)
		}
	}
}
