package projects

import (
	"context"
	"errors"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	"kuso/server/internal/kube"
)

func resolvedSecret(name string, kv map[string]string) *corev1.Secret {
	data := map[string][]byte{}
	for k, v := range kv {
		data[k] = []byte(v)
	}
	return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso"}, Data: data}
}

func withEnvFrom(s seed, names ...string) seed {
	in := make([]any, len(names))
	for i, n := range names {
		in[i] = n
	}
	_ = unstructured.SetNestedSlice(s.obj.Object, in, "spec", "envFromSecrets")
	return s
}

func secretRefVar(name, secret, key string) kube.KusoEnvVar {
	return kube.KusoEnvVar{Name: name, ValueFrom: map[string]any{
		"secretKeyRef": map[string]any{"name": secret, "key": key},
	}}
}

func TestResolveEnv_MatchesPod(t *testing.T) {
	t.Parallel()
	staging := withEnvFrom(seedEnvWithVars("p", "web", "staging", "dev", "p-web-staging",
		secretRefVar("DATABASE_URL", "p-db-staging-conn", "DATABASE_URL"),
		kube.KusoEnvVar{Name: "WORKERS", Value: "2"},
		kube.KusoEnvVar{Name: "DSN", Value: "$(DATABASE_URL)?w=$(WORKERS)&x=$(NOPE)&y=$$(WORKERS)"},
		secretRefVar("GONE", "p-db-staging-conn", "MISSING"),
		secretRefVar("ADMIN", "kuso-instance-shared", "INSTANCE_ADDON_PG_DSN_ADMIN"),
	), "p-web-secrets", "p-web-staging-secrets", "p-cache-conn", "kuso-instance-shared")
	_ = unstructured.SetNestedField(staging.obj.Object, int64(8080), "spec", "port")
	prod := withEnvFrom(seedEnvWithVars("p", "web", "production", "main", "p-web-production"), "p-db-conn", "p-cache-conn")

	s := fakeServiceWithSecrets(t, []runtime.Object{
		resolvedSecret("p-web-secrets", map[string]string{"A": "service", "B": "service", "WORKERS": "9", "NODE_OPTIONS": "--x"}),
		resolvedSecret("p-web-staging-secrets", map[string]string{"B": "staging"}),
		resolvedSecret("p-db-staging-conn", map[string]string{"DATABASE_URL": "postgres://u:p@p-db-staging:5432/d"}),
		resolvedSecret("p-cache-conn", map[string]string{"REDIS_URL": "redis://p-cache:6379"}),
		resolvedSecret("kuso-instance-shared", map[string]string{"PUB": "v", "INSTANCE_ADDON_PG_DSN_ADMIN": "postgres://root"}),
	},
		seedProject("p", kube.KusoProjectSpec{}),
		seedService("p", "web", kube.KusoServiceSpec{}),
		seedAddon("p", "db", "postgres"), seedAddon("p", "db-staging", "postgres"), seedAddon("p", "cache", "redis"),
		prod, staging,
	)
	got, err := s.ResolveEnv(context.Background(), "p", "web", "staging", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.Production || got.Name != "staging" || got.Environment != "p-web-staging" {
		t.Errorf("identity: %+v", got)
	}
	vals := map[string]ResolvedEnvVar{}
	for _, v := range got.Vars {
		vals[v.Name] = v
	}
	for name, want := range map[string]string{
		"A": "service", "B": "staging", "WORKERS": "2", "PUB": "v", "PORT": "8080",
		"DATABASE_URL": "postgres://u:p@p-db-staging:5432/d",
		"DSN":          "postgres://u:p@p-db-staging:5432/d?w=2&x=$(NOPE)&y=$(WORKERS)",
		"REDIS_URL":    "redis://p-cache:6379",
	} {
		if vals[name].Value != want {
			t.Errorf("%s = %q, want %q", name, vals[name].Value, want)
		}
	}
	for _, name := range []string{"GONE", "ADMIN", "INSTANCE_ADDON_PG_DSN_ADMIN"} {
		if v, ok := vals[name]; ok {
			t.Errorf("%s must not resolve, got %q", name, v.Value)
		}
	}
	if len(got.Unresolved) != 2 || got.Unresolved[0] != "ADMIN" || got.Unresolved[1] != "GONE" {
		t.Errorf("unresolved = %v", got.Unresolved)
	}
	if !vals["NODE_OPTIONS"].Exec || vals["A"].Exec {
		t.Error("exec flag")
	}
	if vals["A"].Source != "secret" || vals["REDIS_URL"].Source != "addon" || vals["PUB"].Source != "shared" || vals["WORKERS"].Source != "env" {
		t.Errorf("sources: %+v", vals)
	}
	type use struct{ mounted, prod bool }
	uses := map[string]use{}
	for _, a := range got.Addons {
		uses[a.Name] = use{a.Mounted, a.UsedByProduction}
		if a.Host != "p-"+a.Name || a.Project != "p" || !a.InCluster {
			t.Errorf("addon %+v", a)
		}
	}
	for name, want := range map[string]use{"db": {false, true}, "db-staging": {true, false}, "cache": {true, true}} {
		if uses[name] != want {
			t.Errorf("addon %s: %+v, want %+v", name, uses[name], want)
		}
	}

	pg, err := s.ResolveEnv(context.Background(), "p", "web", "production", nil)
	if err != nil || !pg.Production {
		t.Errorf("production: %+v %v", pg, err)
	}
	if _, err := s.ResolveEnv(context.Background(), "p", "web", "qa", nil); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown env: %v", err)
	}
}

