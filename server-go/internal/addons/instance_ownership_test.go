package addons

// Postgres-backed tests for instance-shared addon DB ownership. They run
// against a real server (KUSO_TEST_PG_DSN, a superuser DSN) because the
// bugs live in how the provisioner treats databases and roles that
// already exist — a fake can't reproduce that.

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"testing"

	"github.com/lib/pq"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"

	"kuso/server/internal/kube"
)

// instancePGService wires a fake-kube Service to a real admin DSN. Each
// project gets its own execution namespace (kuso-<project>), like a real
// install, so same-named addon CRs in different projects don't collide on
// the kube side and the only shared thing is the Postgres identifier.
func instancePGService(t *testing.T, projects ...string) (*Service, string) {
	t.Helper()
	adminDSN := os.Getenv("KUSO_TEST_PG_DSN")
	if adminDSN == "" {
		t.Skip("KUSO_TEST_PG_DSN not set; skipping postgres-backed test")
	}
	var seeds []seed
	for _, p := range projects {
		seeds = append(seeds, typedSeed(kube.GVRProjects, "KusoProject", &kube.KusoProject{
			ObjectMeta: metav1.ObjectMeta{Name: p, Namespace: "kuso"},
			Spec:       kube.KusoProjectSpec{Namespace: "kuso-" + p, DefaultRepo: &kube.KusoRepoRef{URL: "x"}},
		}))
	}
	s := fakeService(t, seeds...)
	s.Kube.Clientset = kubefake.NewSimpleClientset(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "kuso-instance-shared", Namespace: "kuso"},
		Data:       map[string][]byte{"INSTANCE_ADDON_PG_DSN_ADMIN": []byte(adminDSN)},
	})
	s.NSResolver = kube.NewProjectNamespaceResolver(s.Kube, "kuso")
	return s, adminDSN
}

// uniqueProject returns a fresh project-name prefix so reruns against the
// same server never see a previous run's databases.
func uniqueProject(t *testing.T) string {
	t.Helper()
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return "t" + hex.EncodeToString(b)
}

func dropTestIdent(t *testing.T, adminDSN, ident string) {
	t.Helper()
	t.Cleanup(func() {
		db, err := sql.Open("postgres", adminDSN)
		if err != nil {
			return
		}
		defer db.Close()
		_, _ = db.Exec(`SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()`, ident)
		_, _ = db.Exec(`DROP DATABASE IF EXISTS ` + pq.QuoteIdentifier(ident))
		_, _ = db.Exec(`DROP ROLE IF EXISTS ` + pq.QuoteIdentifier(ident))
	})
}

func connDSN(t *testing.T, s *Service, project, addon string) string {
	t.Helper()
	sec, err := s.Kube.Clientset.CoreV1().Secrets("kuso-"+project).Get(context.Background(), connSecretName(addonCRName(project, addon)), metav1.GetOptions{})
	if err != nil {
		t.Fatalf("conn secret for %s/%s: %v", project, addon, err)
	}
	return string(sec.Data["DIRECT_URL"])
}

func pingDSN(dsn string) error {
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		return err
	}
	defer db.Close()
	return db.Ping()
}

func execAs(t *testing.T, dsn, stmt string) {
	t.Helper()
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(stmt); err != nil {
		t.Fatalf("%s: %v", stmt, err)
	}
}

