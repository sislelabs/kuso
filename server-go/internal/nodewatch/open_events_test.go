package nodewatch

import (
	"context"
	"os"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/db"
	"kuso/server/internal/kube"
	"kuso/server/internal/notify"
)

type feedWorld struct {
	t  *testing.T
	d  *db.DB
	cs *kubefake.Clientset
	w  *Watcher
}

func newFeedWorld(t *testing.T, nodes ...*corev1.Node) *feedWorld {
	t.Helper()
	dsn := os.Getenv("KUSO_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("KUSO_TEST_PG_DSN not set")
	}
	d, err := db.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if _, err := d.Exec(`TRUNCATE "NotificationEvent", "NotificationOutbox", "Notification" RESTART IDENTITY CASCADE`); err != nil {
		t.Fatal(err)
	}
	if err := d.CreateNotification(context.Background(), &db.Notification{ID: "ops", Name: "ops", Enabled: true, Type: "webhook",
		Config: map[string]any{"url": "https://hooks.example.com/x"}}); err != nil {
		t.Fatal(err)
	}
	f := &feedWorld{t: t, d: d, cs: kubefake.NewSimpleClientset()}
	for _, n := range nodes {
		f.set(n)
	}
	f.restart()
	return f
}

// restart is a new leader: only the cluster and the database remain.
func (f *feedWorld) restart() {
	f.w = &Watcher{Kube: &kube.Client{Clientset: f.cs}, Notify: notify.New(f.d, slogDiscard(), 0), Logger: slogDiscard(),
		notReadySince: map[string]time.Time{}, alerted: map[string]struct{}{}}
}

func (f *feedWorld) set(n *corev1.Node) {
	f.t.Helper()
	old, err := f.cs.CoreV1().Nodes().Get(context.Background(), n.Name, metav1.GetOptions{})
	if err != nil {
		_, err = f.cs.CoreV1().Nodes().Create(context.Background(), n, metav1.CreateOptions{})
	} else {
		old.Status = n.Status
		_, err = f.cs.CoreV1().Nodes().Update(context.Background(), old, metav1.UpdateOptions{})
	}
	if err != nil {
		f.t.Fatal(err)
	}
}

func (f *feedWorld) want(when string, open, messages int) {
	f.t.Helper()
	rows, err := f.d.ListAllOpenNotificationEvents(context.Background())
	if err != nil {
		f.t.Fatal(err)
	}
	var sent int
	if err := f.d.QueryRow(`SELECT count(*) FROM "NotificationOutbox"`).Scan(&sent); err != nil {
		f.t.Fatal(err)
	}
	if len(rows) != open || sent != messages {
		f.t.Fatalf("%s: %d open and %d messages, want %d and %d", when, len(rows), sent, open, messages)
	}
}

func (f *feedWorld) outage(on bool) { f.lose("NotificationOutbox", on) }

func (f *feedWorld) lose(table string, on bool) {
	f.t.Helper()
	from, to := table, table+"Gone"
	if !on {
		from, to = to, from
	}
	if _, err := f.d.Exec(`ALTER TABLE "` + from + `" RENAME TO "` + to + `"`); err != nil {
		f.t.Fatal(err)
	}
}

func overdue() map[string]string {
	return map[string]string{NotReadySinceAnnotation: time.Now().Add(-10 * time.Minute).UTC().Format(time.RFC3339)}
}

func TestTick_PageAndAllClearSurviveAFailedWriteAndARestart(t *testing.T) {
	ctx := context.Background()
	for _, restart := range []bool{false, true} {
		f := newFeedWorld(t, readyNode("a", false, nil), notReadyNode("b", false, overdue()))
		f.outage(true)
		f.w.tick(ctx)
		f.outage(false)
		if restart {
			f.restart()
		}
		f.w.tick(ctx)
		f.w.tick(ctx)
		f.want("page after the outage", 1, 1)

		f.set(readyNode("b", false, nil))
		f.outage(true)
		f.w.tick(ctx)
		f.outage(false)
		if restart {
			f.restart()
		}
		f.w.tick(ctx)
		f.w.tick(ctx)
		f.want("all-clear after the outage", 0, 2)
	}
}

func TestTick_PagesOnceADatabaseThatWasDownIsBack(t *testing.T) {
	ctx := context.Background()
	f := newFeedWorld(t, readyNode("a", false, nil), notReadyNode("b", false, overdue()))
	f.lose("NotificationEvent", true)
	f.w.tick(ctx)
	f.w.tick(ctx)
	f.lose("NotificationEvent", false)
	f.w.tick(ctx)
	f.want("page after the outage", 1, 1)
}

func TestTick_DeletedNodeClosesItsPage(t *testing.T) {
	ctx := context.Background()
	f := newFeedWorld(t, readyNode("a", false, nil), notReadyNode("b", false, overdue()))
	f.w.tick(ctx)
	f.w.tick(ctx)
	f.want("page", 1, 1)
	if err := f.cs.CoreV1().Nodes().Delete(ctx, "b", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	f.restart()
	f.w.tick(ctx)
	f.w.tick(ctx)
	f.want("node removed", 0, 2)
}

// What an older server left open closes without a message to anyone.
func TestTick_OldOpenEventsCloseSilently(t *testing.T) {
	f := newFeedWorld(t, readyNode("a", false, nil))
	for _, n := range []string{"a", "gone"} {
		if err := f.d.InsertNotificationEvent(context.Background(), db.NotificationEvent{Type: string(notify.EventNodeUnreachable), Severity: "error",
			Title: n, Extra: map[string]string{"node": n}}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.d.Exec(`UPDATE "NotificationEvent" SET "createdAt" = "createdAt" - INTERVAL '3 days'`); err != nil {
		t.Fatal(err)
	}
	f.w.tick(context.Background())
	f.want("upgrade", 0, 0)
}
