package addons

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

func TestUpgradeBlockers(t *testing.T) {
	t.Parallel()
	addon := func(name, kind string, labels, ann map[string]string) seed {
		l := map[string]string{kube.LabelProject: "alpha"}
		for k, v := range labels {
			l[k] = v
		}
		return seedAddonCR("alpha-"+name, l, ann, kube.KusoAddonSpec{Project: "alpha", Kind: kind})
	}
	env := func(name, scope string, ann map[string]string, spec kube.KusoEnvironmentSpec) seed {
		spec.Project = "alpha"
		return typedSeed(kube.GVREnvironments, "KusoEnvironment", &kube.KusoEnvironment{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso", Annotations: ann, Labels: map[string]string{kube.LabelProject: "alpha", kube.LabelEnv: scope}},
			Spec:       spec,
		})
	}
	ref := kube.KusoEnvVar{Name: "DSN", ValueFrom: map[string]any{"secretKeyRef": map[string]any{"name": "alpha-db-conn", "key": "DATABASE_URL"}}}
	base := []seed{seedProj("alpha"), addon("db", "postgres", nil, nil),
		env("alpha-web-production", "production", nil, kube.KusoEnvironmentSpec{EnvFromSecrets: []string{"alpha-db-conn"}, EnvVars: []kube.KusoEnvVar{ref}})}
	for name, c := range map[string]struct {
		seeds []seed
		want  string
	}{
		"clean":         {nil, ""},
		"other clone":   {[]seed{addon("cache-staging", "redis", map[string]string{kube.LabelEnv: "staging"}, map[string]string{envGroupSourceAddonKey: "alpha-cache"})}, ""},
		"staging clone": {[]seed{addon("db-staging", "postgres", map[string]string{kube.LabelEnv: "staging"}, map[string]string{envGroupSourceAddonKey: "alpha-db"})}, "staging has its own copy"},
		"preview clone": {[]seed{addon("db-pr-3", "postgres", map[string]string{kube.LabelEnv: "preview-pr-3", "kuso.sislelabs.com/preview-source": "db"}, nil)}, "preview-pr-3 has its own copy"},
		"pinned var":    {[]seed{env("alpha-web-qa", "qa", nil, kube.KusoEnvironmentSpec{EnvVars: []kube.KusoEnvVar{ref}, EnvOverrides: []string{"DSN"}})}, "pins DSN"},
		"left out":      {[]seed{env("alpha-web-qa", "qa", map[string]string{AnnotationExcludedAddonConns: "alpha-db-conn"}, kube.KusoEnvironmentSpec{})}, "leaves it out"},
		"shares the db": {[]seed{env("alpha-web-qa", "qa", nil, kube.KusoEnvironmentSpec{EnvFromSecrets: []string{"alpha-db-conn"}})}, ""},
		"shares partly": {[]seed{env("alpha-web-qa", "qa", nil, kube.KusoEnvironmentSpec{EnvFromSecrets: []string{"alpha-db-conn"}}),
			addon("cache-qa", "redis", map[string]string{kube.LabelEnv: "qa"}, map[string]string{envGroupSourceAddonKey: "alpha-cache"})}, "would not get the new one"},
	} {
		s := fakeService(t, append(append([]seed{}, base...), c.seeds...)...)
		src, err := s.GetOwned(context.Background(), "alpha", "db")
		if err != nil {
			t.Fatal(err)
		}
		got, err := s.UpgradeBlockers(context.Background(), "alpha", src)
		if err != nil {
			t.Fatal(err)
		}
		if joined := strings.Join(got, "; "); (c.want == "") != (joined == "") || !strings.Contains(joined, c.want) {
			t.Errorf("%s: blockers = %q, want %q", name, joined, c.want)
		}
	}
}