func adminExec(t *testing.T, adminDSN string, stmts ...string) {
	t.Helper()
	db, err := sql.Open("postgres", adminDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, st := range stmts {
		if _, err := db.Exec(st); err != nil {
			t.Fatalf("%s: %v", st, err)
		}
	}
}

func dbExists(t *testing.T, adminDSN, name string) bool {
	t.Helper()
	db, err := sql.Open("postgres", adminDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM pg_database WHERE datname = $1`, name).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n == 1
}

func instanceAdd(s *Service, project, addon string) error {
	_, err := s.Add(context.Background(), project, CreateAddonRequest{Name: addon, Kind: "postgres", UseInstanceAddon: "pg"})
	return err
}

// ("p", "api-db") and ("p-api", "db") both map to the Postgres identifier
// p_api_db. The second project must be refused instead of adopting the
// first project's database and rotating its role password — even after
// the first project deleted its addon (the DB is kept for reattach, so no
// CR is left to point at it; only the stamp on the DB knows the owner).
func TestInstanceAdd_RefusesDBOwnedByAnotherProject(t *testing.T) {
	t.Parallel()
	p1 := uniqueProject(t)
	p2 := p1 + "-api"
	s, adminDSN := instancePGService(t, p1, p2)
	ident := pgIdentifier(p1, "api-db")
	if ident != pgIdentifier(p2, "db") {
		t.Fatalf("fixture no longer collides: %q vs %q", ident, pgIdentifier(p2, "db"))
	}
	dropTestIdent(t, adminDSN, ident)

	if err := instanceAdd(s, p1, "api-db"); err != nil {
		t.Fatalf("first add: %v", err)
	}
	firstDSN := connDSN(t, s, p1, "api-db")
	if err := s.Delete(context.Background(), p1, "api-db"); err != nil {
		t.Fatalf("delete first addon: %v", err)
	}
	// DB-11: the retained database's credential stops logging in.
	if perr := pingDSN(firstDSN); perr == nil {
		t.Fatal("retained tenant role can still log in after its addon was deleted")
	}

	err := instanceAdd(s, p2, "db")
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("second project's add: got %v, want ErrConflict", err)
	}
	// Re-enable login to check the refused add did not rotate the password.
	adminExec(t, adminDSN, fmt.Sprintf(`ALTER ROLE %s LOGIN`, pq.QuoteIdentifier(ident)))
	if perr := pingDSN(firstDSN); perr != nil {
		t.Errorf("first project's stored credentials stopped working after the refused add: %v", perr)
	}
}

// A legacy database (provisioned before ownership markers existed) with
// another project's live addon CR mapping to it must also be refused.
func TestInstanceAdd_RefusesUnmarkedDBClaimedByAnotherLiveAddon(t *testing.T) {
	t.Parallel()
	p1 := uniqueProject(t)
	p2 := p1 + "-api"
	s, adminDSN := instancePGService(t, p1, p2)
	ident := pgIdentifier(p1, "api-db")
	dropTestIdent(t, adminDSN, ident)
	adminExec(t, adminDSN,
		`CREATE DATABASE `+pq.QuoteIdentifier(ident),
		`CREATE ROLE `+pq.QuoteIdentifier(ident)+` WITH LOGIN PASSWORD 'legacy'`)
	dyn := s.Kube.Dynamic.(*dynamicfake.FakeDynamicClient)
	legacy := typedSeed(kube.GVRAddons, "KusoAddon", &kube.KusoAddon{
		ObjectMeta: metav1.ObjectMeta{Name: p1 + "-api-db", Namespace: "kuso-" + p1,
			Labels: map[string]string{kube.LabelProject: p1, "kuso.sislelabs.com/addon": "api-db"}},
		Spec: kube.KusoAddonSpec{Project: p1, Kind: "postgres", UseInstanceAddon: "pg"},
	})
	if err := dyn.Tracker().Create(kube.GVRAddons, legacy.obj, "kuso-"+p1); err != nil {
		t.Fatal(err)
	}

	if err := instanceAdd(s, p2, "db"); !errors.Is(err, ErrConflict) {
		t.Fatalf("add over a legacy DB another live addon owns: got %v, want ErrConflict", err)
	}
	u, _ := url.Parse(adminDSN)
	u.User = url.UserPassword(ident, "legacy")
	u.Path = "/" + ident
	if err := pingDSN(u.String()); err != nil {
		t.Errorf("legacy owner's password was rotated by the refused add: %v", err)
	}
}

// The intended "delete keeps the DB, re-add reattaches" flow, for both a
// DB this code provisioned and a legacy unmarked one nobody else claims.
func TestInstanceAdd_ReattachesOwnKeptDB(t *testing.T) {
	t.Parallel()
	for _, legacy := range []bool{false, true} {
		t.Run(fmt.Sprintf("legacy=%v", legacy), func(t *testing.T) {
			p := uniqueProject(t)
			s, adminDSN := instancePGService(t, p)
			ident := pgIdentifier(p, "db")
			dropTestIdent(t, adminDSN, ident)
			if legacy {
				adminExec(t, adminDSN,
					`CREATE DATABASE `+pq.QuoteIdentifier(ident),
					`CREATE ROLE `+pq.QuoteIdentifier(ident)+` WITH LOGIN PASSWORD 'legacy'`)
			} else if err := instanceAdd(s, p, "db"); err != nil {
				t.Fatalf("first add: %v", err)
			} else {
				execAs(t, connDSN(t, s, p, "db"), `CREATE TABLE keep (v text); INSERT INTO keep VALUES ('data')`)
				if err := s.Delete(context.Background(), p, "db"); err != nil {
					t.Fatalf("delete: %v", err)
				}
			}
			if err := instanceAdd(s, p, "db"); err != nil {
				t.Fatalf("re-add of own kept DB: %v", err)
			}
			if err := s.ResyncInstanceAddon(context.Background(), p, "db"); err != nil {
				t.Fatalf("resync: %v", err)
			}
			if !legacy {
				execAs(t, connDSN(t, s, p, "db"), `SELECT v FROM keep`)
			}
		})
	}
}

// Every instance DB on a pre-upgrade cluster is unmarked and has its own
// live CR. Resync (and the first stamp) must adopt it, not see its own CR
// as a competing owner.
func TestInstanceResync_AdoptsOwnUnmarkedLiveDB(t *testing.T) {
	t.Parallel()
	p := uniqueProject(t)
	s, adminDSN := instancePGService(t, p)
	ident := pgIdentifier(p, "db")
	dropTestIdent(t, adminDSN, ident)
	adminExec(t, adminDSN,
		`CREATE DATABASE `+pq.QuoteIdentifier(ident),
		`CREATE ROLE `+pq.QuoteIdentifier(ident)+` WITH LOGIN PASSWORD 'legacy'`)
	own := typedSeed(kube.GVRAddons, "KusoAddon", &kube.KusoAddon{
		ObjectMeta: metav1.ObjectMeta{Name: p + "-db", Namespace: "kuso-" + p,
			Labels: map[string]string{kube.LabelProject: p, "kuso.sislelabs.com/addon": "db"}},
		Spec: kube.KusoAddonSpec{Project: p, Kind: "postgres", UseInstanceAddon: "pg"},
	})
	if err := s.Kube.Dynamic.(*dynamicfake.FakeDynamicClient).Tracker().Create(kube.GVRAddons, own.obj, "kuso-"+p); err != nil {
		t.Fatal(err)
	}
	if err := s.ResyncInstanceAddon(context.Background(), p, "db"); err != nil {
		t.Fatalf("resync of own unmarked DB: %v", err)
	}
	execAs(t, connDSN(t, s, p, "db"), `SELECT 1`)
}

func failAddonCreates(s *Service) {
	s.Kube.Dynamic.(*dynamicfake.FakeDynamicClient).PrependReactor("create", "kusoaddons", func(ktesting.Action) (bool, runtime.Object, error) {
		return true, nil, fmt.Errorf("admission webhook timeout")
	})
}

// Delete keeps a project's own instance DB so a re-add reattaches. If that
// re-add's CR create fails, the rollback must not drop the kept database:
// this call didn't create it.
func TestInstanceAdd_FailedReaddKeepsRetainedDB(t *testing.T) {
	t.Parallel()
	p := uniqueProject(t)
	s, adminDSN := instancePGService(t, p)
	ident := pgIdentifier(p, "db")
	dropTestIdent(t, adminDSN, ident)
	if err := instanceAdd(s, p, "db"); err != nil {
		t.Fatalf("first add: %v", err)
	}
	execAs(t, connDSN(t, s, p, "db"), `CREATE TABLE keep (v text)`)
	if err := s.Delete(context.Background(), p, "db"); err != nil {
		t.Fatalf("delete: %v", err)
	}

	failAddonCreates(s)
	if err := instanceAdd(s, p, "db"); err == nil {
		t.Fatal("re-add succeeded, want the create failure")
	}
	if !dbExists(t, adminDSN, ident) {
		t.Fatal("failed re-add dropped the retained database")
	}
}

// The rollback still cleans up a database the failed add itself created.
func TestInstanceAdd_FailedFreshAddDropsItsOwnDB(t *testing.T) {
	t.Parallel()
	p := uniqueProject(t)
	s, adminDSN := instancePGService(t, p)
	ident := pgIdentifier(p, "db")
	dropTestIdent(t, adminDSN, ident)

	failAddonCreates(s)
	if err := instanceAdd(s, p, "db"); err == nil {
		t.Fatal("add succeeded, want the create failure")
	}
	if dbExists(t, adminDSN, ident) {
		t.Fatal("failed fresh add left its database behind")
	}
}

// Tearing down an env clone drops the database its name maps to. When that
// identifier belongs to another project's addon (p/"api-db" and p-api/"db"
// both map to p_api_db), the drop must refuse rather than destroy the other
// project's data.
func TestInstanceCleanup_KeepsDBOwnedByAnotherProject(t *testing.T) {
	t.Parallel()
	p1 := uniqueProject(t)
	p2 := p1 + "-api"
	s, adminDSN := instancePGService(t, p1, p2)
	ident := pgIdentifier(p1, "api-db")
	dropTestIdent(t, adminDSN, ident)

	if err := instanceAdd(s, p1, "api-db"); err != nil {
		t.Fatalf("first add: %v", err)
	}
	dyn := s.Kube.Dynamic.(*dynamicfake.FakeDynamicClient)
	clone := typedSeed(kube.GVRAddons, "KusoAddon", &kube.KusoAddon{
		ObjectMeta: metav1.ObjectMeta{Name: p2 + "-db", Namespace: "kuso-" + p2,
			Labels: map[string]string{kube.LabelProject: p2, kube.LabelEnv: "staging"}},
		Spec: kube.KusoAddonSpec{Project: p2, Kind: "postgres", UseInstanceAddon: "pg"},
	})
	if err := dyn.Tracker().Create(kube.GVRAddons, clone.obj, "kuso-"+p2); err != nil {
		t.Fatal(err)
	}

	_ = s.CleanupInstanceAddon(context.Background(), p2, "db")
	if !dbExists(t, adminDSN, ident) {
		t.Fatalf("cleanup of %s/db dropped %s, which belongs to %s/api-db", p2, ident, p1)
	}
}

// resync-instance re-ran the provisioner, which rotated the role password.
// Running pods keep the old DATABASE_URL until restarted, so every healthy
// addon's next new connection failed auth.
func TestResyncInstanceAddon_KeepsWorkingCredentials(t *testing.T) {
	t.Parallel()
	p := uniqueProject(t)
	s, adminDSN := instancePGService(t, p)
	dropTestIdent(t, adminDSN, pgIdentifier(p, "db"))
	if err := instanceAdd(s, p, "db"); err != nil {
		t.Fatalf("add: %v", err)
	}
	before := connDSN(t, s, p, "db")
	if err := s.ResyncInstanceAddon(context.Background(), p, "db"); err != nil {
		t.Fatalf("resync: %v", err)
	}
	if err := pingDSN(before); err != nil {
		t.Fatalf("credentials a running pod holds stopped working after resync: %v", err)
	}
	if after := connDSN(t, s, p, "db"); after != before {
		t.Errorf("conn DSN changed on resync of a healthy addon:\n before %s\n after  %s", before, after)
	}
}

// DB-2: resync must keep a tenant's pooled/direct mode. Re-deriving it
// flipped pooled tenants to direct and restarted every consumer.
func TestResyncInstanceAddon_KeepsPoolingMode(t *testing.T) {
	t.Parallel()
	p := uniqueProject(t)
	s, adminDSN := instancePGService(t, p)
	dropTestIdent(t, adminDSN, pgIdentifier(p, "db"))
	if err := instanceAdd(s, p, "db"); err != nil {
		t.Fatalf("add: %v", err)
	}
	ctx := context.Background()
	ns, name := "kuso-"+p, connSecretName(addonCRName(p, "db"))
	sec, err := s.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	pooled, err := instanceAddonConnData(string(sec.Data["DIRECT_URL"]), string(sec.Data["POSTGRES_PASSWORD"]), true, "kuso")
	if err != nil {
		t.Fatal(err)
	}
	sec.Data = pooled
	if _, err := s.Kube.Clientset.CoreV1().Secrets(ns).Update(ctx, sec, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := s.ResyncInstanceAddon(ctx, p, "db"); err != nil {
		t.Fatalf("resync: %v", err)
	}
	after := s.connSecretData(ctx, ns, name)
	if got, want := string(after["DATABASE_URL"]), string(pooled["DATABASE_URL"]); got != want {
		t.Errorf("resync moved a pooled tenant: DATABASE_URL = %q, want %q", got, want)
	}
}
