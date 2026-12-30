package platformdrift

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/kube"
)

const appV1 = `
kind: ConfigMap
apiVersion: v1
metadata: {name: app-config, namespace: kuso}
data: {app.yml: "interval: 15s\nold: true\n"}
---
kind: Deployment
apiVersion: apps/v1
metadata: {name: app, namespace: kuso, labels: {app: app}}
spec:
  replicas: 1
  selector: {matchLabels: {app: app}}
  template:
    metadata: {labels: {app: app}, annotations: {kuso.sislelabs.com/config-sha: one}}
    spec:
      containers:
        - name: app
          image: app:v1
          args: [--a, --retention.size=2GB]
          env: [{name: MODE, value: slow}, {name: LOG, value: info}]
          resources: {limits: {memory: 256Mi}}
      volumes: [{name: cfg, configMap: {name: app-config}}]
`

// appV2 changes the image, the arguments, one env var, the memory limit, the
// replicas and the config, and sets a field the API server had defaulted.
var appV2 = strings.NewReplacer("app:v1", "app:v2", "--a,", "--b,", "value: slow", "value: fast", "256Mi", "512Mi",
	"replicas: 1", "replicas: 3", "old: true", "old: false", "config-sha: one", "config-sha: two",
	"      volumes:", "      terminationGracePeriodSeconds: 60\n      volumes:").Replace(appV1)

func parse(t *testing.T, text string) []manifest {
	t.Helper()
	var out []manifest
	dec := utilyaml.NewYAMLOrJSONDecoder(strings.NewReader(text), 4096)
	for {
		var m map[string]any
		if err := dec.Decode(&m); err == io.EOF {
			return out
		} else if err != nil {
			t.Fatal(err)
		}
		out = append(out, manifest{file: "app.yaml", obj: unstructured.Unstructured{Object: m}})
	}
}

// markPublished makes obj the only published manifest of its name.
func markPublished(t *testing.T, obj map[string]any) {
	t.Helper()
	u := unstructured.Unstructured{Object: obj}
	canon, err := canonical(u.GetKind(), obj)
	if err != nil {
		t.Fatal(err)
	}
	id := u.GetKind() + "/" + u.GetName()
	was := releasedHashes()[id]
	t.Cleanup(func() { releasedHashes()[id] = was })
	releasedHashes()[id] = map[string]bool{releasedHash(canon): true}
}

// install is what `kubectl apply` of the manifests leaves behind, with the
// defaults the API server adds.
func install(t *testing.T, ms []manifest) (*fake.Clientset, *Deliverer) {
	t.Helper()
	for _, m := range ms {
		markPublished(t, m.obj.Object)
	}
	var objs []runtime.Object
	for _, m := range ms {
		raw, _ := json.Marshal(m.obj.Object)
		var o interface {
			runtime.Object
			metav1.Object
		} = &corev1.ConfigMap{}
		if m.obj.GetKind() == "Deployment" {
			o = &appsv1.Deployment{}
		}
		if err := json.Unmarshal(raw, o); err != nil {
			t.Fatal(err)
		}
		o.SetAnnotations(map[string]string{lastApplied: string(raw)})
		if d, ok := o.(*appsv1.Deployment); ok {
			grace := int64(30)
			d.Spec.Template.Spec.TerminationGracePeriodSeconds = &grace
			d.Spec.Template.Spec.RestartPolicy = corev1.RestartPolicyAlways
			d.Status = appsv1.DeploymentStatus{Replicas: *d.Spec.Replicas, UpdatedReplicas: *d.Spec.Replicas, AvailableReplicas: *d.Spec.Replicas}
		}
		objs = append(objs, o)
	}
	cs := fake.NewSimpleClientset(objs...)
	return cs, &Deliverer{Kube: &kube.Client{Clientset: cs}, Namespace: "kuso", Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		poll: time.Millisecond, settle: time.Millisecond, limit: 15 * time.Millisecond}
}

