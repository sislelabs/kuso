package addons

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kubefake "k8s.io/client-go/kubernetes/fake"
)

// The scratch database is made on the primary, as the superuser, and one that
// would fill the volume is refused.
func TestPrepareHADrill(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeService(t, seedProj("alpha"))
	s.Kube.Clientset = kubefake.NewSimpleClientset()
	for _, p := range []struct{ name, role string }{{"alpha-db-1", "replica"}, {"alpha-db-2", "primary"}} {
		if _, err := s.Kube.Clientset.CoreV1().Pods("kuso").Create(ctx, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: p.name,
			Labels: map[string]string{"cnpg.io/cluster": "alpha-db", "cnpg.io/instanceRole": p.role}}}, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	answer := "READY\n"
	s.execFn = func(_ context.Context, _, pod, _ string, argv []string) (string, string, error) {
		if got := strings.Join(argv[3:], "|"); pod != "alpha-db-2" || got != "sh|kuso_drill_1|app|100|kuso_drill_0" {
			t.Errorf("exec in %s: %s", pod, got)
		}
		return answer, "", nil
	}
	drill := func() error {
		return s.PrepareHADrill(ctx, "kuso", "alpha-db", "kuso_drill_1", "app", 100, []string{"kuso_drill_0"})
	}
	if err := drill(); err != nil {
		t.Fatal(err)
	}
	answer = "NO_ROOM\n"
	if err := drill(); !errors.Is(err, ErrNoRoom) {
		t.Fatalf("no room: %v", err)
	}
}

// What kuso runs inside an HA Postgres for a drill and for a move into one,
// against a database with several extensions only a superuser may create.
func TestHAShells_Docker(t *testing.T) {
	t.Parallel()
	if os.Getenv("KUSO_TEST_DOCKER") == "" {
		t.Skip("docker-backed test: set KUSO_TEST_DOCKER=1 (make test-docker) to run it")
	}
	box := fmt.Sprintf("kuso-hashells-%d", rand.Int64())
	docker := func(args ...string) (string, error) {
		out, err := exec.Command("docker", args...).CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	if out, err := docker("run", "-d", "--name", box, "-e", "POSTGRES_PASSWORD=x", "-e", "POSTGRES_DB=app-db", "postgres:16"); err != nil {
		t.Fatalf("docker run: %v\n%s", err, out)
	}
	t.Cleanup(func() { _, _ = docker("rm", "-fv", box) })
	for i := 0; ; i++ {
		if _, err := docker("exec", box, "pg_isready", "-h", "127.0.0.1"); err == nil {
			break
		}
		if i == 60 {
			t.Fatal("postgres never came up")
		}
		time.Sleep(time.Second)
	}
	must := func(args ...string) string {
		t.Helper()
		out, err := docker(append([]string{"exec", box}, args...)...)
		if err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
		return out
	}
	sql := func(db, q string) string { t.Helper(); return must("psql", "-U", "postgres", "-d", db, "-XqAtc", q) }
	sql("app-db", "CREATE ROLE kuso LOGIN; CREATE EXTENSION pg_stat_statements; CREATE EXTENSION pg_buffercache; CREATE EXTENSION pg_trgm")

	const exts = "SELECT string_agg(extname, ' ' ORDER BY extname) FROM pg_extension WHERE extname <> 'plpgsql'"
	if out := must("sh", "-c", drillPrepareShell, "sh", "kuso_drill_1000000000", "app-db", "0", ""); !strings.HasSuffix(out, "READY") {
		t.Errorf("drill: %s", out)
	}
	if got := sql("kuso_drill_1000000000", exts); got != "pg_buffercache pg_stat_statements" {
		t.Errorf("scratch database has %q", got)
	}
	// A failure leaves no scratch database, and the next drill clears old ones.
	sql("template1", "CREATE EXTENSION pg_buffercache")
	if out, err := docker("exec", box, "sh", "-c", drillPrepareShell, "sh", "kuso_drill_9999999999", "app-db", "0", ""); err == nil {
		t.Errorf("a failed drill passed: %s", out)
	}
	if got := sql("postgres", "SELECT count(*) FROM pg_database WHERE datname LIKE 'kuso_drill%'"); got != "0" {
		t.Errorf("%s scratch databases left", got)
	}

	sql("postgres", "CREATE DATABASE dst TEMPLATE template0")
	list := strings.Fields(must("sh", "-c", haExtensionsShell, "sh", "kuso", "app-db"))
	must(append([]string{"sh", "-c", haCreateExtensionsShell, "sh", "dst"}, list...)...)
	if got := sql("dst", exts); got != "pg_buffercache" {
		t.Errorf("target has %q", got)
	}
	dropped := func() string { t.Helper(); return must("sh", "-c", haDroppedShell, "sh", "kuso", "app-db") }
	if got := dropped(); got != "" {
		t.Errorf("nothing uses it, got %q", got)
	}
	sql("app-db", "CREATE VIEW slow AS SELECT query FROM pg_stat_statements")
	if got := dropped(); got != "pg_stat_statements" {
		t.Errorf("a view uses it, got %q", got)
	}
}
