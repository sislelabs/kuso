package addons

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	kubefake "k8s.io/client-go/kubernetes/fake"
	"sigs.k8s.io/yaml"

	"kuso/server/internal/helmrelease"
	"kuso/server/internal/kube"
	"kuso/server/internal/testsh"
)

func releaseSecret(t *testing.T, name, chart string, secs ...*corev1.Secret) *corev1.Secret {
	t.Helper()
	var manifest strings.Builder
	for _, s := range secs {
		c := s.DeepCopy()
		c.APIVersion, c.Kind, c.Namespace = "v1", "Secret", ""
		raw, err := yaml.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		manifest.WriteString("---\n# Source: x\n" + string(raw))
	}
	body, _ := json.Marshal(map[string]any{
		"name": name, "version": 3, "info": map[string]any{"status": "deployed"},
		"manifest": manifest.String(), "chart": map[string]any{"metadata": map[string]any{"name": chart}},
	})
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, _ = zw.Write(body)
	_ = zw.Close()
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "sh.helm.release.v1." + name + ".v3", Namespace: "kuso", Labels: map[string]string{"owner": "helm", "name": name, "version": "3", "status": "deployed"}},
		Type:       "helm.sh/release.v1",
		Data:       map[string][]byte{"release": []byte(base64.StdEncoding.EncodeToString(buf.Bytes()))},
	}
}

type recoverFixture struct {
	s     *Service
	cs    *kubefake.Clientset
	spec  kube.KusoAddonSpec
	full  map[string]*corev1.Secret // by suffix
	execs []string
	dbErr error
}

