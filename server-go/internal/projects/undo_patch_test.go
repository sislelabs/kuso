package projects

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	"kuso/server/internal/kube"
)

func fillPatch(v reflect.Value) {
	for i := 0; i < v.NumField(); i++ {
		v.Field(i).Set(reflect.New(v.Field(i).Type().Elem()))
	}
}

// A field added to PatchServiceRequest has to be undoable too.
func TestInversePatchCoversEveryField(t *testing.T) {
	var req PatchServiceRequest
	fillPatch(reflect.ValueOf(&req).Elem())
	inv, ok := inversePatch(req, kube.KusoServiceSpec{})
	if !ok {
		t.Fatal("not undoable")
	}
	v := reflect.ValueOf(inv)
	for i := 0; i < v.NumField(); i++ {
		if v.Field(i).IsNil() {
			t.Errorf("inversePatch drops %s", v.Type().Field(i).Name)
		}
	}
	if _, ok := inversePatch(PatchServiceRequest{BuildArgs: &map[string]string{}}, kube.KusoServiceSpec{BuildArgs: map[string]string{"NPM_TOKEN": "x"}}); ok {
		t.Error("stored build args must not be kept in a revision")
	}
	if _, ok := inversePatch(PatchServiceRequest{Previews: &PatchPreviewsRequest{Clear: true}}, kube.KusoServiceSpec{Previews: &kube.KusoServicePreviews{ReviewURL: true}}); ok {
		t.Error("a patch can't put a cleared reviewUrl back, so it isn't undoable")
	}
}

// The first change of any field is undone to exactly what was there.
func TestUndoRestoresTheSpecBeforeTheChange(t *testing.T) {
	b, n, s0, p := true, 3, "x", int32(9000)
	lst, args, res := []string{"a"}, map[string]string{"K": "v"}, map[string]any{"limits": map[string]any{"memory": "1Gi"}}
	doms := []ServiceDomain{{Host: "shop.example.com"}}
	vols := []VolumePatch{{Name: "data", MountPath: "/data", SizeGi: 1}}
	one := 1
	for name, req := range map[string]PatchServiceRequest{
		"displayName": {DisplayName: &s0}, "port": {Port: &p}, "runtime": {Runtime: new("nixpacks")}, "domains": {Domains: &doms},
		"internal": {Internal: &b}, "egress": {PrivateEgress: &b, PlatformAPIEgress: &b}, "stopped": {Stopped: &b},
		"scale": {Scale: &PatchScaleRequest{Max: &n}}, "volumes": {Volumes: &vols, Scale: &PatchScaleRequest{Min: &one, Max: &one}},
		"sleep":     {Sleep: &PatchSleepRequest{Enabled: &b, WakeOn: &PatchWakeOnRequest{ExcludePaths: []string{"/x"}}}},
		"resources": {Resources: &res}, "static": {Static: &ServiceStaticSpec{OutputDir: "dist"}},
		"repo":     {Repo: &PatchRepoRequest{URL: "https://github.com/o/r", Branch: "dev", Path: "apps/x"}},
		"previews": {Previews: &PatchPreviewsRequest{Disabled: true}}, "deps": {DependencyUpdates: &DependencyUpdatesPatch{Enabled: &b, Automerge: new("all")}}, "image": {Image: &ServiceImageSpec{Repository: "ghcr.io/a/b", Tag: "v2"}},
		"dockerfile": {Dockerfile: new("Dockerfile.prod")}, "watch": {WatchPaths: &lst}, "command": {Command: &lst},
		"release": {Release: &PatchReleaseRequest{Command: lst}}, "flags": {SnapshotBeforeDeploy: &b, WaitForCI: &b, StrictBuildSecrets: &b, AutoDeployPaused: &b, TCPLiveness: &b},
		"limits": {RequestLimits: &PatchRequestLimits{RatePerSecond: &n}, Uptime: &UpdateUptimeSpec{Disabled: &b}},
		"build":  {BuildArgs: &args, PublicEnv: &lst}, "security": {SecurityContext: &kube.KusoSecurityContext{AllowPrivilegeEscalation: &b}},
		"healthcheck": {Healthcheck: &kube.KusoHealthcheck{Path: "/healthz"}},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			s := fakeService(t,
				seedProject("alpha", kube.KusoProjectSpec{DefaultRepo: &kube.KusoRepoRef{URL: "https://github.com/o/p"}}),
			)
			if _, err := s.AddService(ctx, "alpha", CreateServiceRequest{Name: "web", Runtime: "dockerfile", Port: 8080}); err != nil {
				t.Fatal(err)
			}
			var snap []byte
			s.RecordRevision = func(_ context.Context, _, _, _, _ string, b []byte) { snap = b }
			before, err := s.GetService(ctx, "alpha", "web")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.PatchService(ctx, "alpha", "web", req); err != nil {
				t.Fatalf("patch: %v", err)
			}
			undo, ok := UndoSnapshot(snap)
			if !ok {
				t.Fatalf("no earlier value stored: %s", snap)
			}
			if err := s.RevertServiceSnapshot(ctx, "alpha", "web", undo); err != nil {
				t.Fatalf("undo: %v", err)
			}
			after, err := s.GetService(ctx, "alpha", "web")
			if err != nil {
				t.Fatal(err)
			}
			if was, is := specJSON(t, before.Spec), specJSON(t, after.Spec); was != is {
				t.Errorf("undo left a different spec\nwas %s\nis  %s", was, is)
			}
		})
	}
}

