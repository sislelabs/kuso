package kusoCli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func jsonRun(t *testing.T, args ...string) (map[string]any, error) {
	t.Helper()
	var runErr error
	text, _ := grabStdout(func() error { _, runErr = runRoot(t, args...); return nil })
	var out map[string]any
	if runErr == nil {
		if err := json.Unmarshal([]byte(text), &out); err != nil {
			t.Fatalf("kuso %s printed no JSON object: %v\n%s", strings.Join(args, " "), err, text)
		}
	}
	return out, runErr
}

func TestGenericJSONOutput(t *testing.T) {
	t.Cleanup(func() { outputFormat = "table" })
	scriptedServer(t, []scriptedResp{{201, `{"metadata":{"name":"shop-web-abc","managedFields":[1]},"spec":{"env":[{"name":"K","value":"hunter2"}],"repoToken":"ghp_x","tokenName":"kept"}}`}})
	out, err := jsonRun(t, "run", "cancel", "shop", "r1", "-o", "json")
	if err != nil || out["ok"] != true || out["command"] != "kuso run cancel" || !strings.Contains(out["message"].(string), "cancelled") {
		t.Fatalf("got %v, %v", out, err)
	}
	b, _ := json.Marshal(out["result"])
	if !strings.Contains(string(b), "shop-web-abc") || strings.Contains(string(b), "hunter2") || strings.Contains(string(b), "ghp_x") || !strings.Contains(string(b), "kept") || strings.Contains(string(b), "managedFields") {
		t.Errorf("result = %s", b)
	}

	// A command whose group already registers -o.
	scriptedServer(t, []scriptedResp{{200, `{"stored":"secret"}`}})
	if out, err := jsonRun(t, "env", "set", "p", "s", "K=V", "-o", "json"); err != nil || out["ok"] != true {
		t.Errorf("env set: %v, %v", out, err)
	}
}

func TestGenericJSONKeepsTheOneTimeToken(t *testing.T) {
	t.Cleanup(func() { _ = tokenCreateCmd.Flags().Set("output", "text") })
	scriptedServer(t, []scriptedResp{{201, `{"id":"t1","token":"kuso_abc","name":"ci"}`}})
	out, err := jsonRun(t, "token", "create", "--name", "ci", "-o", "json")
	if err != nil {
		t.Fatal(err)
	}
	if r, _ := out["result"].(map[string]any); r["token"] != "kuso_abc" {
		t.Errorf("result = %v", out["result"])
	}
}

func TestJSONErrors(t *testing.T) {
	scriptedServer(t, []scriptedResp{{409, `{"error":"addon p/db already exists","code":"conflict","requestId":"r9"}`}})
	_, err := jsonRun(t, "run", "cancel", "p", "r1", "-o", "json")
	if err == nil {
		t.Fatal("want an error")
	}
	var b bytes.Buffer
	writeJSONError(&b, "kuso run cancel", err)
	var got commandError
	if json.Unmarshal(b.Bytes(), &got) != nil || got.OK || got.Code != "conflict" || got.Status != 409 || got.RequestID != "r9" || !strings.Contains(got.Error, "already exists") {
		t.Errorf("got %s", b.String())
	}
	// Plain-text mode is unchanged: same one-line message.
	if want := "addon p/db already exists (409) (request id: r9)"; !strings.Contains(err.Error(), want) {
		t.Errorf("err = %q, want %q", err, want)
	}
	if !errors.As(fmt.Errorf("x: %w", err), new(*apiError)) {
		t.Error("the API error must stay reachable")
	}
}

func TestWantsJSON(t *testing.T) {
	for args, want := range map[string]bool{
		"status -o json": true, "status -ojson": true, "x --output=json": true, "x --output json": true,
		"run p s -- cmd -o json": false, "status": false, "x -o table": false,
	} {
		if got := wantsJSON(nil, strings.Fields(args)); got != want {
			t.Errorf("%q: %v", args, got)
		}
	}
}

// Every command an agent may script has -o json; the exceptions stream,
// open a session, or write a file or raw bytes.
func TestEveryCommandHasJSONOutput(t *testing.T) {
	enforceArgContracts(rootCmd)
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		for _, s := range c.Commands() {
			walk(s)
		}
		p := c.CommandPath()
		if !c.Runnable() || c.Annotations[groupOnly] != "" ||
			noGenericOutput[p] || strings.HasPrefix(p, "kuso completion") || strings.HasPrefix(p, "kuso help") {
			return
		}
		if c.Flags().Lookup("output") == nil && c.InheritedFlags().Lookup("output") == nil {
			t.Errorf("%s has no -o json", p)
		}
	}
	walk(rootCmd)
}
