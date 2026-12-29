package projects

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"kuso/server/internal/kube"
	"kuso/server/internal/testsh"
)

func TestServingConfigFieldsClassified(t *testing.T) {
	t.Parallel()
	svc := map[string]bool{}
	for _, f := range kube.ServiceConfigFieldNames() {
		svc[f] = true
	}
	spec := reflect.TypeOf(kube.KusoServiceSpec{})
	// Every field: reduced and hashed, or declared not to be.
	for i := range spec.NumField() {
		name := spec.Field(i).Name
		var full kube.KusoServiceSpec
		setNonZero(t, reflect.ValueOf(&full).Elem().Field(i))
		kept := !reflect.ValueOf(kube.ServiceConfigOf(full)).Field(i).IsZero()
		if kept != svc[name] {
			t.Errorf("KusoServiceSpec.%s: kept=%v", name, kept)
		}
	}
	flags := reflect.TypeOf(changedFields{})
	for f := range svc {
		name := f
		if m, ok := serviceFieldFlags[f]; ok {
			name = m
		}
		if fld, ok := flags.FieldByName(name); !ok || fld.Type.Kind() != reflect.Bool {
			t.Errorf("service field %s has no propagation flag %s", f, name)
		}
	}
	env := reflect.TypeOf(kube.KusoEnvironmentSpec{})
	for i := range env.NumField() {
		name := env.Field(i).Name
		rolls, ok := envConfigFields[name]
		if !ok {
			t.Errorf("KusoEnvironmentSpec.%s isn't classified in envConfigFields", name)
		}
		if rolls && !envFieldsByHand[name] && configLabels[name] == "" {
			t.Errorf("KusoEnvironmentSpec.%s has no label", name)
		}
	}
	for name := range envConfigFields {
		if _, ok := env.FieldByName(name); !ok {
			t.Errorf("envConfigFields names %s, which is no field", name)
		}
	}
}

func TestServiceConfigFieldsAllNamed(t *testing.T) {
	t.Parallel()
	spec := reflect.TypeOf(kube.KusoServiceSpec{})
	for i := range spec.NumField() {
		if !kube.ServiceConfigFieldClassified(spec.Field(i).Name) {
			t.Errorf("KusoServiceSpec.%s isn't classified in serviceConfigFields", spec.Field(i).Name)
		}
	}
}

func setNonZero(t *testing.T, v reflect.Value) {
	t.Helper()
	switch v.Kind() {
	case reflect.Bool:
		v.SetBool(true)
	case reflect.String:
		v.SetString("x")
	case reflect.Int, reflect.Int32, reflect.Int64:
		v.SetInt(7)
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
	case reflect.Map:
		v.Set(reflect.MakeMap(v.Type()))
	default:
		t.Fatalf("unhandled kind %s", v.Kind())
	}
}

// rolloutConfigOf renders AnnRolloutConfig the way the chart does.
func rolloutConfigOf(t *testing.T, spec kube.KusoEnvironmentSpec) string {
	t.Helper()
	full, err := withChartDefaults(spec)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(full)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	files := []map[string]any{}
	for _, f := range spec.Files {
		mode := int(f.Mode)
		if mode == 0 {
			mode = 0o444
		}
		sums := envFileSums([]kube.KusoEnvFile{{Path: f.Path, Content: f.Content}})
		files = append(files, map[string]any{"path": f.Path, "secret": f.Secret, "secretKey": f.SecretKey, "mode": mode, "sha256": sums[f.Path][:64]})
	}
	m["files"] = files
	b, _ = json.Marshal(m)
	return base64.StdEncoding.EncodeToString(b)
}

type fakeOperator struct {
	t   *testing.T
	s   *Service
	rev map[string]int
}