func TestUndoRestoresThePreviewSeed(t *testing.T) {
	const small, wipe = "npm run seed:small", "npm run wipe-and-seed"
	for name, req := range map[string]PatchServiceRequest{
		"with another field": {Port: new(int32(9000)), Previews: &PatchPreviewsRequest{Seed: new(wipe)}},
		"alone":              {Previews: &PatchPreviewsRequest{Seed: new(wipe)}},
		"cleared":            {Previews: &PatchPreviewsRequest{Clear: true}},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			s := fakeService(t, seedProject("alpha", kube.KusoProjectSpec{DefaultRepo: &kube.KusoRepoRef{URL: "https://github.com/o/p"}}))
			if _, err := s.AddService(ctx, "alpha", CreateServiceRequest{Name: "web", Runtime: "dockerfile", Port: 8080,
				Previews: &PatchPreviewsRequest{Seed: new(small)}}); err != nil {
				t.Fatal(err)
			}
			var snap []byte
			s.RecordRevision = func(_ context.Context, _, _, _, _ string, b []byte) { snap = b }
			if _, err := s.PatchService(ctx, "alpha", "web", req); err != nil {
				t.Fatal(err)
			}
			undo, ok := UndoSnapshot(snap)
			if !ok {
				t.Fatalf("no earlier value stored: %s", snap)
			}
			// A seed command is code: who may undo is judged by it.
			fields, err := s.RevisionExecFields(ctx, "alpha", "service", "web", "", undo)
			if err != nil || !slices.Contains(fields, ExecFieldPreviewSeed) {
				t.Errorf("exec fields of the undo = %v, %v; want %s", fields, err, ExecFieldPreviewSeed)
			}
			if err := s.RevertServiceSnapshot(ctx, "alpha", "web", undo); err != nil {
				t.Fatal(err)
			}
			svc, err := s.GetService(ctx, "alpha", "web")
			if err != nil {
				t.Fatal(err)
			}
			if svc.Spec.Previews == nil || svc.Spec.Previews.Seed != small {
				t.Errorf("previews after the undo = %+v, want seed %q", svc.Spec.Previews, small)
			}
		})
	}
}

// specJSON drops empty values: an explicit empty list and an absent one
// mean the same to every reader compared here.
func specJSON(t *testing.T, spec kube.KusoServiceSpec) string {
	t.Helper()
	b, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	var prune func(any) any
	prune = func(v any) any {
		switch x := v.(type) {
		case map[string]any:
			for k, e := range x {
				if e = prune(e); e == nil {
					delete(x, k)
				} else {
					x[k] = e
				}
			}
			if len(x) == 0 {
				return nil
			}
		case []any:
			if len(x) == 0 {
				return nil
			}
		case nil:
			return nil
		}
		return v
	}
	out, _ := json.Marshal(prune(m))
	return string(out)
}