func app(t *testing.T, cs *fake.Clientset) *appsv1.Deployment {
	t.Helper()
	d, err := cs.AppsV1().Deployments("kuso").Get(context.Background(), "app", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func config(t *testing.T, cs *fake.Clientset) string {
	t.Helper()
	cm, err := cs.CoreV1().ConfigMaps("kuso").Get(context.Background(), "app-config", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return cm.Data["app.yml"]
}

func edit(t *testing.T, cs *fake.Clientset, f func(*appsv1.Deployment)) {
	t.Helper()
	d := app(t, cs)
	f(d)
	if _, err := cs.AppsV1().Deployments("kuso").Update(context.Background(), d, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
}

func pass(t *testing.T, d *Deliverer) {
	t.Helper()
	if done, err := d.Pass(context.Background()); err != nil || !done {
		t.Fatalf("pass = %v, %v", done, err)
	}
}

func stateOf(t *testing.T, d *Deliverer) *unit {
	t.Helper()
	units, err := d.plan(context.Background())
	if err != nil || len(units) != 1 {
		t.Fatalf("plan = %v, %v", units, err)
	}
	return units[0]
}

func TestDeliver_KeepsWhatThisClusterChanged(t *testing.T) {
	cs, d := install(t, parse(t, appV1))
	edit(t, cs, func(dep *appsv1.Deployment) {
		*dep.Spec.Replicas = 0
		c := &dep.Spec.Template.Spec.Containers[0]
		c.Args[1] = "--retention.size=7GB"
		c.Env[1].Value = "debug"
		c.Env = append(c.Env, corev1.EnvVar{Name: "MINE", Value: "1"})
	})
	d.shipped = parse(t, appV2)
	pass(t, d)
	got := app(t, cs)
	c := got.Spec.Template.Spec.Containers[0]
	env := map[string]string{}
	for _, e := range c.Env {
		env[e.Name] = e.Value
	}
	if c.Image != "app:v2" || c.Args[0] != "--b" || !strings.Contains(config(t, cs), "old: false") {
		t.Errorf("not delivered: %s %v %q", c.Image, c.Args, config(t, cs))
	}
	if *got.Spec.Replicas != 0 || c.Args[1] != "--retention.size=7GB" || !reflect.DeepEqual(env, map[string]string{"MODE": "fast", "LOG": "debug", "MINE": "1"}) {
		t.Errorf("a local value was lost: replicas=%d args=%v env=%v", *got.Spec.Replicas, c.Args, env)
	}
	// last-applied can be an edited copy, so its sizing may be a choice.
	if m := c.Resources.Limits.Memory().String(); m != "256Mi" {
		t.Errorf("memory = %s, want the installed 256Mi", m)
	}
	if u := stateOf(t, d); u.state != StateCurrent {
		t.Errorf("after: %s %v", u.state, u.lead().fields)
	}

	// From here on the base is what the release shipped, so an edited copy
	// applied by hand counts as an edit.
	edit(t, cs, func(dep *appsv1.Deployment) {
		dep.Spec.Template.Spec.Containers[0].Env[1].Value = "trace"
		dep.Annotations[lastApplied] = strings.Replace(dep.Annotations[lastApplied], `"info"`, `"trace"`, 1)
	})
	d.shipped = parse(t, strings.Replace(appV2, "value: info", "value: warn", 1))
	if u := stateOf(t, d); u.state != StateConflict || u.lead().conflicts[0].Field != "spec.template.spec.containers[app].env[LOG].value" {
		t.Errorf("an edit applied with kubectl: %s %+v", u.state, u.lead().conflicts)
	}
}

func TestDeliver_ConflictWaitsForAnAnswer(t *testing.T) {
	for answer, want := range map[Answer]string{KeepMine: "mine:v9", TakeRelease: "app:v2"} {
		cs, d := install(t, parse(t, appV1))
		edit(t, cs, func(dep *appsv1.Deployment) { dep.Spec.Template.Spec.Containers[0].Image = "mine:v9" })
		d.shipped = parse(t, appV2)
		pass(t, d)
		if got := app(t, cs).Spec.Template.Spec.Containers[0]; got.Image != "mine:v9" || got.Args[0] != "--a" || !strings.Contains(config(t, cs), "old: true") {
			t.Fatalf("a unit in conflict was touched: %+v %q", got, config(t, cs))
		}
		u := stateOf(t, d)
		if err := writeEntry(context.Background(), d.Kube, "kuso", requestConfigMap,
			map[string]any{"answer": answer, "release": u.workload.hash}, u.workload.key()); err != nil {
			t.Fatal(err)
		}
		pass(t, d)
		if got := app(t, cs).Spec.Template.Spec.Containers[0]; got.Image != want || got.Args[0] != "--b" {
			t.Errorf("%s: %s %v, want %s and the release's arguments", answer, got.Image, got.Args, want)
		}
		if u := stateOf(t, d); u.state != StateCurrent {
			t.Errorf("%s: %s, the question must not come back", answer, u.state)
		}
	}
}

// failing makes every pod of app:v2 stay unready.
func failing(cs *fake.Clientset) {
	cs.PrependReactor("get", "deployments", func(a k8stesting.Action) (bool, runtime.Object, error) {
		g := a.(k8stesting.GetAction)
		o, err := cs.Tracker().Get(g.GetResource(), g.GetNamespace(), g.GetName())
		if err != nil {
			return true, nil, err
		}
		dep := o.(*appsv1.Deployment).DeepCopy()
		if dep.Spec.Template.Spec.Containers[0].Image == "app:v2" {
			dep.Status.AvailableReplicas = 0
		}
		return true, dep, nil
	})
}

func TestDeliver_PutsBackWhatDoesNotComeUp(t *testing.T) {
	cs, d := install(t, parse(t, appV1))
	before := app(t, cs)
	failing(cs)
	d.shipped = parse(t, appV2)
	pass(t, d)
	if got := app(t, cs); !reflect.DeepEqual(got.Spec, before.Spec) || !strings.Contains(config(t, cs), "old: true") {
		t.Fatalf("not put back: %+v %q", got.Spec.Template.Spec, config(t, cs))
	}
	if u := stateOf(t, d); u.state != StateFailed || !strings.Contains(u.detail, "put back") {
		t.Fatalf("state = %s %q", u.state, u.detail)
	}
	patches := len(cs.Actions())
	pass(t, d)
	for _, a := range cs.Actions()[patches:] {
		if a.GetVerb() == "patch" {
			t.Fatal("a failed update was tried again on its own")
		}
	}
}

// Updating kuso-server ends the process that does it, so the next leader
// finds the record without a verdict.
func TestDeliver_NextLeaderFinishesAnInterruptedUpdate(t *testing.T) {
	cs, d := install(t, parse(t, appV1))
	failing(cs)
	d.shipped = parse(t, appV2)
	d.limit = time.Hour
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if done, err := d.Pass(ctx); done || err == nil {
		t.Fatalf("pass = %v, %v; want it cut off", done, err)
	}
	if app(t, cs).Spec.Template.Spec.Containers[0].Image != "app:v2" {
		t.Fatal("the update had not started")
	}
	// Meanwhile somebody scaled it and changed a value the update had set.
	edit(t, cs, func(dep *appsv1.Deployment) {
		*dep.Spec.Replicas = 2
		dep.Status.UpdatedReplicas, dep.Status.Replicas = 2, 2
		dep.Spec.Template.Spec.Containers[0].Env[0].Value = "mine"
	})
	d.limit = 15 * time.Millisecond
	t.Setenv(disabledEnv, "true") // stops new updates, not the repair
	pass(t, d)
	got := app(t, cs)
	if c := got.Spec.Template.Spec.Containers[0]; c.Image != "app:v1" || c.Env[0].Value != "mine" || *got.Spec.Replicas != 2 {
		t.Errorf("image %s env %v replicas %d, want v1 and what was set meanwhile", c.Image, c.Env, *got.Spec.Replicas)
	}
}

// A change to the config alone restarts the Deployment with an annotation
// no manifest carries. A leader that went away after writing the ConfigMap
// left nothing for the next plan to notice, and the old config kept running.
func TestDeliver_NextLeaderRestartsAfterAConfigOnlyUpdateWasCutOff(t *testing.T) {
	cs, d := install(t, parse(t, appV1))
	d.shipped = parse(t, strings.ReplaceAll(appV1, "old: true", "old: false"))
	const restarted = "kubectl.kubernetes.io/restartedAt"
	gone := true
	// The fake client writes a dry run; a real API server doesn't.
	cs.PrependReactor("patch", "*", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if len(a.(k8stesting.PatchActionImpl).PatchOptions.DryRun) > 0 {
			return true, nil, nil
		}
		if gone && a.GetResource().Resource == "deployments" {
			panic("the leader is gone")
		}
		return false, nil, nil
	})
	func() {
		defer func() { _ = recover() }()
		_, _ = d.Pass(context.Background())
	}()
	if !strings.Contains(config(t, cs), "old: false") || app(t, cs).Spec.Template.Annotations[restarted] != "" {
		t.Fatal("want the update cut off between the ConfigMap and the Deployment")
	}
	gone = false
	pass(t, d)
	if app(t, cs).Spec.Template.Annotations[restarted] == "" {
		t.Error("the Deployment was never restarted, so it still runs the old config")
	}
	if u := stateOf(t, d); u.state != StateCurrent {
		t.Errorf("state = %s %q", u.state, u.detail)
	}
}

func TestDeliver_WhenNotTo(t *testing.T) {
	for name, setup := range map[string]func(*fake.Clientset, *Deliverer){
		"switched off": func(*fake.Clientset, *Deliverer) { t.Setenv(disabledEnv, "1") },
		"images still rolling": func(_ *fake.Clientset, d *Deliverer) {
			d.Busy = func(context.Context) (bool, error) { return true, nil }
		},
		"newer release did it": func(cs *fake.Clientset, _ *Deliverer) { note(t, cs, shippedBy, "v999.0.0") },
		"nothing says whose":   func(cs *fake.Clientset, _ *Deliverer) { note(t, cs, lastApplied, "") },
	} {
		cs, d := install(t, parse(t, appV1))
		setup(cs, d)
		d.shipped = parse(t, appV2)
		if _, err := d.Pass(context.Background()); err != nil {
			t.Fatal(err)
		}
		if got := app(t, cs).Spec.Template.Spec.Containers[0].Image; got != "app:v1" {
			t.Errorf("%s: delivered %s", name, got)
		}
		for _, a := range cs.Actions() {
			if a.GetVerb() == "patch" {
				t.Errorf("%s: patched %s", name, a.GetResource().Resource)
			}
		}
		t.Setenv(disabledEnv, "")
	}
}

func note(t *testing.T, cs *fake.Clientset, key, value string) {
	edit(t, cs, func(dep *appsv1.Deployment) { dep.Annotations[key] = value })
}

// Somebody put their values into the file and applied it, so live and
// last-applied agree and nothing looks edited.
func TestDeliver_EditedCopyIsNotAnOldRelease(t *testing.T) {
	for name, edited := range map[string]string{
		"env value": strings.Replace(appV1, "value: slow", "value: mine", 1),
		"size":      strings.Replace(appV1, "          resources: {limits: {memory: 256Mi}}\n", "", 1),
	} {
		_, _ = install(t, parse(t, appV1)) // published
		known := releasedHashes()["Deployment/app"]
		cs, d := install(t, parse(t, edited))
		releasedHashes()["Deployment/app"] = known
		before := app(t, cs)
		d.shipped = parse(t, appV2)
		pass(t, d)
		if got := app(t, cs); !reflect.DeepEqual(got.Spec, before.Spec) {
			t.Fatalf("%s: overwritten: %+v", name, got.Spec.Template.Spec)
		}
		u := stateOf(t, d)
		if u.state != StateConflict || len(u.lead().conflicts) == 0 || !u.lead().editedCopy {
			t.Errorf("%s: %s %+v", name, u.state, u.lead().conflicts)
		}
	}
	// What the installer fills in is no edit.
	_, _ = install(t, parse(t, appV1))
	known := releasedHashes()["Deployment/app"]
	cs, d := install(t, parse(t, strings.NewReplacer("replicas: 1", "replicas: 2", "size=2GB", "size=9GB", "256Mi", "1Gi",
		"image: app:v1", "image: app:v1@sha256:"+strings.Repeat("a", 64)).Replace(appV1)))
	releasedHashes()["Deployment/app"] = known
	d.shipped = parse(t, appV2)
	pass(t, d)
	if c := app(t, cs).Spec.Template.Spec.Containers[0]; c.Image != "app:v2" || c.Args[1] != "--retention.size=9GB" || c.Resources.Limits.Memory().String() != "1Gi" {
		t.Errorf("installer values: %s %v %v", c.Image, c.Args, c.Resources.Limits)
	}
}

func TestDeliver_RegistryWaitsForBuilds(t *testing.T) {
	v := func(s string) []manifest {
		return parse(t, strings.ReplaceAll(s, "name: app, namespace", "name: kuso-registry, namespace"))
	}
	cs, d := install(t, v(appV1))
	d.shipped = v(appV2)
	running := 2
	d.Builds = func(context.Context) (int, error) { return running, nil }
	image := func() string {
		dep, err := cs.AppsV1().Deployments("kuso").Get(context.Background(), "kuso-registry", metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return dep.Spec.Template.Spec.Containers[0].Image
	}
	for range 2 {
		if done, err := d.Pass(context.Background()); err != nil || done {
			t.Fatalf("pass = %v, %v; want another one soon", done, err)
		}
		if u := stateOf(t, d); image() != "app:v1" || u.state != StateWaiting || !strings.Contains(u.detail, "2 running builds") {
			t.Fatalf("image %s, state %s %q", image(), u.state, u.detail)
		}
	}
	running = 0
	pass(t, d)
	if image() != "app:v2" {
		t.Errorf("not delivered once no build ran: %s", image())
	}
}

// An admission webhook or another controller may own a field.
func TestDeliver_DoesNotFightTheCluster(t *testing.T) {
	cs, d := install(t, parse(t, appV1))
	same := app(t, cs)
	cs.PrependReactor("patch", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) { return true, same, nil })
	d.shipped = parse(t, appV2)
	pass(t, d)
	if u := stateOf(t, d); u.state != StateFailed || !strings.Contains(u.detail, "changes it back") {
		t.Errorf("state = %s %q", u.state, u.detail)
	}
}

// A crashing pod flips between Error, Running and CrashLoopBackOff; none of
// them may look like progress.
func TestPodTrouble_CrashLoop(t *testing.T) {
	ended := corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 2}}
	for name, now := range map[string]corev1.ContainerState{
		"ended": ended, "running": {Running: &corev1.ContainerStateRunning{}},
		"backoff": {Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
	} {
		cs, d := install(t, parse(t, appV1))
		pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "p", Namespace: "kuso", Labels: map[string]string{"app": "app"}, CreationTimestamp: metav1.Now()},
			Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{Name: "app", State: now, LastTerminationState: ended, RestartCount: 1}}}}
		if _, err := cs.CoreV1().Pods("kuso").Create(context.Background(), pod, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		if why, hopeless := d.podTrouble(context.Background(), app(t, cs), time.Now().Add(-time.Minute)); why == "" || !hopeless {
			t.Errorf("%s: %q %v", name, why, hopeless)
		}
	}
}

