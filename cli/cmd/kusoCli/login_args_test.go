package kusoCli

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/spf13/viper"

	"kuso/pkg/kusoApi"
)

// The first error a new user sees told them to run
// `kuso login <instance-url>`, which login rejected as an unknown command.
func TestLoginAcceptsPositionalURL(t *testing.T) {
	if err := loginCmd.Args(loginCmd, []string{"https://kuso.example.com"}); err != nil {
		t.Fatalf("login must accept a positional instance URL: %v", err)
	}
	if !strings.Contains(kusoApi.ErrNotConfigured.Error(), "kuso login --api") {
		t.Errorf("not-configured hint should name a working login form: %v", kusoApi.ErrNotConfigured)
	}
	t.Cleanup(func() { loginAPIURL = "" })
	err := loginCmd.RunE(loginCmd, []string{"admin"})
	if err == nil || !strings.Contains(err.Error(), "not an instance URL") {
		t.Errorf("a non-URL positional must be refused, got %v", err)
	}
}

// doctor read KUSO_SERVER while every other command read KUSO_API_URL,
// so it vouched for a server the CLI wasn't using.
func TestResolveAPIURL_EnvPrecedence(t *testing.T) {
	orig := saved
	t.Cleanup(func() { saved = orig })
	saved = savedInstances{byName: map[string]Instance{"k": {ApiUrl: "https://saved.example.com"}}, selected: "k"}

	t.Setenv("KUSO_API_URL", "")
	t.Setenv("KUSO_URL", "")
	if got := resolveAPIURL(); got != "https://saved.example.com" {
		t.Errorf("saved instance: got %q", got)
	}
	t.Setenv("KUSO_URL", "https://mcp.example.com")
	if got := resolveAPIURL(); got != "https://mcp.example.com" {
		t.Errorf("KUSO_URL: got %q", got)
	}
	t.Setenv("KUSO_API_URL", "https://api.example.com")
	if got := resolveAPIURL(); got != "https://api.example.com" {
		t.Errorf("KUSO_API_URL must win: got %q", got)
	}
}

// A typo in the URL left every later command pointed at a host nobody
// ever logged in to.
func TestFailedLoginKeepsTheCurrentInstance(t *testing.T) {
	status, body := http.StatusUnauthorized, `{"error":"unauthorized"}`
	contentType := "application/json"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	t.Setenv("HOME", t.TempDir())
	origAPI, origSaved, origCreds := api, saved, credentialsConfig
	t.Cleanup(func() {
		api, saved, credentialsConfig = origAPI, origSaved, origCreds
		loginAPIURL, loginInstance, loginToken = "", "", ""
	})
	cfg := defaultConfigPath()
	reset := func() {
		api = new(kusoApi.KusoClient)
		api.Init("https://good.example", "")
		credentialsConfig = viper.New()
		saved = savedInstances{}
		saved.put("good", "https://good.example")
		if err := saveInstances(); err != nil {
			t.Fatal(err)
		}
		loginAPIURL, loginInstance, loginToken = srv.URL, "typo", "tok"
	}
	onDisk := func() string {
		b, err := os.ReadFile(cfg)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	reset()
	before := onDisk()
	if err := loginCmd.RunE(loginCmd, nil); err == nil {
		t.Fatal("a rejected token logged in")
	}
	if got := onDisk(); got != before {
		t.Errorf("a failed login changed the config:\n%s", got)
	}

	reset()
	status, body, contentType = http.StatusOK, "<!doctype html><html></html>", "text/html"
	if err := loginCmd.RunE(loginCmd, nil); err == nil {
		t.Error("a web page passed as a kuso instance")
	}
	if got := onDisk(); got != before {
		t.Errorf("a login to something else changed the config:\n%s", got)
	}

	reset()
	body, contentType = `{"username":"ana"}`, "application/json"
	if err := loginCmd.RunE(loginCmd, nil); err != nil {
		t.Fatal(err)
	}
	if got := onDisk(); !strings.Contains(got, "currentInstance: typo") {
		t.Errorf("a good login did not switch the instance:\n%s", got)
	}
}

// Each save writes its whole file back, so a login that started before
// another one finished dropped the other's instance and token.
func TestLoginKeepsWhatAnotherLoginSavedMeanwhile(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	t.Setenv("HOME", t.TempDir())
	origAPI, origSaved, origCreds := api, saved, credentialsConfig
	t.Cleanup(func() { api, saved, credentialsConfig = origAPI, origSaved, origCreds })
	api = new(kusoApi.KusoClient)
	api.Init(srv.URL, "")

	// This process started with nothing saved and is logging in to "a".
	loadInstances()
	loadCredentials()
	mine, myCreds := savedInstances{}, credentialsConfig
	if err := mine.put("a", srv.URL); err != nil {
		t.Fatal(err)
	}

	// Another process logs in to "b" and finishes first.
	loadInstances()
	loadCredentials()
	if err := saved.put("b", srv.URL); err != nil {
		t.Fatal(err)
	}
	if err := persistToken("tokB"); err != nil {
		t.Fatal(err)
	}

	saved, credentialsConfig = mine, myCreds
	if err := persistToken("tokA"); err != nil {
		t.Fatal(err)
	}

	loadInstances()
	loadCredentials()
	if got := saved.names(); len(got) != 2 || saved.selected != "a" {
		t.Errorf("instances on disk: %v, current %q; want a and b, current a", got, saved.selected)
	}
	if a, b := credentialsConfig.GetString("a"), credentialsConfig.GetString("b"); a != "tokA" || b != "tokB" {
		t.Errorf("tokens on disk: a=%q b=%q", a, b)
	}
}