// A copy is standby: no service may mount it by default, or it would win
// over its source on the same keys.
func TestAutoMountSkipsStandby(t *testing.T) {
	t.Parallel()
	l := map[string]string{kube.LabelProject: "alpha"}
	s := fakeService(t, seedProj("alpha"),
		seedAddonCR("alpha-db", l, nil, kube.KusoAddonSpec{Project: "alpha", Kind: "postgres"}),
		seedAddonCR("alpha-db17", l, map[string]string{kube.AnnotationStandby: "true"}, kube.KusoAddonSpec{Project: "alpha", Kind: "postgres"}))
	got, err := s.AutoMountConnSecrets(context.Background(), "alpha")
	if err != nil || len(got) != 1 || got[0] != "alpha-db-conn" {
		t.Errorf("auto mounts = %v %v", got, err)
	}
	list, _ := s.List(context.Background(), "alpha")
	if r := restoredConns(list); len(r) != 1 || !r["alpha-db17-conn"] {
		t.Errorf("standby conns = %v", r)
	}
}

// The script the server runs in the database pod: app writes stop, reads go
// on, other clients are dropped, and it can be undone from a read-only state.
func TestReadOnlyShell_Docker(t *testing.T) {
	t.Parallel()
	if os.Getenv("KUSO_TEST_DOCKER") == "" {
		t.Skip("docker-backed test: set KUSO_TEST_DOCKER=1 (make test-docker) to run it")
	}
	c := fmt.Sprintf("kuso-ro-%d", rand.Int64())
	docker := func(args ...string) (string, error) {
		out, err := exec.Command("docker", args...).CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	if out, err := docker("run", "-d", "--name", c, "-e", "POSTGRES_PASSWORD=x", "-e", "POSTGRES_DB=app-db", "postgres:16"); err != nil {
		t.Fatal(out)
	}
	t.Cleanup(func() { _, _ = docker("rm", "-fv", c) })
	for i := 0; ; i++ {
		if _, err := docker("exec", c, "pg_isready", "-h", "127.0.0.1", "-d", "app-db"); err == nil {
			break
		}
		if i > 120 {
			t.Fatal("postgres never came up")
		}
		time.Sleep(500 * time.Millisecond)
	}
	sql := func(q string) (string, error) {
		return docker("exec", "-e", "PGPASSWORD=pw", c, "psql", "-X", "-h", "127.0.0.1", "-U", "kuso", "-d", "app-db", "-tAc", q)
	}
	if out, err := docker("exec", c, "psql", "-U", "postgres", "-d", "app-db", "-c", `CREATE ROLE kuso LOGIN PASSWORD 'pw'`, "-c", `ALTER DATABASE "app-db" OWNER TO kuso`, "-c", "ALTER SCHEMA public OWNER TO kuso"); err != nil {
		t.Fatal(out)
	}
	if out, err := sql("CREATE TABLE t (id int)"); err != nil {
		t.Fatal(out)
	}
	set := func(mode string) {
		t.Helper()
		if out, err := docker("exec", c, "sh", "-c", readOnlyShell, "sh", "postgres", "app-db", mode); err != nil {
			t.Fatalf("%s: %s", mode, out)
		}
	}
	held := exec.Command("docker", "exec", "-e", "PGPASSWORD=pw", c, "psql", "-h", "127.0.0.1", "-U", "kuso", "-d", "app-db", "-c", "SELECT pg_sleep(60)")
	if err := held.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	set("on")
	done := make(chan error, 1)
	go func() { done <- held.Wait() }()
	select {
	case err := <-done:
		if err == nil {
			t.Error("the open session survived")
		}
	case <-time.After(10 * time.Second):
		t.Error("the open session was not dropped")
	}
	if out, err := sql("INSERT INTO t VALUES (1)"); err == nil || !strings.Contains(out, "read-only transaction") {
		t.Errorf("a write went through: %s", out)
	}
	if out, err := sql("SELECT count(*) FROM t"); err != nil || out != "0" {
		t.Errorf("read: %s %v", out, err)
	}
	set("on")
	set("off")
	if out, err := sql("INSERT INTO t VALUES (1)"); err != nil {
		t.Errorf("still read-only: %s", out)
	}
	set("off")
}
