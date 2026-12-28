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

// e2e-1: the refusal names the copies; the agent has to ask before it sends
// the flag. Another conflict must not suggest it.
func TestDeleteServiceWithCopies(t *testing.T) {
	msg := `{"error":"web also runs in environments staging, qa; their databases go too","code":"conflict"}`
	sess, _ := fullSession(t, false, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("withEnvironments") == "true" {
			_, _ = io.WriteString(w, `{"inBin":true,"message":"service web is in the recycle bin until tomorrow"}`)
			return
		}
		w.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(w, msg)
	})
	args := map[string]any{"project": "shop", "service": "web", "action": "delete", "confirmName": "web", "confirm": true}
	if text, isErr, _ := callText(t, sess, "manage_service", args); !isErr || !strings.Contains(text, "staging, qa") || !strings.Contains(text, "withEnvironments=true") {
		t.Errorf("409: error=%v %s", isErr, text)
	}
	args["withEnvironments"] = true
	if text, isErr, _ := callText(t, sess, "manage_service", args); isErr || !strings.Contains(text, "recycle bin until tomorrow") {
		t.Errorf("with the flag: error=%v %s", isErr, text)
	}
	delete(args, "withEnvironments")
	msg = `{"error":"a rename of web is running","code":"conflict"}`
	if text, isErr, _ := callText(t, sess, "manage_service", args); !isErr || strings.Contains(text, "withEnvironments") {
		t.Errorf("other 409: error=%v %s", isErr, text)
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
			"sleep", "snapshotBeforeDeploy", "spreadPolicy", "subscribedAddons", "tcpLiveness", "tlsEnabled", "ttl", "volumes", "workloadLabels",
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
