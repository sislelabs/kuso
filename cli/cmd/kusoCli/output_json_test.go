package kusoCli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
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

// Go's sql.Null* wrappers in an API answer reach -o json as plain values
// (AG-10: invite create printed {"String":…,"Valid":…}).
func TestGenericJSONUnwrapsSQLNulls(t *testing.T) {
	t.Cleanup(func() { _ = inviteCreateCmd.Flags().Set("output", "text") })
	scriptedServer(t, []scriptedResp{{200, `{"invite":{"id":"i1","groupId":{"String":"","Valid":false},` +
		`"expiresAt":{"Time":"2026-12-09T00:00:00Z","Valid":true},"maxUses":1},"url":"https://k/invite/x"}`}})
	out, err := jsonRun(t, "invite", "create", "-o", "json")
	if err != nil {
		t.Fatal(err)
	}
	inv, _ := out["result"].(map[string]any)["invite"].(map[string]any)
	if inv["expiresAt"] != "2026-12-09T00:00:00Z" || inv["groupId"] != nil || inv["id"] != "i1" {
		t.Errorf("invite = %v", inv)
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

// A followed run says how it ended, its exit code is the CLI's, and stderr
// holds nothing but the JSON error.
func TestRunFollowJSON(t *testing.T) {
	t.Cleanup(func() { _ = runCmd.Flags().Set("output", "text"); runFollow = false })
	phase := `{"metadata":{"name":"r1","annotations":{"kuso.sislelabs.com/run-phase":"failed","kuso.sislelabs.com/run-message":"the command exited with code 3","kuso.sislelabs.com/run-exit-code":"3"}}}`
	scriptedServer(t, []scriptedResp{
		{201, `{"metadata":{"name":"r1","annotations":{"kuso.sislelabs.com/run-phase":"pending"}}}`},
		{200, phase}, {200, `{"lines":[]}`},
	})
	var runErr error
	stderr, _ := grab(&os.Stderr, func() error { _, runErr = jsonRun(t, "run", "p", "web", "-f", "-o", "json", "--", "x"); return nil })
	if stderr != "" {
		t.Errorf("stderr = %q", stderr)
	}
	if exitCodeOf(runErr) != 3 {
		t.Errorf("exit code %d, want 3", exitCodeOf(runErr))
	}
	var b strings.Builder
	writeJSONError(&b, "kuso run", runErr)
	var got struct {
		ExitCode int       `json:"exitCode"`
		Notes    string    `json:"notes"`
		Result   runResult `json:"result"`
	}
	if err := json.Unmarshal([]byte(b.String()), &got); err != nil {
		t.Fatal(err)
	}
	if got.ExitCode != 3 || got.Result.Phase != "failed" || got.Result.ExitCode == nil || *got.Result.ExitCode != 3 || got.Result.Environment != "production" || !strings.Contains(got.Notes, "production") {
		t.Errorf("got %s", b.String())
	}
}

// AG-2: the ingress's HTML 502 during a server roll carries no code of its
// own; the JSON error still needs one an agent can retry on.
func TestIngressGatewayErrorHasACode(t *testing.T) {
	scriptedServer(t, []scriptedResp{{502, "<html><body>502 Bad Gateway</body></html>"}})
	_, err := runRoot(t, "run", "cancel", "p", "r1")
	var b strings.Builder
	writeJSONError(&b, "x", err)
	var got commandError
	if json.Unmarshal([]byte(b.String()), &got) != nil || got.Code != "unavailable" || got.Status != 502 {
		t.Errorf("got %s", b.String())
	}
}

func TestStatusWithoutProjectIsUsage(t *testing.T) {
	t.Chdir(t.TempDir())
	scriptedServer(t, []scriptedResp{{200, `{}`}})
	_, err := runRoot(t, "status")
	if err == nil || exitCodeOf(classifyUsage(err)) != 2 {
		t.Fatalf("want a usage error (exit 2), got %v", err)
	}
}

func TestNetworkErrorHasACode(t *testing.T) {
	scriptedServer(t, []scriptedResp{{0, ""}})
	_, err := jsonRun(t, "run", "cancel", "p", "r1", "-o", "json")
	var b strings.Builder
	writeJSONError(&b, "x", err)
	// Compact off a terminal, like stdout: one line per error.
	if !strings.Contains(b.String(), `"code":"network_error"`) || strings.Count(b.String(), "\n") != 1 {
		t.Errorf("got %s", b.String())
	}
}

// Every command whose second argument is a service and whose flags include
// --wait waits for that service.
func TestRolloutWaitFlags(t *testing.T) {
	for _, p := range []string{"env set", "env unset", "env share", "env unshare", "secret set", "secret unset",
		"service set", "project service set", "service restart", "service apply-changes", "build rollback", "revision undo",
		"project addon subscribe", "project addon unsubscribe", "apply"} {
		c, _, err := rootCmd.Find(strings.Fields(p))
		if err != nil || c.Flags().Lookup("wait") == nil {
			t.Errorf("kuso %s has no --wait", p)
		}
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

// About 80 commands compared -o only with "json", so `-o yaml` printed the
// text form and exited 0. Every -o in the tree is either a format flag whose
// help names its formats, or one of the file flags listed here.
func TestEveryOutputFlagRefusesAnUnknownFormat(t *testing.T) {
	enforceArgContracts(rootCmd)
	fileFlags := map[string]bool{"kuso env pull": true, "kuso backup": true, "kuso addon-backup download": true}
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		for _, sub := range c.Commands() {
			walk(sub)
		}
		f := c.Flags().Lookup("output")
		if f == nil {
			f = c.InheritedFlags().Lookup("output")
		}
		if !c.Runnable() || c.Annotations[groupOnly] != "" || f == nil {
			return
		}
		if outputFormats(f) == nil {
			if !f.Hidden && !fileFlags[c.CommandPath()] {
				t.Errorf("%s: -o help %q names no formats, so any value is accepted", c.CommandPath(), f.Usage)
			}
			return
		}
		if !slices.Contains(outputFormats(f), f.DefValue) {
			t.Errorf("%s: -o defaults to %q, which its help does not name", c.CommandPath(), f.DefValue)
		}
		if c.PreRunE == nil {
			t.Errorf("%s: no check on -o", c.CommandPath())
			return
		}
		old, changed := f.Value.String(), f.Changed
		for _, bad := range []string{"yaml", "JSON"} {
			_ = f.Value.Set(bad)
			f.Changed = true
			if err := c.PreRunE(c, nil); err == nil || !(strings.Contains(err.Error(), "unsupported output format") || strings.Contains(err.Error(), "only prints JSON")) {
				t.Errorf("%s -o %s: accepted (%v)", c.CommandPath(), bad, err)
			}
		}
		_ = f.Value.Set(old)
		f.Changed = changed
	}
	walk(rootCmd)
}
