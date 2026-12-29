package vulnscan

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/kube"
)

// adminConsole is a database/sql driver that records what it is sent.
type adminConsole struct {
	mu    sync.Mutex
	sent  []string
	err   error
	onCmd func(string)
}

func (a *adminConsole) Connect(context.Context) (driver.Conn, error) { return adminConn{a}, nil }
func (a *adminConsole) Driver() driver.Driver                        { return nil }

type adminConn struct{ a *adminConsole }

func (c adminConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (c adminConn) Close() error                        { return nil }
func (c adminConn) Begin() (driver.Tx, error)           { return nil, errors.New("unused") }
func (c adminConn) ExecContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Result, error) {
	c.a.mu.Lock()
	c.a.sent = append(c.a.sent, q)
	c.a.mu.Unlock()
	if c.a.onCmd != nil {
		c.a.onCmd(q)
	}
	return driver.RowsAffected(0), c.a.err
}

func (a *adminConsole) control() *pgControl { return &pgControl{pooler: sql.OpenDB(a)} }

// PAUSE is PgBouncer state and outlives kuso-server; RESUME used to live
// only in the rollout's goroutine.
func TestResumeStranded(t *testing.T) {
	t.Parallel()
	d := openDB(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 8, 3, 0, 0, 0, time.UTC)
	console := &adminConsole{}
	a := testAddon()
	u := &AddonUpdater{
		DB: d, Addons: &fakeAddons{addons: []kube.KusoAddon{a}}, Now: func() time.Time { return now },
		OpenPG: func(context.Context, kube.KusoAddon) *pgControl { return console.control() },
	}
	pausedAt := now
	u.saveOne(ctx, a, AddonUpdateState{Image: "postgres:16", Status: UpdateUpdating, StartedAt: &pausedAt, PausedAt: &pausedAt})
	recorded := func() bool {
		st, err := AddonUpdateStateFor(ctx, d, a)
		if err != nil || st == nil {
			t.Fatalf("state: %v %v", st, err)
		}
		return st.PausedAt != nil
	}

	now = pausedAt.Add(pauseStranded - time.Second)
	if err := u.ResumeStranded(ctx); err != nil || len(console.sent) != 0 || !recorded() {
		t.Fatalf("a live rollout's pause was resumed: %v %v", err, console.sent)
	}
	now = pausedAt.Add(pauseStranded)
	console.err = errors.New("connection refused")
	if err := u.ResumeStranded(ctx); err != nil || !recorded() {
		t.Fatalf("a failed RESUME dropped the record: %v", err)
	}
	console.err, console.sent = nil, nil
	if err := u.ResumeStranded(ctx); err != nil {
		t.Fatal(err)
	}
	if len(console.sent) != 1 || console.sent[0] != "RESUME" || recorded() {
		t.Fatalf("sent %v, still recorded %v; want one RESUME and the record cleared", console.sent, recorded())
	}
	if err := u.ResumeStranded(ctx); err != nil || len(console.sent) != 1 {
		t.Fatalf("resumed twice: %v %v", err, console.sent)
	}
}

func TestRolloutRecordsPauseBeforePausing(t *testing.T) {
	t.Parallel()
	d := openDB(t)
	ctx := context.Background()
	a := testAddon()
	old := addonPod("shop-db-0", "StatefulSet", "postgres:16", oldDigest, nil)
	old.UID, old.Spec.NodeName = "old", ""
	cs := fake.NewSimpleClientset() // the old pod is already gone: terminating
	console := &adminConsole{}
	recordedAtPause := false
	console.onCmd = func(q string) {
		if q == "PAUSE" {
			st, _ := AddonUpdateStateFor(ctx, d, a)
			recordedAtPause = st != nil && st.PausedAt != nil
		}
	}
	u := &AddonUpdater{
		DB: d, Addons: &fakeAddons{addons: []kube.KusoAddon{a}},
		Cluster: fakeCluster{pods: []corev1.Pod{old}}, Kube: cs, Namespace: metav1.NamespaceDefault,
		PollEvery: time.Millisecond, RolloutWait: -1,
		OpenPG: func(context.Context, kube.KusoAddon) *pgControl { return console.control() },
	}
	started := time.Now()
	u.rollout(a, AddonUpdateState{Image: "postgres:16", Latest: newDigest, Status: UpdateUpdating, StartedAt: &started}, nil)
	if !recordedAtPause {
		t.Error("the pause was not recorded before PAUSE was sent")
	}
	st, err := AddonUpdateStateFor(ctx, d, a)
	if err != nil || st == nil || st.PausedAt != nil {
		t.Errorf("state after the rollout = %+v, %v; want the pause cleared", st, err)
	}
}