// newRecoverFixture is a healthy addon minus the Secret with suffix lost.
func newRecoverFixture(t *testing.T, spec kube.KusoAddonSpec, lost string, release, podEnv bool) *recoverFixture {
	t.Helper()
	spec.Project = "alpha"
	f := &recoverFixture{spec: spec, full: map[string]*corev1.Secret{}}
	objs := []runtime.Object{}
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "alpha-db-0", Namespace: "kuso", UID: "p", Labels: map[string]string{"app.kubernetes.io/instance": "alpha-db"},
		OwnerReferences: []metav1.OwnerReference{{Kind: "StatefulSet", Name: "alpha-db", UID: "s", Controller: new(bool)}}},
		Spec:   corev1.PodSpec{Containers: []corev1.Container{{Name: "main"}}},
		Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{Name: "main", State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}}}}
	*pod.OwnerReferences[0].Controller = true
	env := map[string]string{}
	var all []*corev1.Secret
	for _, c := range credentialsOf(spec) {
		sec := newGeneratedSecret("kuso", "alpha-db", c.suffix, spec)
		sec.Data = map[string][]byte{"EXTRA": []byte("x")}
		for k, v := range c.fixed {
			sec.Data[k] = []byte(v)
		}
		for k := range c.keys {
			sec.Data[k] = []byte("old-" + c.suffix + "-" + k)
			if spec.HA && spec.Kind == "postgres" {
				sec.Data[k] = []byte("old-ha")
			}
			name := strings.ToUpper("E" + strings.Trim(c.suffix, "-") + k)
			env[name] = string(sec.Data[k])
			pod.Spec.Containers[0].Env = append(pod.Spec.Containers[0].Env, corev1.EnvVar{Name: name, ValueFrom: &corev1.EnvVarSource{
				SecretKeyRef: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: sec.Name}, Key: k}}})
		}
		f.full[c.suffix] = sec
		all = append(all, sec)
		if c.suffix != lost {
			objs = append(objs, sec.DeepCopy())
		}
	}
	if release {
		objs = append(objs, releaseSecret(t, "alpha-db", "kusoaddon", all...))
	}
	objs = append(objs, pod)
	f.cs = kubefake.NewSimpleClientset(objs...)
	f.s = fakeService(t, seedProj("alpha"), typedSeed(kube.GVRAddons, "KusoAddon", &kube.KusoAddon{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-db", Namespace: "kuso", UID: "a1"}, Spec: spec}))
	f.s.Kube.Clientset = f.cs
	f.s.execFn = func(_ context.Context, _, _, _ string, argv []string) (string, string, error) {
		f.execs = append(f.execs, strings.Join(argv, " "))
		if argv[0] == "printenv" {
			if !podEnv {
				return "", "", errors.New("container is not running")
			}
			return env[argv[1]] + "\n", "", nil
		}
		return "", "", f.dbErr
	}
	f.s.execStdinFn = func(ctx context.Context, ns, pod, c string, argv []string, stdin string) (string, string, error) {
		noSecretsInArgv(t, f.cs, argv)
		return f.s.execFn(ctx, ns, pod, c, append(argv, stdin))
	}
	return f
}

func (f *recoverFixture) get(t *testing.T, suffix string) *corev1.Secret {
	t.Helper()
	sec, err := f.cs.CoreV1().Secrets("kuso").Get(context.Background(), "alpha-db"+suffix, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return sec
}

func everyNativeSpec() map[string]kube.KusoAddonSpec {
	return map[string]kube.KusoAddonSpec{
		"postgres":        {Kind: "postgres", AppRole: true},
		"postgres-legacy": {Kind: "postgres"},
		"postgres-ha":     {Kind: "postgres", HA: true},
		"mysql":           {Kind: "mysql", AppRole: true},
		"mysql-legacy":    {Kind: "mysql"},
		"mongodb":         {Kind: "mongodb"},
		"rabbitmq":        {Kind: "rabbitmq"},
		"redis":           {Kind: "redis"},
		"redis-ha":        {Kind: "redis", HA: true},
		"valkey":          {Kind: "valkey"},
		"clickhouse":      {Kind: "clickhouse"},
		"meilisearch":     {Kind: "meilisearch"},
		"nats":            {Kind: "nats"},
		"nats-ha":         {Kind: "nats", HA: true},
		"s3":              {Kind: "s3"},
		"redpanda":        {Kind: "redpanda"},
		"mailpit":         {Kind: "mailpit"},
	}
}

// Every kind, every generated Secret it can lose, every place a copy may be:
// the one command every message names either puts the addon right or says
// truthfully that it can't.
func TestRepair_EveryKindEveryLostSecret(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, spec := range everyNativeSpec() {
		for _, c := range credentialsOf(spec) {
			for _, from := range []string{"release", "pod", "nowhere"} {
				t.Run(fmt.Sprintf("%s%s/%s", name, c.suffix, from), func(t *testing.T) {
					f := newRecoverFixture(t, spec, c.suffix, from == "release", from == "pod")
					res, err := f.s.Repair(ctx, "alpha", "db")
					unrecoverable := from == "nowhere" && c.how == setNever && c.lossNote == ""
					if unrecoverable {
						if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "restore a backup") || f.get(t, c.suffix) != nil {
							t.Fatalf("err = %v, secret = %v", err, f.get(t, c.suffix))
						}
						return
					}
					if err != nil {
						t.Fatal(err)
					}
					sec := f.get(t, c.suffix)
					if sec == nil {
						t.Fatal("still missing")
					}
					for k := range c.keys {
						old := string(f.full[c.suffix].Data[k])
						switch got := string(sec.Data[k]); {
						case got == "":
							t.Errorf("%s is empty", k)
						case from != "nowhere" && got != old:
							t.Errorf("%s = %q, want the old value", k, got)
						case from == "nowhere" && got == old && !spec.HA:
							t.Errorf("%s: old value out of nowhere", k)
						}
					}
					if sec.Annotations["meta.helm.sh/release-name"] != "alpha-db" || sec.Labels["app.kubernetes.io/managed-by"] != "Helm" {
						t.Errorf("helm can't adopt it: %+v", sec.ObjectMeta)
					}
					made := res.Restored
					if from == "nowhere" && !spec.HA {
						made = res.Generated
					}
					if !spec.HA && !slices.Contains(made, sec.Name) {
						t.Errorf("result = %+v", res)
					}
					a, _ := f.s.Kube.GetKusoAddon(ctx, "kuso", "alpha-db")
					if a.Annotations[helmrelease.ForceAnnotation] == "" {
						t.Error("the operator was not asked to render the rest")
					}
					if user, pass, ok := passwordKeys(spec.Kind); ok && from == "nowhere" && c.suffix == "-conn" {
						conn := f.get(t, "-conn")
						last := strings.Join(f.execs, "\n")
						if pw := string(conn.Data[pass]); !strings.Contains(last, pw) && !setsPassword(last, pw) || len(conn.Data[user]) == 0 {
							t.Errorf("the database was not told: %s", last)
						}
					}
					if from == "nowhere" && c.how == setAtStart {
						pods, _ := f.cs.CoreV1().Pods("kuso").List(ctx, metav1.ListOptions{})
						if len(pods.Items) != 0 {
							t.Error("the pod still runs with a password nobody has")
						}
					}
				})
			}
		}
	}
}

// An addon with a password of the user's gets that one back.
func TestRepair_KeepsTheGivenPassword(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newRecoverFixture(t, kube.KusoAddonSpec{Kind: "postgres", PasswordSecret: &kube.KusoSecretKeyRef{Name: "mine"}}, "-conn", false, false)
	if _, err := f.cs.CoreV1().Secrets("kuso").Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "mine", Namespace: "kuso"}, Data: map[string][]byte{"password": []byte("given")}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.Repair(ctx, "alpha", "db"); err != nil {
		t.Fatal(err)
	}
	if got := string(f.get(t, "-conn").Data["POSTGRES_PASSWORD"]); got != "given" {
		t.Errorf("password = %q", got)
	}
}

// The database isn't up (its pod could not start without the Secret): the
// new password is remembered and set as soon as it is.
func TestRepair_TellsTheDatabaseLater(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newRecoverFixture(t, kube.KusoAddonSpec{Kind: "postgres"}, "-conn", false, false)
	f.dbErr = errors.New("container not running")
	res, err := f.s.Repair(ctx, "alpha", "db")
	if err != nil || !strings.Contains(res.Message, "retries every minute") {
		t.Fatalf("%+v %v", res, err)
	}
	f.dbErr, f.execs = nil, nil
	if err := f.s.recoverCredentialChanges(ctx, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	pw := string(f.get(t, "-conn").Data["POSTGRES_PASSWORD"])
	if !setsPassword(strings.Join(f.execs, "\n"), pw) {
		t.Errorf("execs = %v", f.execs)
	}
	if f.get(t, credentialChangeSuffix) != nil {
		t.Error("record left behind")
	}
}

// Deleting an addon that lost its Secret puts it back first, so the reattach
// the delete promises works.
func TestDelete_PutsBackALostSecretFirst(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newRecoverFixture(t, kube.KusoAddonSpec{Kind: "mongodb", Version: "7"}, "-conn", true, false)
	if _, err := f.cs.CoreV1().PersistentVolumeClaims("kuso").Create(ctx, addonPVC("data-alpha-db-0", "alpha-db"), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := f.s.Delete(ctx, "alpha", "db"); err != nil {
		t.Fatal(err)
	}
	if l, err := f.s.ListRetained(ctx, "alpha"); err != nil || len(l) != 1 || l[0].NeedsKind {
		t.Fatalf("retained = %+v %v", l, err)
	}
	if _, err := f.s.Reattach(ctx, "alpha", "db", ReattachRequest{Admin: true}); err != nil {
		t.Fatal(err)
	}
	if got := string(f.get(t, "-conn").Data["MONGO_PASSWORD"]); got != "old--conn-MONGO_PASSWORD" {
		t.Errorf("password = %q", got)
	}
}

// The Secret went after the addon was deleted: the volume is still listed,
// and a kind whose datastore can be told a new password comes back.
func TestReattach_WithoutTheSecret(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for kind, ok := range map[string]bool{"postgres": true, "rabbitmq": true, "redis": true, "s3": true, "mongodb": false, "mysql": false} {
		pvc := addonPVC("data-alpha-db-0", "alpha-db")
		s := fakeService(t, seedProjUID("alpha", "u1"), seedProjUID("alpha-b", "u2"))
		s.Kube.Clientset = kubefake.NewSimpleClientset(pvc, addonPVC("data-alpha-b-x-0", "alpha-b-x"))
		l, err := s.ListRetained(ctx, "alpha")
		if err != nil || len(l) != 1 || l[0].Name != "db" || !l[0].NeedsKind || !l[0].NeedsAdmin {
			t.Fatalf("retained = %+v %v", l, err)
		}
		if _, err := s.Reattach(ctx, "alpha", "db", ReattachRequest{Kind: kind, Version: "16"}); !errors.Is(err, ErrNeedsAdmin) {
			t.Errorf("%s as a project admin: %v", kind, err)
		}
		a, err := s.Reattach(ctx, "alpha", "db", ReattachRequest{Kind: kind, Version: "16", Admin: true})
		if !ok {
			if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "restore a backup") {
				t.Errorf("%s: %v", kind, err)
			}
			continue
		}
		if err != nil || a == nil {
			t.Fatalf("%s: %v", kind, err)
		}
		for _, c := range credentialsOf(a.Spec) {
			for k := range c.keys {
				if len(s.secretValue(ctx, "kuso", "alpha-db"+c.suffix, k)) == 0 {
					t.Errorf("%s: no %s%s", kind, c.suffix, k)
				}
			}
		}
		_, _, inPlace := passwordKeys(kind)
		_, err = s.Kube.Clientset.CoreV1().Secrets("kuso").Get(ctx, "alpha-db"+credentialChangeSuffix, metav1.GetOptions{})
		if (err == nil) != inPlace {
			t.Errorf("%s: queued = %v, want %v", kind, err == nil, inPlace)
		}
	}
}

// Every value the chart generates is in credentialsOf, or in a Secret the
// chart can generate again: two renders of a new addon differ only there.
func TestCredentials_CoverEveryKind(t *testing.T) {
	t.Parallel()
	testsh.SkipUnderRace(t)
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm not found on PATH")
	}
	derived := []string{"URL", "URI", "userlist", "AWS_", "pgpass", "username", "jdbc"}
	regenerated := []string{"-backup-key", "-wal", "-readonly", "-tls", "-userconf"}
	for name, spec := range everyNativeSpec() {
		t.Run(name, func(t *testing.T) {
			render := func() map[string]map[string]string {
				args := []string{"template", "alpha-db", "../../../operator/helm-charts/kusoaddon", "-n", "kuso", "--set", "project=alpha,kind=" + spec.Kind}
				if spec.HA {
					args = append(args, "--set", "ha=true")
				}
				if spec.AppRole {
					args = append(args, "--set", "appRole=true")
				}
				out, err := exec.Command("helm", args...).Output()
				if err != nil {
					t.Fatal(err)
				}
				secs := map[string]map[string]string{}
				for _, doc := range strings.Split(string(out), "\n---") {
					var o struct {
						Kind     string
						Metadata struct{ Name string }
						Data     map[string]string
					}
					if yaml.Unmarshal([]byte(doc), &o) == nil && o.Kind == "Secret" {
						secs[strings.TrimPrefix(o.Metadata.Name, "alpha-db")] = o.Data
					}
				}
				return secs
			}
			known := map[string]bool{}
			for _, c := range credentialsOf(spec) {
				for k := range c.keys {
					known[c.suffix+"/"+k] = true
				}
			}
			a, b := render(), render()
			for suffix, data := range a {
				if slices.Contains(regenerated, suffix) {
					continue
				}
				for k, v := range data {
					if v == b[suffix][k] || known[suffix+"/"+k] || slices.ContainsFunc(derived, func(d string) bool { return strings.Contains(k, d) }) {
						continue
					}
					if spec.HA && spec.Kind == "postgres" && (k == "POSTGRES_PASSWORD" || k == "password") {
						continue
					}
					t.Errorf("%s%s %s is generated and not in credentialsOf", spec.Kind, suffix, k)
				}
			}
			for k := range known {
				suffix, key, _ := strings.Cut(k, "/")
				if a[suffix][key] == "" {
					t.Errorf("the chart renders no %s", k)
				}
			}
		})
	}
}
