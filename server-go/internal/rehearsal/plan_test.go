package rehearsal

import (
	"errors"
	"slices"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/addons"
	"kuso/server/internal/kube"
)

func addon(name, kind string) kube.KusoAddon {
	return kube.KusoAddon{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso", Labels: map[string]string{kube.LabelProject: "acme"}},
		Spec:       kube.KusoAddonSpec{Project: "acme", Kind: kind},
	}
}

func prodEnv(envFrom []string, vars ...kube.KusoEnvVar) *kube.KusoEnvironment {
	return &kube.KusoEnvironment{
		ObjectMeta: metav1.ObjectMeta{Name: "acme-web-production", Namespace: "kuso",
			Labels: map[string]string{kube.LabelProject: "acme", kube.LabelEnv: "production"}},
		Spec: kube.KusoEnvironmentSpec{
			Project: "acme", Service: "acme-web", Kind: "production",
			EnvFromSecrets: envFrom, EnvVars: vars,
			Release: &kube.KusoReleaseSpec{Command: []string{"migrate"}, Rehearse: true},
		},
	}
}

func secretRef(name, secret, key string) kube.KusoEnvVar {
	return kube.KusoEnvVar{Name: name, ValueFrom: map[string]any{"secretKeyRef": map[string]any{"name": secret, "key": key}}}
}

// The hook sees a copy of every Postgres and nothing of the other addons:
// production's redis or bucket would take its writes otherwise.
func TestPlanFor_SwapsPostgresDropsTheRest(t *testing.T) {
	t.Parallel()
	all := []kube.KusoAddon{addon("acme-db", "postgres"), addon("acme-cache", "redis"), addon("acme-files", "s3")}
	env := prodEnv([]string{"acme-db-conn", "acme-web-secrets", "acme-cache-conn", "acme-files-readonly", "acme-gone-conn"},
		secretRef("DATABASE_URI", "acme-db-conn", "DATABASE_URL"),
		secretRef("REDIS", "acme-cache-conn", "REDIS_URL"),
		kube.KusoEnvVar{Name: "PLAIN", Value: "x"})
	p, err := planFor(env, all, 42)
	if err != nil {
		t.Fatalf("planFor: %v", err)
	}
	copyConn := addons.ConnSecretName(addons.CRName("acme", "db-rh16"))
	if want := []string{"acme-web-secrets", copyConn}; !slices.Equal(p.Env.Spec.EnvFromSecrets, want) {
		t.Fatalf("envFrom = %v, want %v (the copy last, so it wins over a service secret's same key)", p.Env.Spec.EnvFromSecrets, want)
	}
	var names []string
	for _, v := range p.Env.Spec.EnvVars {
		names = append(names, v.Name)
		if v.Name == "DATABASE_URI" {
			if got := v.ValueFrom["secretKeyRef"].(map[string]any)["name"]; got != copyConn {
				t.Fatalf("DATABASE_URI still reads %v", got)
			}
		}
	}
	if !slices.Equal(names, []string{"DATABASE_URI", "PLAIN"}) {
		t.Fatalf("vars = %v, want the redis ref dropped", names)
	}
	if want := []string{"acme-gone-conn", "cache", "files"}; !slices.Equal(p.NotMounted, want) {
		t.Fatalf("notMounted = %v, want %v", p.NotMounted, want)
	}
	if len(p.Copies) != 1 || p.Copies[0].Short != "db-rh16" || p.Copies[0].Source.Name != "acme-db" {
		t.Fatalf("copies = %+v", p.Copies)
	}
	// The real env is untouched.
	if env.Spec.EnvFromSecrets[0] != "acme-db-conn" || env.Spec.EnvVars[0].ValueFrom["secretKeyRef"].(map[string]any)["name"] != "acme-db-conn" {
		t.Fatalf("planFor changed the env it was given: %+v", env.Spec)
	}
}

func TestPlanFor_Refuses(t *testing.T) {
	t.Parallel()
	ext := addon("acme-ext", "postgres")
	ext.Spec.External = &kube.KusoAddonExternal{SecretName: "managed"}
	cases := map[string]struct {
		all  []kube.KusoAddon
		from []string
		want string
	}{
		"mysql":             {[]kube.KusoAddon{addon("acme-db", "postgres"), addon("acme-my", "mysql")}, []string{"acme-db-conn", "acme-my-conn"}, "Postgres only"},
		"external postgres": {[]kube.KusoAddon{ext}, []string{"acme-ext-conn"}, "external Postgres"},
		"no postgres":       {[]kube.KusoAddon{addon("acme-cache", "redis")}, []string{"acme-cache-conn"}, "no Postgres"},
	}
	for name, c := range cases {
		_, err := planFor(prodEnv(c.from), c.all, 1)
		if !errors.Is(err, errRefused) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want refusal mentioning %q", name, err, c.want)
		}
	}
}

// Another rehearsal's copy is never mistaken for the source.
func TestPlanFor_IgnoresOtherRehearsalsCopies(t *testing.T) {
	t.Parallel()
	other := addon("acme-db-rh1", "postgres")
	other.Labels[kube.LabelRehearsal] = "1"
	p, err := planFor(prodEnv([]string{"acme-db-conn", "acme-db-rh1-conn"}), []kube.KusoAddon{addon("acme-db", "postgres"), other}, 2)
	if err != nil {
		t.Fatalf("planFor: %v", err)
	}
	if len(p.Copies) != 1 || !slices.Equal(p.NotMounted, []string{"acme-db-rh1-conn"}) {
		t.Fatalf("copies=%+v notMounted=%v", p.Copies, p.NotMounted)
	}
}

func TestLeaks(t *testing.T) {
	t.Parallel()
	creds := []credential{{addon: "db", password: "s3cretpassword", host: "acme-db"}}
	got := leaks(map[string]string{
		"DATABASE_URL (secret acme-web-secrets)": "postgres://kuso:s3cretpassword@elsewhere/app",
		"OLD_DSN":                                "postgres://u:p@acme-db:5432/app",
		"PGHOST":                                 "acme-db",
		"PORT":                                   "5432",
		"NAME":                                   "acme-db-backup-bucket",
	}, creds)
	want := []string{
		"DATABASE_URL (secret acme-web-secrets) (holds the credentials of db)",
		"OLD_DSN (holds the credentials of db)",
		"PGHOST (holds the credentials of db)",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("leaks = %q, want %q", got, want)
	}
}

func TestRedact(t *testing.T) {
	t.Parallel()
	got := redact("connecting to postgres://u:hunter22@h/db with key abcd", []string{"hunter22", "abcd", "postgres://u:hunter22@h/db"})
	if got != "connecting to [redacted] with key abcd" {
		t.Fatalf("redact = %q", got)
	}
}

// Every addon name leaves room for "-pr-99999"; the copy suffix must fit
// in it for any id a table will reach.
func TestCopyAndJobNamesFit(t *testing.T) {
	t.Parallel()
	for _, id := range []int64{1, 99999, 1 << 31} {
		if suffix := strings.TrimPrefix(copyShort("db", id), "db"); len(suffix) > len("-pr-99999") {
			t.Fatalf("copy suffix %q is longer than a preview clone's", suffix)
		}
		if n := jobName(strings.Repeat("e", 70), id); len(n) > 63 {
			t.Fatalf("job name %q is %d characters", n, len(n))
		}
	}
}