// The annotations hold the manifest as JSON, where a size is followed by a
// quote.
func TestCarryDiskSizes(t *testing.T) {
	for range 20 { // map order decided which one won
		live := map[string]any{"metadata": map[string]any{"annotations": map[string]any{lastApplied: `["--retention.size=9GB"]`}},
			"spec": []any{"--retention.size=7GB"}, "data": "maxUsedSpace = \"5GB\"\nx = 1"}
		got := carryDiskSizes(map[string]any{"spec": []any{"--retention.size=2GB"}, "data": "maxUsedSpace = \"16GB\"\nx = 2"}, live)
		if want := map[string]any{"spec": []any{"--retention.size=7GB"}, "data": "maxUsedSpace = \"5GB\"\nx = 2"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("got %q, want %q", got, want)
		}
	}
}

func TestHoldAfterFailure(t *testing.T) {
	mk := func(kind, name string, st State) *unit {
		return &unit{state: st, workload: &object{manifest: manifest{obj: unstructured.Unstructured{Object: map[string]any{
			"kind": kind, "metadata": map[string]any{"name": name}}}}}}
	}
	us := []*unit{mk("Deployment", "a", StatePending), mk("Deployment", "b", StateFailed), mk("Deployment", "c", StatePending), mk("CronJob", "d", StatePending)}
	holdAfterFailure(us)
	for i, want := range []State{StatePending, StateFailed, StateHeld, StatePending} {
		if us[i].state != want {
			t.Errorf("unit %d = %s, want %s", i, us[i].state, want)
		}
	}
}