// An env-group clone's CR is named "...-production" and has kind
// production; only the group label tells it apart.
func TestResolveEnv_GroupCloneIsNotProduction(t *testing.T) {
	t.Parallel()
	clone := seedEnvWithVars("p", "web-staging", "staging", "dev", "p-web-staging-production")
	_ = unstructured.SetNestedField(clone.obj.Object, "production", "spec", "kind")
	s := fakeServiceWithSecrets(t, nil, seedProject("p", kube.KusoProjectSpec{}), clone)
	got, err := s.ResolveEnv(context.Background(), "p", "web", "staging", nil)
	if err != nil || got.Production || got.Environment != "p-web-staging-production" {
		t.Errorf("%+v %v", got, err)
	}
}

// Another project's env in the same namespace must not resolve.
func TestResolveEnv_ForeignEnv(t *testing.T) {
	t.Parallel()
	s := fakeServiceWithSecrets(t, nil,
		seedProject("foo", kube.KusoProjectSpec{}), seedProject("foo-bar", kube.KusoProjectSpec{}),
		seedEnvWithVars("foo-bar", "web", "staging", "dev", "foo-bar-web-staging"))
	if _, err := s.ResolveEnv(context.Background(), "foo", "bar-web", "staging", nil); !errors.Is(err, ErrNotFound) {
		t.Errorf("got %v, want ErrNotFound", err)
	}
}

func TestResolveEnv_InstanceAddon(t *testing.T) {
	t.Parallel()
	db := seedAddon("p", "db", "postgres")
	_ = unstructured.SetNestedField(db.obj.Object, "pg", "spec", "useInstanceAddon")
	s := fakeServiceWithSecrets(t, nil, seedProject("p", kube.KusoProjectSpec{}), db,
		seedAddon("kuso-instance", "pg", "postgres"),
		withEnvFrom(seedEnvWithVars("p", "web", "staging", "dev", "p-web-staging"), "p-db-conn"))
	got, err := s.ResolveEnv(context.Background(), "p", "web", "staging", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Addons) != 2 || got.Addons[0].Host != "kuso-instance-pg" || got.Addons[0].Project != "kuso-instance" ||
		!got.Addons[0].InCluster || got.Addons[1].InCluster || !got.Addons[1].Mounted {
		t.Errorf("addons: %+v", got.Addons)
	}
}