// roll applies the env as the operator and the deployment controller would:
// the Deployment and a new ReplicaSet carry the env's current values.
func (o *fakeOperator) roll(env string, ready int32) string {
	o.t.Helper()
	ctx := context.Background()
	e, err := o.s.Kube.GetKusoEnvironment(ctx, "kuso", env)
	if err != nil {
		o.t.Fatal(err)
	}
	o.rev[env]++
	rev := strconv.Itoa(o.rev[env])
	ann := map[string]string{kube.AnnRolloutConfig: rolloutConfigOf(o.t, e.Spec), "deployment.kubernetes.io/revision": rev}
	apps := o.s.Kube.Clientset.AppsV1()
	dep := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: env, Namespace: "kuso", UID: types.UID(env), Annotations: ann}}
	if _, err := apps.Deployments("kuso").Create(ctx, dep, metav1.CreateOptions{}); err != nil {
		if _, err := apps.Deployments("kuso").Update(ctx, dep, metav1.UpdateOptions{}); err != nil {
			o.t.Fatal(err)
		}
	}
	yes := true
	rs := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Name: env + "-" + rev, Namespace: "kuso", Annotations: ann, CreationTimestamp: metav1.Now(),
			Labels:          map[string]string{"app.kubernetes.io/instance": env},
			OwnerReferences: []metav1.OwnerReference{{Kind: "Deployment", Name: env, UID: types.UID(env), Controller: &yes}},
		},
		Status: appsv1.ReplicaSetStatus{ReadyReplicas: ready},
	}
	if _, err := apps.ReplicaSets("kuso").Create(ctx, rs, metav1.CreateOptions{}); err != nil {
		o.t.Fatal(err)
	}
	return rs.Name
}

func servingFixture(t *testing.T, spec kube.KusoServiceSpec, secrets ...runtime.Object) (*Service, *fakeOperator) {
	t.Helper()
	s := revisionFixture(t, spec, secrets...)
	captureRevisions(s)
	s.AddonConnSecrets = func(context.Context, string) ([]string, error) { return []string{"alpha-db-conn"}, nil }
	ctx := context.Background()
	svc, err := s.GetService(ctx, "alpha", "web")
	if err != nil {
		t.Fatal(err)
	}
	all := changedFields{}
	v := reflect.ValueOf(&all).Elem()
	for i := range v.NumField() {
		if v.Field(i).Kind() == reflect.Bool {
			v.Field(i).SetBool(true)
		}
	}
	if err := s.propagateChangedToEnvs(ctx, "kuso", "alpha", "web", svc, all); err != nil {
		t.Fatal(err)
	}
	return s, &fakeOperator{t: t, s: s, rev: map[string]int{}}
}

func servingState3(t *testing.T, s *Service) (svc kube.KusoServiceSpec, env kube.KusoEnvironmentSpec, secret map[string]string) {
	t.Helper()
	ctx := context.Background()
	sv, err := s.GetService(ctx, "alpha", "web")
	if err != nil {
		t.Fatal(err)
	}
	e, err := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-production")
	if err != nil {
		t.Fatal(err)
	}
	return kube.ServiceConfigOf(sv.Spec), envConfigOf(e.Spec), s.readSecretData(ctx, "kuso", "alpha", "alpha-web-secrets")
}

