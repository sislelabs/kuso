package kusoCli

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"kuso/pkg/kusoApi"
)

func envsJSON(t *testing.T, statuses ...string) string {
	t.Helper()
	var envs []string
	for _, s := range statuses {
		envs = append(envs, `{"metadata":{"name":"p-web-production","labels":{"kuso.sislelabs.com/env":"production"}},"spec":{"service":"p-web","kind":"production"},"status":`+s+`}`)
	}
	return "[" + strings.Join(envs, ",") + "]"
}

// A deploy that another one replaced is not the one being served.
func TestWaitRollout_ComparesTheImage(t *testing.T) {
	env := func(image, pending string) string {
		return `[{"metadata":{"labels":{"kuso.sislelabs.com/env":"production"}},"spec":{"service":"p-web","kind":"production","image":` + image + pending + `},"status":{"state":"running"}}]`
	}
	const v1, v2 = `{"repository":"r","tag":"v1"}`, `{"repository":"r","tag":"v2","digest":"sha256:2"}`
	for name, c := range map[string]struct {
		polls []string
		ok    bool
	}{
		"its own":              {[]string{env(v2, "")}, true},
		"stale first read":     {[]string{env(v1, ""), env(v2, "")}, true},
		"still behind a hook":  {[]string{strings.Replace(env(v1, `,"pendingImage":`+v2), `"running"`, `"running","rolloutPending":"applying"`, 1), env(v2, "")}, true},
		"replaced":             {[]string{env(v1, "")}, false},
		"same tag, other push": {[]string{env(`{"repository":"r","tag":"v2","digest":"sha256:9"}`, "")}, false},
	} {
		t.Run(name, func(t *testing.T) {
			fakeClock(t)
			rolloutWant = &kusoApi.DeployImageResult{Image: "r:v2", Digest: "sha256:2"}
			t.Cleanup(func() { rolloutWant = nil })
			var script []scriptedResp
			for _, p := range c.polls {
				script = append(script, scriptedResp{200, p})
			}
			scriptedServer(t, script)
			var err error
			captureStdout(t, func() { err = waitRollout("p", []string{"web"}, []string{"production"}, 5*time.Minute) })
			var re *rolloutError
			if c.ok && err != nil || !c.ok && (!errors.As(err, &re) || re.state != "superseded") {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func TestWaitRollout(t *testing.T) {
	ok := `{"state":"running"}`
	failing := `{"state":"rollout_failing","stateDetail":"the new version keeps crashing on start (exit code 1); the previous version is still serving","rollout":{"kind":"crash","previousServing":true}}`
	for name, c := range map[string]struct {
		polls []string
		state string // "" = serving
		in    string
	}{
		"serving":                     {[]string{ok}, "", ""},
		"not applied yet":             {[]string{`{"state":"running","rolloutPending":"applying"}`, `{"state":"deploying","rolloutPending":"starting"}`, ok}, "", ""},
		"old failure before applying": {[]string{strings.Replace(failing, `{"state"`, `{"rolloutPending":"applying","state"`, 1), ok}, "", ""},
		"crash":                       {[]string{`{"state":"running","rolloutPending":"applying"}`, failing}, "rollout_failing", "exit code 1"},
		"first health checks fail":    {[]string{`{"state":"rollout_failing","rollout":{"kind":"healthcheck"}}`, `{"state":"rollout_failing","rollout":{"kind":"healthcheck"}}`, ok}, "", ""},
		"bad image":                   {[]string{`{"state":"stuck","stateDetail":"the image tag v9 wasn't found"}`}, "stuck", "wasn't found"},
		"never ready":                 {[]string{`{"state":"deploying","rolloutPending":"starting"}`}, "timeout", "not serving after"},
		"never applied":               {[]string{`{"state":"running","rolloutPending":"applying"}`}, "timeout", "kuso health"},
		"new service never rendered":  {[]string{`{"state":"running","rolloutPending":"applying"}`, `{"state":"unknown"}`}, "timeout", "kuso health"},
		"stopped":                     {[]string{`{"state":"stopped","stateDetail":"stopped via kuso stop"}`}, "stopped", "service start"},
		"volume backup":               {[]string{`{"state":"stopped","stateDetail":"stopped while a volume backup runs; kuso starts it again afterwards"}`, ok}, "", ""},
		"asleep":                      {[]string{`{"state":"sleeping"}`}, "", ""},
		"render error":                {[]string{`{"state":"running","applyError":"template: boom"}`}, "apply_failed", "boom"},
		"after a failed release hook": {[]string{`{"state":"release_failed","stateDetail":"last green build still serving","rolloutPending":"starting"}`, `{"state":"release_failed","stateDetail":"last green build still serving"}`}, "", ""},
		"image held by its hook":      {[]string{`{"state":"release_failed","stateDetail":"migrate failed; the previous image keeps serving"}`}, "release_failed", "migrate failed"},
		"running, pods not replaced":  {[]string{`{"state":"running","rolloutPending":"starting"}`, ok}, "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			fakeClock(t)
			var script []scriptedResp
			for _, p := range c.polls {
				script = append(script, scriptedResp{200, envsJSON(t, p)})
			}
			scriptedServer(t, script)
			var err error
			captureStdout(t, func() { err = waitRollout("p", []string{"web"}, []string{"production"}, 5*time.Minute) })
			if c.state == "" {
				if err != nil {
					t.Fatalf("err = %v, want serving", err)
				}
				return
			}
			var re *rolloutError
			if !errors.As(err, &re) || re.state != c.state || !strings.Contains(re.msg, c.in) {
				t.Fatalf("err = %v, want state %s with %q", err, c.state, c.in)
			}
			var b strings.Builder
			writeJSONError(&b, "kuso rollout wait", err)
			var got commandError
			if json.Unmarshal([]byte(b.String()), &got) != nil || got.Code != c.state {
				t.Errorf("json error = %s", b.String())
			}
		})
	}
}

// A sleeping env settles the wait, but nothing has run the change, so the
// wait must not say it is serving (a bad tag passed as "serving").
func TestWaitRolloutAsleepIsNotVerified(t *testing.T) {
	fakeClock(t)
	scriptedServer(t, []scriptedResp{{200, envsJSON(t, `{"state":"sleeping"}`)}})
	captureStdout(t, func() {
		if err := waitRollout("p", []string{"web"}, []string{"production"}, time.Minute); err != nil {
			t.Fatal(err)
		}
	})
	got := rolloutDone("p", "p/web (production) is serving the change")
	if strings.Contains(got, "serving") || !strings.Contains(got, "not verified: asleep") || !strings.Contains(got, "wake p web --env production") {
		t.Errorf("got %q", got)
	}
	scriptedServer(t, []scriptedResp{{200, envsJSON(t, `{"state":"running"}`)}, {200, envsJSON(t, `{"state":"running"}`)}})
	captureStdout(t, func() { _ = waitRollout("p", []string{"web"}, []string{"production"}, time.Minute) })
	if got := rolloutDone("p", "served"); got != "served" {
		t.Errorf("got %q", got)
	}
}

// r9i L3: root help says --env works on any command; bare rollout is
// rollout wait and takes its flags.
func TestBareRolloutTakesWaitFlags(t *testing.T) {
	cmd, rest, err := rootCmd.Find([]string{"rollout", "shop", "web", "--env", "staging"})
	if err != nil || cmd.Name() != "rollout" || cmd.RunE == nil {
		t.Fatalf("find = %v %v", cmd, err)
	}
	defer resetCmdFlags(cmd)
	if err := cmd.ParseFlags(rest); err != nil {
		t.Fatalf("rollout shop web --env staging: %v", err)
	}
	if got := cmd.Flags().Lookup("env").Value.String(); got != "staging" {
		t.Fatalf("--env = %q", got)
	}
	if err := cmd.Args(cmd, cmd.Flags().Args()); err != nil {
		t.Fatalf("args: %v", err)
	}
}

func TestWaitRolloutUnknownEnv(t *testing.T) {
	fakeClock(t)
	scriptedServer(t, []scriptedResp{{200, envsJSON(t, `{"state":"running"}`)}})
	var ae *apiError
	if err := waitRollout("p", []string{"web"}, []string{"nope"}, time.Minute); !errors.As(err, &ae) || ae.status != 404 {
		t.Fatalf("err = %v, want a 404", err)
	}
}

func TestWaitBuildServing(t *testing.T) {
	builds := func(b string) scriptedResp { return scriptedResp{200, `[{"id":"b1","status":"succeeded"` + b + `}]`} }
	t.Run("crashing pods fail the wait", func(t *testing.T) {
		fakeClock(t)
		scriptedServer(t, []scriptedResp{builds(`,"liveEnvs":["production"]`),
			{200, envsJSON(t, `{"state":"rollout_failing","stateDetail":"crash"}`)}})
		var err error
		captureStdout(t, func() { err = waitBuildServing("p", "web", "b1", "", time.Minute) })
		var re *rolloutError
		if !errors.As(err, &re) || re.state != "rollout_failing" {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("a branch no env deploys", func(t *testing.T) {
		fakeClock(t)
		scriptedServer(t, []scriptedResp{builds(`,"notPromotedReason":"no environment deploys branch \"x\""`)})
		out := captureStdout(t, func() {
			if err := waitBuildServing("p", "web", "b1", "", time.Minute); err != nil {
				t.Fatal(err)
			}
		})
		if !strings.Contains(out, "not deployed") {
			t.Errorf("out = %q", out)
		}
	})
	t.Run("replaced by a newer promotion", func(t *testing.T) {
		fakeClock(t)
		scriptedServer(t, []scriptedResp{builds("")})
		if err := waitBuildServing("p", "web", "b1", "", time.Minute); err == nil {
			t.Fatal("want an error")
		}
	})
}

func TestLiveText(t *testing.T) {
	for want, b := range map[string]buildRow{
		"production":               {LiveEnvs: []string{"production"}},
		"production (not serving)": {LiveEnvs: []string{"production"}, ServingEnvs: []string{}},
		"production,staging":       {LiveEnvs: []string{"staging"}, ServingEnvs: []string{"production", "staging"}},
		"":                         {ServingEnvs: []string{}},
	} {
		if got := liveText(b); got != want {
			t.Errorf("liveText(%+v) = %q, want %q", b, got, want)
		}
	}
}