// A release that starts naming the zone must not move a schedule somebody
// picked in the host's own zone.
func TestMerge_TimeZoneGoesWithTheSchedule(t *testing.T) {
	cron := func(kv ...any) map[string]any {
		spec := map[string]any{}
		for i := 0; i < len(kv); i += 2 {
			spec[kv[i].(string)] = kv[i+1]
		}
		return map[string]any{"spec": spec}
	}
	shipped, base := cron("schedule", "17 3 * * *", "timeZone", "UTC"), cron("schedule", "17 3 * * *")
	for schedule, want := range map[string]any{"17 3 * * *": "UTC", "0 5 * * *": absent} {
		for _, trust := range []baseTrust{baseApplied, baseShipped} {
			g := &merger{trust: trust}
			got := mergeObject(g, base, cron("schedule", schedule), shipped)["spec"]
			if field(got, "timeZone") != want || field(got, "schedule") != schedule || len(g.conflicts) > 0 {
				t.Errorf("live schedule %q, trust %d: got %v, conflicts %v", schedule, trust, got, g.conflicts)
			}
		}
	}
}

// Whatever install.sh sizes, scales or pins in any shipped manifest, the
// next delivery has nothing to change, and the notes it leaves fit.
func TestEveryManifestSurvivesInstallerEdits(t *testing.T) {
	ms, err := loadShipped()
	if err != nil {
		t.Fatal(err)
	}
	units := 0
	for _, u := range group(ms) {
		for _, o := range u.objs {
			units++
			raw, _ := json.Marshal(o.obj.Object)
			live := o.obj.DeepCopy().Object
			carryDiskSizes(live, map[string]any{"spec": "retention.size=1GB", "data": `maxUsedSpace = "1GB"`})
			if o.kind() == "Deployment" {
				sub(live, "spec")["replicas"] = float64(0)
			}
			if o.kind() == "CronJob" {
				sub(live, "spec")["suspend"], sub(live, "spec")["schedule"] = true, "1 1 1 1 1"
			}
			live, err := canonical(o.kind(), live)
			if err != nil {
				t.Fatal(err)
			}
			shipped, _ := canonical(o.kind(), o.obj.DeepCopy().Object)
			g := &merger{trust: baseApplied}
			got := mergeObject(g, live, live, carryDiskSizes(shipped, live))
			if f := changedFields(live, got); len(f) > 0 || len(g.conflicts) > 0 {
				t.Errorf("%s: would change %v, conflicts %v", o.id(), f, g.conflicts)
			}
			if n := 2 * len(raw); n > 200<<10 {
				t.Errorf("%s: its two copies in annotations take %d bytes, the limit is 256 KiB", o.id(), n)
			}
		}
	}
	if units < 12 {
		t.Errorf("only %d objects checked", units)
	}
	for _, m := range ms {
		switch m.obj.GetKind() {
		case "StatefulSet", "Secret":
			t.Errorf("%s %s: nothing delivers this kind", m.file, m.obj.GetKind())
		}
	}
}
