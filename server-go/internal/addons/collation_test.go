package addons

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/lib/pq"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/kube"
)

// An addon whose image changed the sort order is reported once, again when
// it changes again, and not while its database is down.
func TestCheckCollations(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pod := func(name string, ready corev1.ConditionStatus) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso"}, Status: corev1.PodStatus{Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: ready}}}}
	}
	addon := func(name, kind string) seed {
		return typedSeed(kube.GVRAddons, "KusoAddon", &kube.KusoAddon{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso"}, Spec: kube.KusoAddonSpec{Project: "alpha", Kind: kind}})
	}
	s := fakeService(t, addon("alpha-pg", "postgres"), addon("alpha-down", "postgres"), addon("alpha-redis", "redis"))
	s.Kube.Clientset = kubefake.NewSimpleClientset(pod("alpha-pg-0", corev1.ConditionTrue), pod("alpha-down-0", corev1.ConditionFalse), pod("alpha-redis-0", corev1.ConditionTrue))
	out, execs := "app (2.36 -> 2.41)\n", 0
	s.execFn = func(_ context.Context, _, name, _ string, _ []string) (string, string, error) {
		if execs++; name != "alpha-pg-0" {
			t.Errorf("asked %s", name)
		}
		return out, "", nil
	}
	var warned, clean []string
	check := func() {
		s.checkCollations(ctx, slog.New(slog.NewTextHandler(io.Discard, nil)), func(p, a, d string) { warned = append(warned, p+"/"+a+": "+d) },
			func(_, a string) { clean = append(clean, a) })
	}
	check()
	check()
	if got := strings.Join(warned, "; "); got != "alpha/alpha-pg: app (2.36 -> 2.41)" {
		t.Fatalf("warned %q", got)
	}
	if len(clean) != 0 {
		t.Fatalf("called %v clean while its indexes are stale", clean)
	}
	out = ""
	check()
	if len(clean) != 1 || clean[0] != "alpha-pg" {
		t.Fatalf("clean = %v, want alpha-pg", clean)
	}
	out = "app (2.41 -> 2.44)\n"
	check()
	if len(warned) != 2 || execs != 4 {
		t.Errorf("warned %q, %d execs", warned, execs)
	}
}

// The query against a real server: silent until a recorded version differs.
func TestCollationSQL_RealPG(t *testing.T) {
	t.Parallel()
	dsn := os.Getenv("KUSO_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("KUSO_TEST_PG_DSN not set")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	const name = "kuso_collation_test"
	exec := func(q string) {
		t.Helper()
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec("DROP DATABASE IF EXISTS " + name)
	exec("CREATE DATABASE " + name)
	defer func() { _, _ = db.Exec("DROP DATABASE IF EXISTS " + name) }()
	stale := func() (out []string) {
		t.Helper()
		rows, err := db.Query(collationSQL)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				t.Fatal(err)
			}
			if strings.HasPrefix(s, name+" ") {
				out = append(out, s)
			}
		}
		return out
	}
	if got := stale(); len(got) != 0 {
		t.Errorf("a fresh database: %q", got)
	}
	exec("UPDATE pg_database SET datcollversion = '0.1' WHERE datname = " + pq.QuoteLiteral(name))
	if got := stale(); len(got) != 1 || !strings.Contains(got[0], "0.1 -> ") {
		t.Errorf("a changed collation: %q", got)
	}
}