func revertServing(t *testing.T, s *Service) *ServingRevert {
	t.Helper()
	ctx := context.Background()
	plan, err := s.PlanServingRevert(ctx, "alpha", "web", "production")
	if err != nil {
		t.Fatal(err)
	}
	if !plan.Available {
		t.Fatalf("no revert: %s (kept %v)", plan.Reason, plan.Kept)
	}
	out, err := s.ApplyServingRevert(ctx, "alpha", "web", "production", plan.Token)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func jsonOf(v any) string {
	b, _ := json.MarshalIndent(v, "", " ")
	return string(b)
}

// Every setting a rollout runs can be taken back to exactly what serves: a
// field without a case here fails.
func TestServingRevertRestoresEveryRollingField(t *testing.T) {
	t.Parallel()
	base := kube.KusoServiceSpec{
		Runtime: "image", Image: &kube.KusoImage{Repository: "ghcr.io/x/y", Tag: "v1"}, Port: 80,
		EnvVars:       []kube.KusoEnvVar{{Name: "MULTI", Value: "a"}, {Name: "API_TOKEN", Value: "b"}},
		SharedEnvKeys: []string{}, SubscribedAddons: []string{"db"},
		Files: []kube.KusoFile{{Path: "/etc/a.conf", Content: "good"}},
		Scale: &kube.KusoScaleSpec{Min: new(1), Max: 1},
	}
	change := map[string]func(*kube.KusoServiceSpec){
		"Command": func(s *kube.KusoServiceSpec) { s.Command = []string{"crash"} },
		"EnvVars": func(s *kube.KusoServiceSpec) { s.EnvVars = []kube.KusoEnvVar{{Name: "MULTI", Value: "z"}} },
		"Files": func(s *kube.KusoServiceSpec) {
			s.Files = []kube.KusoFile{{Path: "/etc/a.conf", Content: "bad"}, {Path: "/etc/b.conf", Content: "bad"}}
		},
		"Healthcheck":       func(s *kube.KusoServiceSpec) { s.Healthcheck = &kube.KusoHealthcheck{Path: "/nope"} },
		"Image":             func(s *kube.KusoServiceSpec) { s.Image = &kube.KusoImage{Repository: "ghcr.io/x/y", Tag: "bad"} },
		"Placement":         func(s *kube.KusoServiceSpec) { s.Placement = &kube.KusoPlacement{Labels: map[string]string{"gpu": ""}} },
		"PlatformAPIEgress": func(s *kube.KusoServiceSpec) { s.PlatformAPIEgress = true },
		"Port":              func(s *kube.KusoServiceSpec) { s.Port = 81 },
		"PrivateEgress":     func(s *kube.KusoServiceSpec) { s.PrivateEgress = true },
		"PublicEnv":         func(s *kube.KusoServiceSpec) { s.PublicEnv = []string{"NEXT_PUBLIC_X"} },
		"Release":           func(s *kube.KusoServiceSpec) { s.Release = &kube.KusoReleaseSpec{Command: []string{"migrate"}} },
		"Resources":         func(s *kube.KusoServiceSpec) { s.Resources = map[string]any{"limits": map[string]any{"memory": "1Mi"}} },
		"Runtime":           func(s *kube.KusoServiceSpec) { s.Runtime = "worker" },
		"Scale":             func(s *kube.KusoServiceSpec) { s.Scale = &kube.KusoScaleSpec{Min: new(3), Max: 9, TargetCPU: 50} },
		"SecurityContext":   func(s *kube.KusoServiceSpec) { s.SecurityContext = &kube.KusoSecurityContext{HostUsers: new(false)} },
		"SharedEnvKeys":     func(s *kube.KusoServiceSpec) { s.SharedEnvKeys = []string{"GONE"} },
		"SubscribedAddons":  func(s *kube.KusoServiceSpec) { s.SubscribedAddons = []string{} },
		"StopGraceSeconds":  func(s *kube.KusoServiceSpec) { s.StopGraceSeconds = 90 },
		"TCPLiveness":       func(s *kube.KusoServiceSpec) { s.TCPLiveness = true },
		"Volumes": func(s *kube.KusoServiceSpec) {
			s.Volumes = []kube.KusoVolume{{Name: "data", MountPath: "/data", SizeGi: 1}}
		},
	}
	for _, field := range kube.ServiceConfigFieldNames() {
		t.Run(field, func(t *testing.T) {
			t.Parallel()
			mutate, ok := change[field]
			if !ok {
				t.Fatalf("no case for the rolling field %s", field)
			}
			s, op := servingFixture(t, base)
			ctx := context.Background()
			serving := op.roll("alpha-web-production", 1)
			wantSvc, wantEnv, _ := servingState3(t, s)

			svc, err := s.updateOwnedServiceWithRetry(ctx, "kuso", "alpha", "web", func(svc *kube.KusoService) error {
				mutate(&svc.Spec)
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			flags := (&servingState{svcFields: []string{field}}).servingFlags()
			if err := s.propagateChangedToEnvs(ctx, "kuso", "alpha", "web", svc, flags); err != nil {
				t.Fatal(err)
			}
			if field == "SharedEnvKeys" {
				// The mounts are what changes in the pods.
				if _, err := s.updateOwnedEnvWithRetry(ctx, "kuso", "alpha", "alpha-web-production", func(e *kube.KusoEnvironment) error {
					e.Spec.Command = []string{"marker"}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			op.roll("alpha-web-production", 0)

			plan := revertServing(t, s)
			if plan.Target != serving {
				t.Errorf("target %s, want %s", plan.Target, serving)
			}
			if len(plan.Changes) == 0 {
				t.Error("no change listed")
			}
			gotSvc, gotEnv, _ := servingState3(t, s)
			if jsonOf(gotSvc) != jsonOf(wantSvc) {
				t.Errorf("service after the revert:\n%s\nwant\n%s", jsonOf(gotSvc), jsonOf(wantSvc))
			}
			// What the chart renders from, so the pods are the serving ones.
			if a, b := rolloutConfigOf(t, gotEnv), rolloutConfigOf(t, wantEnv); a != b {
				da, _ := base64.StdEncoding.DecodeString(a)
				db, _ := base64.StdEncoding.DecodeString(b)
				t.Errorf("env after the revert renders\n%s\nwant\n%s", da, db)
			}
		})
	}
}

// Repro B: the first change a service ever sees still goes back.
func TestServingRevertOfTheFirstChangeEver(t *testing.T) {
	t.Parallel()
	s, op := servingFixture(t, kube.KusoServiceSpec{Runtime: "image", Image: &kube.KusoImage{Repository: "nginx", Tag: "1"}, Port: 80})
	ctx := context.Background()
	op.roll("alpha-web-production", 1)
	port := int32(81)
	if _, err := s.PatchService(ctx, "alpha", "web", PatchServiceRequest{Port: &port}); err != nil {
		t.Fatal(err)
	}
	op.roll("alpha-web-production", 0)
	plan := revertServing(t, s)
	if len(plan.Changes) != 1 || plan.Changes[0].From != "81" || plan.Changes[0].To != "80" {
		t.Fatalf("changes: %s", jsonOf(plan.Changes))
	}
	if !slices.Equal(plan.OtherEnvironments, []string{"staging"}) {
		t.Errorf("other envs %v", plan.OtherEnvironments)
	}
	svc, env, _ := servingState3(t, s)
	staging, _ := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-staging")
	if svc.Port != 80 || env.Port != 80 || staging.Spec.Port != 80 {
		t.Errorf("ports %d %d %d", svc.Port, env.Port, staging.Spec.Port)
	}
	// Nothing left to take back: refused, not a silent success.
	op.roll("alpha-web-production", 0)
	if _, err := s.ApplyServingRevert(ctx, "alpha", "web", "production", plan.Token); !errors.Is(err, ErrNotRevertable) {
		t.Errorf("second revert: %v", err)
	}
}

// Secret values, literals and an env override together, after several edits.
func TestServingRevertRestoresSecretValues(t *testing.T) {
	t.Parallel()
	s, op := servingFixture(t, kube.KusoServiceSpec{Runtime: "image", Image: &kube.KusoImage{Repository: "nginx", Tag: "1"}, Port: 80},
		managedSecret("alpha", "web", map[string]string{"KEEP": "k", "TOKEN": "one"}))
	ctx := context.Background()
	if _, err := s.SetEnvValue(ctx, "alpha", "web", "OTHER", "o"); err != nil {
		t.Fatal(err)
	}
	op.roll("alpha-web-production", 1)
	_, wantEnv, want := servingState3(t, s)
	for i, c := range []struct{ name, value string }{{"TOKEN", "two"}, {"ADDED", "x"}, {"TOKEN", "three"}} {
		time.Sleep(2 * time.Millisecond)
		if _, err := s.SetEnvValue(ctx, "alpha", "web", c.name, c.value); err != nil {
			t.Fatal(i, err)
		}
		op.roll("alpha-web-production", 0)
	}
	if _, err := s.UnsetEnvVar(ctx, "alpha", "web", "KEEP"); err != nil {
		t.Fatal(err)
	}
	op.roll("alpha-web-production", 0)
	if _, _, now := servingState3(t, s); now["TOKEN"] != "three" || now["KEEP"] != "" {
		t.Fatalf("setup: %v", now)
	}
	plan := revertServing(t, s)
	got := map[string]string{}
	for _, c := range plan.Changes {
		got[c.Name] = c.Action
	}
	if !reflect.DeepEqual(got, map[string]string{"TOKEN": "change", "ADDED": "remove", "KEEP": "add"}) {
		t.Errorf("changes %v", got)
	}
	_, env, secret := servingState3(t, s)
	if !reflect.DeepEqual(secret, want) {
		t.Errorf("secret %v, want %v", secret, want)
	}
	if env.SecretsRev != wantEnv.SecretsRev {
		t.Errorf("secretsRev %q, want the serving %q so the same pods stay", env.SecretsRev, wantEnv.SecretsRev)
	}
	staging, _ := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-staging")
	if staging.Spec.SecretsRev == "" || staging.Spec.SecretsRev == env.SecretsRev {
		t.Errorf("staging must roll onto the restored values, rev %q", staging.Spec.SecretsRev)
	}
}

func TestServingRevertRefusesAStalePreview(t *testing.T) {
	t.Parallel()
	s, op := servingFixture(t, kube.KusoServiceSpec{Runtime: "image", Image: &kube.KusoImage{Repository: "nginx", Tag: "1"}, Port: 80})
	ctx := context.Background()
	op.roll("alpha-web-production", 1)
	port := int32(81)
	if _, err := s.PatchService(ctx, "alpha", "web", PatchServiceRequest{Port: &port}); err != nil {
		t.Fatal(err)
	}
	op.roll("alpha-web-production", 0)
	plan, err := s.PlanServingRevert(ctx, "alpha", "web", "production")
	if err != nil || !plan.Available {
		t.Fatal(plan, err)
	}
	cmd := []string{"x"}
	if _, err := s.PatchService(ctx, "alpha", "web", PatchServiceRequest{Command: &cmd}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ApplyServingRevert(ctx, "alpha", "web", "production", plan.Token); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale preview applied: %v", err)
	}
	if svc, _, _ := servingState3(t, s); svc.Port != 81 || !slices.Equal(svc.Command, cmd) {
		t.Errorf("a refused revert wrote: %+v", svc)
	}
}

// A rollout from before the config was recorded offers nothing, never a guess.
func TestServingRevertUnknownConfig(t *testing.T) {
	t.Parallel()
	s, op := servingFixture(t, kube.KusoServiceSpec{Runtime: "image", Image: &kube.KusoImage{Repository: "nginx", Tag: "1"}, Port: 80})
	ctx := context.Background()
	name := op.roll("alpha-web-production", 1)
	rs, _ := s.Kube.Clientset.AppsV1().ReplicaSets("kuso").Get(ctx, name, metav1.GetOptions{})
	delete(rs.Annotations, kube.AnnRolloutConfig)
	if _, err := s.Kube.Clientset.AppsV1().ReplicaSets("kuso").Update(ctx, rs, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	op.roll("alpha-web-production", 0)
	plan, err := s.PlanServingRevert(ctx, "alpha", "web", "production")
	if err != nil || plan.Available || plan.Reason == "" {
		t.Fatalf("plan %+v err %v", plan, err)
	}
}

// The chart's recorded values decode to the env they were rendered from.
func TestChartRolloutConfigMatchesTheEnv(t *testing.T) {
	t.Parallel()
	testsh.SkipUnderRace(t)
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm not installed")
	}
	spec := kube.KusoEnvironmentSpec{
		Project: "alpha", Service: "alpha-web", Image: &kube.KusoImage{Repository: "nginx", Tag: "1"}, Port: 80,
		EnvVars: []kube.KusoEnvVar{{Name: "A", Value: "b"}, {Name: "S", ValueFrom: map[string]any{"secretKeyRef": map[string]any{"name": "n", "key": "k"}}}},
		Command: []string{"a", "b c"}, SecretsRev: "1790000000000", ServiceConfig: "abc",
		Files:     []kube.KusoEnvFile{{Path: "/etc/a.conf", Content: "x\ny"}, {Path: "/etc/b.key", Secret: "alpha-web-secrets", SecretKey: "K", Mode: 0o400}},
		Resources: map[string]any{"limits": map[string]any{"cpu": "1"}}, ReplicaCount: new(2),
		Healthcheck: &kube.KusoHealthcheck{Path: "/h"},
		Autoscaling: &kube.KusoAutoscaling{Enabled: true, MinReplicas: 2, MaxReplicas: 4},
		Volumes:     []kube.KusoVolume{{Name: "data", MountPath: "/data", SizeGi: 1}},
		Host:        "a.example.com",
	}
	for name, spec := range map[string]kube.KusoEnvironmentSpec{"full": spec, "bare": {Project: "alpha", Service: "alpha-web"}} {
		t.Run(name, func(t *testing.T) {
			vals := filepath.Join(t.TempDir(), "v.json")
			b, _ := json.Marshal(spec)
			if err := os.WriteFile(vals, b, 0o600); err != nil {
				t.Fatal(err)
			}
			out, err := exec.Command(helm, "template", "alpha-web-production", "../../../operator/helm-charts/kusoenvironment", "-f", vals, "-s", "templates/deployment.yaml", "-o", "json").CombinedOutput()
			if err != nil {
				out, err = exec.Command(helm, "template", "alpha-web-production", "../../../operator/helm-charts/kusoenvironment", "-f", vals, "-s", "templates/deployment.yaml").CombinedOutput()
			}
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			var raw string
			for _, line := range bytesLines(out) {
				if _, err := fmt.Sscanf(line, " kuso.sislelabs.com/rollout-config: %s", &raw); err == nil {
					break
				}
			}
			got, sums, err := decodeRolloutConfig(raw)
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			want, err := withChartDefaults(spec)
			if err != nil {
				t.Fatal(err)
			}
			if w := envFileSums(spec.Files); !reflect.DeepEqual(sums, w) {
				t.Errorf("file sums %v, want %v", sums, w)
			}
			g, w := reflect.ValueOf(got), reflect.ValueOf(want)
			for i := range g.NumField() {
				f := g.Type().Field(i).Name
				if !envConfigFields[f] || f == "Files" {
					continue
				}
				if !sameConfig(g.Field(i).Interface(), w.Field(i).Interface()) {
					t.Errorf("%s: chart %s, env %s", f, jsonOf(g.Field(i).Interface()), jsonOf(w.Field(i).Interface()))
				}
			}
			if got.Host != "" {
				t.Error("the host shapes no pod and must not be recorded")
			}
		})
	}
}

func bytesLines(b []byte) []string {
	var out []string
	start := 0
	for i, c := range b {
		if c == '\n' {
			out = append(out, string(b[start:i]))
			start = i + 1
		}
	}
	return out
}

// Repro B, the timeline's row action: replaying the current value is refused
// and leaves no "reverted" row.
func TestReplayOfTheCurrentValueIsRefused(t *testing.T) {
	t.Parallel()
	s, _ := servingFixture(t, kube.KusoServiceSpec{Runtime: "image", Image: &kube.KusoImage{Repository: "nginx", Tag: "1"}, Port: 80})
	revs := captureRevisions(s)
	ctx := context.Background()
	port := int32(81)
	if _, err := s.PatchService(ctx, "alpha", "web", PatchServiceRequest{Port: &port}); err != nil {
		t.Fatal(err)
	}
	if len(*revs) != 1 {
		t.Fatalf("revisions %d", len(*revs))
	}
	err := s.RevertServiceSnapshot(WithRevertOf(ctx, "r1"), "alpha", "web", (*revs)[0].snapshot)
	if !errors.Is(err, ErrNotRevertable) {
		t.Errorf("no-op revert: %v", err)
	}
	if len(*revs) != 1 {
		t.Errorf("a no-op recorded a revision: %s", (*revs)[1].snapshot)
	}
	undo, ok := UndoSnapshot((*revs)[0].snapshot)
	if !ok {
		t.Fatal("the first change stored no earlier value")
	}
	if err := s.RevertServiceSnapshot(WithRevertOf(ctx, "r1"), "alpha", "web", undo); err != nil {
		t.Fatal(err)
	}
	if svc, _, _ := servingState3(t, s); svc.Port != 80 {
		t.Errorf("port %d", svc.Port)
	}
}

// An env made after a variable change runs the new value; reverting it must
// not bring back the one from before it existed.
func TestServingRevertOfALaterEnvironment(t *testing.T) {
	t.Parallel()
	s, op := servingFixture(t, kube.KusoServiceSpec{Runtime: "image", Image: &kube.KusoImage{Repository: "nginx", Tag: "1"}, Port: 80},
		managedSecret("alpha", "web", map[string]string{"TOKEN": "one"}))
	ctx := context.Background()
	set := func(v string) {
		t.Helper()
		time.Sleep(2 * time.Millisecond)
		if _, err := s.SetEnvValue(ctx, "alpha", "web", "TOKEN", v); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Millisecond)
	}
	set("two")
	if _, err := s.AddEnvironment(ctx, "alpha", "web", CreateEnvRequest{Name: "qa", Branch: "qa", ShareAddons: true}); err != nil {
		t.Fatal(err)
	}
	op.roll("alpha-web-qa", 1)
	set("three")
	op.roll("alpha-web-qa", 0)
	plan, err := s.PlanServingRevert(ctx, "alpha", "web", "qa")
	if err != nil || !plan.Available {
		t.Fatal(plan, err)
	}
	if _, err := s.ApplyServingRevert(ctx, "alpha", "web", "qa", plan.Token); err != nil {
		t.Fatal(err)
	}
	if got := s.readSecretData(ctx, "kuso", "alpha", "alpha-web-secrets")["TOKEN"]; got != "two" {
		t.Errorf("TOKEN = %q, want what qa served", got)
	}
}

// An env deployed on its own image goes back to the tag that serves even
// though no service config was recorded for it.
func TestServingRevertOfAnEnvImageDeploy(t *testing.T) {
	t.Parallel()
	s, op := servingFixture(t, kube.KusoServiceSpec{Runtime: "image", Image: &kube.KusoImage{Repository: "nginx", Tag: "1"}, Port: 80})
	ctx := context.Background()
	if _, err := s.DeployEnvImage(ctx, "alpha", "web", "production", DeployImageRequest{Tag: "2", AllowExec: true}); err != nil {
		t.Fatal(err)
	}
	op.roll("alpha-web-production", 1)
	port := int32(81)
	if _, err := s.PatchService(ctx, "alpha", "web", PatchServiceRequest{Port: &port}); err != nil {
		t.Fatal(err)
	}
	op.roll("alpha-web-production", 0)
	plan := revertServing(t, s)
	if len(plan.Changes) != 1 || plan.Changes[0].Field != "port" {
		t.Fatalf("changes %s", jsonOf(plan.Changes))
	}
	if svc, env, _ := servingState3(t, s); svc.Image.Tag != "2" || env.Image.Tag != "2" {
		t.Errorf("image moved: %+v %+v", svc.Image, env.Image)
	}
	op.roll("alpha-web-production", 0) // back on the serving config; the old RS keeps serving
	if _, err := s.DeployEnvImage(ctx, "alpha", "web", "production", DeployImageRequest{Tag: "3", AllowExec: true}); err != nil {
		t.Fatal(err)
	}
	op.roll("alpha-web-production", 0)
	revertServing(t, s)
	if svc, env, _ := servingState3(t, s); svc.Image.Tag != "2" || env.Image.Tag != "2" {
		t.Errorf("image after the second revert: %+v %+v", svc.Image, env.Image)
	}
}

// Repro A: two variables that serve, then a bad file. Only the file goes.
func TestServingRevertTakesBackOnlyWhatDoesNotServe(t *testing.T) {
	t.Parallel()
	s, op := servingFixture(t, kube.KusoServiceSpec{Runtime: "image", Image: &kube.KusoImage{Repository: "nginx", Tag: "1"}, Port: 80})
	ctx := context.Background()
	for _, n := range []string{"API_TOKEN", "MULTI"} {
		if _, err := s.SetEnvValue(ctx, "alpha", "web", n, "v-"+n); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Millisecond)
	}
	op.roll("alpha-web-production", 1)
	_, _, wantSecret := servingState3(t, s)
	if err := s.SetFile(ctx, "alpha", "web", kube.KusoFile{Path: "/etc/nginx/conf.d/default.conf", Content: "broken"}); err != nil {
		t.Fatal(err)
	}
	op.roll("alpha-web-production", 0)
	plan := revertServing(t, s)
	if len(plan.Changes) != 1 || plan.Changes[0].Field != "file" || plan.Changes[0].Action != "remove" {
		t.Fatalf("changes: %s", jsonOf(plan.Changes))
	}
	svc, env, secret := servingState3(t, s)
	if len(svc.Files) != 0 || len(env.Files) != 0 {
		t.Errorf("the file stayed: %v %v", svc.Files, env.Files)
	}
	if !reflect.DeepEqual(secret, wantSecret) {
		t.Errorf("variables changed: %v, want %v", secret, wantSecret)
	}
}
