package kusoCli

import (
	"strings"
	"testing"

	"kuso/pkg/kusoApi"
)

func TestEnvOverrideRequest(t *testing.T) {
	req, err := envOverrideRequest([]string{"sleep"}, []string{"replicaCount=1", "command=bin/web"}, true, nil, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if string(req.Set["replicaCount"]) != "1" || string(req.Set["command"]) != `"bin/web"` {
		t.Errorf("set = %s / %s", req.Set["replicaCount"], req.Set["command"])
	}
	if req.VarsUnset == nil || len(*req.VarsUnset) != 0 {
		t.Errorf("--unset-vars given empty must clear the list, got %v", req.VarsUnset)
	}
	if req.BuildArgs != nil {
		t.Error("build args sent without --build-arg")
	}
	if _, err := envOverrideRequest(nil, nil, false, nil, false, nil); err == nil {
		t.Error("an empty override must be refused")
	}
}

func TestEnvResetAllRequest_ResetsOnlyOwnSettings(t *testing.T) {
	req := envResetAllRequest(kusoApi.EnvOverrides{Fields: []kusoApi.EnvOverrideField{
		{Field: "scale", Origin: "this env"}, {Field: "port", Origin: "production"},
	}})
	if strings.Join(req.Reset, ",") != "scale" || req.VarsUnset == nil || req.BuildArgs == nil {
		t.Errorf("got %+v", req)
	}
}

func TestEnvOverridesLines(t *testing.T) {
	got := envOverridesLines(kusoApi.EnvOverrides{Service: "web", Env: "staging", Fields: []kusoApi.EnvOverrideField{
		{Field: "scale", Origin: "this env", Value: map[string]any{"replicaCount": 1, "autoscaling": nil}},
		{Field: "port", Origin: "production", Value: map[string]any{"port": 8080}},
	}, VarsUnset: []string{"STRIPE_LIVE_KEY"}})
	want := "web env staging\n  scale            this env  replicaCount=1\n  port             production\nservice variables it does not get: STRIPE_LIVE_KEY\n"
	if got != want {
		t.Errorf("got\n%q\nwant\n%q", got, want)
	}
}
