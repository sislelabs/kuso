package addonop

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/kube"
	"kuso/server/internal/kube/kubetest"
)

const ns = "kuso-shop"

func addon(name string, anns map[string]string) kube.KusoAddon {
	return kube.KusoAddon{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Annotations: anns, Labels: map[string]string{kube.LabelProject: "shop"}, CreationTimestamp: metav1.Now()},
		Spec:       kube.KusoAddonSpec{Project: "shop", Kind: "postgres"},
	}
}

func job(name string, labels map[string]string, mod ...func(*batchv1.Job)) *batchv1.Job {
	if labels == nil {
		labels = map[string]string{}
	}
	labels[kube.LabelProject] = "shop"
	j := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: labels}}
	for _, m := range mod {
		m(j)
	}
	return j
}

func guard(addons []kube.KusoAddon, objs ...runtime.Object) (Guard, *fake.Clientset) {
	cs := fake.NewClientset(objs...)
	kubetest.Strict(cs)
	return Guard{Clientset: cs, Addons: List(addons)}, cs
}

func ownedBy(kind, name string) func(*batchv1.Job) {
	return func(j *batchv1.Job) { j.OwnerReferences = []metav1.OwnerReference{{Kind: kind, Name: name}} }
}

func mounting(secret string) func(*batchv1.Job) {
	return func(j *batchv1.Job) {
		j.Spec.Template.Spec.Containers = []corev1.Container{{EnvFrom: []corev1.EnvFromSource{{
			SecretRef: &corev1.SecretEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: secret}}}}}}
	}
}

func lockHeld(op Op) *corev1.Secret {
	return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "shop-db" + LockSuffix, Namespace: ns,
		Labels:      map[string]string{lockLabel: "true"},
		Annotations: map[string]string{annOp: string(op), annUntil: time.Now().Add(time.Minute).UTC().Format(time.RFC3339Nano)}}}
}

// running is one way each operation shows while it runs.
var running = []struct {
	col    string
	op     Op
	addons []kube.KusoAddon
	objs   []runtime.Object
}{
	{"rot", Rotate, nil, []runtime.Object{lockHeld(Rotate)}},
	{"res", Restore, nil, []runtime.Object{job("r", map[string]string{labelRole: "restore", labelDest: "shop-db"})}},
	{"bak", Backup, nil, []runtime.Object{job("b", nil, ownedBy("CronJob", "shop-db-backup"))}},
	{"cpy", Copy, []kube.KusoAddon{addon("shop-db17", map[string]string{kube.AnnotationPGUpgrade: `{"phase":"copying","source":"shop-db"}`})}, nil},
	{"swi", Switch, []kube.KusoAddon{addon("shop-db17", map[string]string{kube.AnnotationPGUpgrade: `{"phase":"final-copying","source":"shop-db"}`})}, nil},
	{"img", Image, nil, []runtime.Object{lockHeld(Image)}},
	{"mig", Migrate, nil, []runtime.Object{job("m", map[string]string{labelRole: "release"}, mounting("shop-db-conn"))}},
	{"del", Delete, nil, []runtime.Object{lockHeld(Delete)}},
	{"cre", Create, nil, []runtime.Object{lockHeld(Create)}},
}

// matrix: a row may (o) or may not (x) start while a column runs.
const matrix = `
                              rot res bak cpy swi img mig del cre
credential change              x   x   x   x   x   x   x   x   x
restore                        x   x   x   x   x   x   x   x   x
backup                         x   x   o   o   x   x   o   x   x
upgrade copy                   x   x   o   x   x   x   x   x   x
upgrade switch                 x   x   x   x   x   x   x   x   x
upgrade rollback               x   x   x   o   o   x   x   x   x
image update                   x   x   x   x   x   x   x   x   x
point-in-time recovery change  x   x   o   o   x   x   o   x   x
change that restarts it        x   x   x   x   x   x   x   x   x
restart                        x   x   o   x   x   x   o   x   x
create                         x   x   o   o   o   x   o   x   x
delete                         x   x   o   o   x   x   o   x   x
delete with its data           x   o   o   o   x   x   o   x   x
migration                      x   x   o   o   x   x   o   x   x
`

func TestMatrix(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	lines := strings.Split(strings.Trim(matrix, "\n"), "\n")
	cols := strings.Fields(lines[0])
	seen := map[Op]bool{}
	for _, line := range lines[1:] {
		f := strings.Fields(line)
		op, cells := Op(strings.Join(f[:len(f)-len(cols)], " ")), f[len(f)-len(cols):]
		if _, ok := blockedBy[op]; !ok {
			t.Fatalf("unknown operation %q", op)
		}
		seen[op] = true
		for i, r := range running {
			if cols[i] != r.col {
				t.Fatalf("column %d is %s, want %s", i, cols[i], r.col)
			}
			g, _ := guard(append([]kube.KusoAddon{addon("shop-db", nil)}, r.addons...), r.objs...)
			l, err := g.Begin(ctx, ns, "shop-db", op, StartTTL)
			if err != nil && !errors.Is(err, ErrBusy) {
				t.Fatal(err)
			}
			if allowed := err == nil; allowed != (cells[i] == "o") {
				t.Errorf("%s while %s: err = %v, want %s", op, r.op, err, cells[i])
			}
			// A refused start leaves no lock of its own.
			if err != nil && (r.op == Restore || r.op == Copy) {
				if l, err := g.Lock(ctx, ns, "shop-db", Backup, StartTTL); err != nil {
					t.Errorf("lock left after a refused %s: %v", op, err)
				} else {
					l.Release(ctx)
				}
			}
			l.Release(ctx)
		}
	}
	for op := range blockedBy {
		if !seen[op] {
			t.Errorf("%s has no row", op)
		}
	}
}

func TestRunning(t *testing.T) {
	t.Parallel()
	done := func(j *batchv1.Job) {
		j.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobFailed, Status: corev1.ConditionTrue}}
	}
	foreign := func(j *batchv1.Job) { j.Labels[kube.LabelProject] = "other" }
	for _, tc := range []struct {
		name string
		job  *batchv1.Job
		want Op
	}{
		{"restore by the label", job("j", map[string]string{labelRole: "restore", labelDest: "shop-db"}), Restore},
		{"restore by the old alias", job("j", map[string]string{labelRole: "restore", labelAddon: "db"}), Restore},
		{"alias of another project", job("j", map[string]string{labelRole: "restore", labelAddon: "db"}, foreign), ""},
		{"restore into another addon", job("j", map[string]string{labelRole: "restore", labelDest: "shop-x", labelAddon: "db"}), ""},
		{"finished", job("j", map[string]string{labelRole: "restore", labelDest: "shop-db"}, done), ""},
		{"drill", job("j", map[string]string{labelRole: "restore-drill", labelAddon: "shop-db"}), ""},
		{"pre-deploy snapshot", job("j", map[string]string{labelRole: "snapshot", labelAddon: "db"}), Backup},
		{"upgrade source", job("j", map[string]string{labelRole: "addon-upgrade", labelSource: "shop-db"}), Copy},
		{"upgrade target", job("j", map[string]string{labelRole: "addon-upgrade"}, ownedBy("KusoAddon", "shop-db")), Copy},
		{"preview seeded from it", job("j", map[string]string{labelRole: "preview-seed", labelSource: "db", labelClone: "db-pr-1"}), Backup},
		{"preview seeded into it", job("j", map[string]string{labelRole: "preview-seed", labelSource: "x", labelClone: "db"}), Restore},
		{"migration elsewhere", job("j", map[string]string{labelRole: "release"}, mounting("shop-x-conn")), ""},
		{"an app's own job", job("j", nil, mounting("shop-db-conn")), ""},
	} {
		g, _ := guard([]kube.KusoAddon{addon("shop-db", nil)}, tc.job)
		got, err := g.Running(context.Background(), ns, "shop-db")
		if err != nil {
			t.Fatal(err)
		}
		if (len(got) > 0) != (tc.want != "") || (len(got) == 1 && got[0].Op != tc.want) {
			t.Errorf("%s: %v, want %q", tc.name, got, tc.want)
		}
	}
}

// A database on the shared server and the server hold each other up.
func TestRunning_SharedServer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	server := kube.KusoAddon{ObjectMeta: metav1.ObjectMeta{Name: "kuso-instance-pg", Namespace: "kuso"}, Spec: kube.KusoAddonSpec{Project: "kuso-instance", Kind: "postgres"}}
	tenant := addon("shop-db", nil)
	tenant.Spec.UseInstanceAddon = "pg"
	g, cs := guard([]kube.KusoAddon{server, tenant}, job("r", map[string]string{labelRole: "restore", labelDest: "shop-db"}))
	if _, err := g.Begin(ctx, "kuso", server.Name, Image, StartTTL); !errors.Is(err, ErrBusy) {
		t.Errorf("image update of the server during a tenant's restore: %v", err)
	}
	if err := cs.BatchV1().Jobs(ns).Delete(ctx, "r", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	l, err := g.Begin(ctx, "kuso", server.Name, Image, StartTTL)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.Begin(ctx, ns, "shop-db", Restore, StartTTL); !errors.Is(err, ErrBusy) {
		t.Errorf("tenant restore during the server's image update: %v", err)
	}
	l.Release(ctx)
	if _, err := g.Begin(ctx, ns, "shop-db", Restore, StartTTL); err != nil {
		t.Error(err)
	}
}

func TestRunning_PITRRestore(t *testing.T) {
	t.Parallel()
	a := addon("shop-db", nil)
	a.Spec.RestoreFrom = &kube.KusoAddonRestoreFrom{SourceAddon: "shop-old"}
	g, _ := guard([]kube.KusoAddon{a})
	if _, err := g.Begin(context.Background(), ns, "shop-db", Rotate, StartTTL); !errors.Is(err, ErrBusy) {
		t.Errorf("password change of a copy still being restored: %v", err)
	}
}

func TestLock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	g, cs := guard(nil)
	first, err := g.Lock(ctx, ns, "shop-db", Restore, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.Lock(ctx, ns, "shop-db", Backup, time.Minute); !errors.Is(err, ErrBusy) {
		t.Fatalf("second holder: %v", err)
	}
	inner, err := g.Lock(first.Holding(ctx), ns, "shop-db", Create, time.Minute)
	if err != nil {
		t.Fatalf("part of the same operation: %v", err)
	}
	inner.Release(ctx)
	if _, err := g.Lock(ctx, ns, "shop-db", Backup, time.Minute); !errors.Is(err, ErrBusy) {
		t.Fatal("the inner release gave the outer lock back")
	}
	// A dead holder's runs out, and its late release doesn't hit the next one.
	sec, _ := cs.CoreV1().Secrets(ns).Get(ctx, "shop-db"+LockSuffix, metav1.GetOptions{})
	sec.Annotations[annUntil] = time.Now().Add(-time.Second).UTC().Format(time.RFC3339Nano)
	if _, err := cs.CoreV1().Secrets(ns).Update(ctx, sec, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	second, err := g.Lock(ctx, ns, "shop-db", Backup, time.Minute)
	if err != nil {
		t.Fatalf("take over: %v", err)
	}
	first.Release(ctx)
	if _, err := g.Lock(ctx, ns, "shop-db", Copy, time.Minute); !errors.Is(err, ErrBusy) {
		t.Fatal("the first holder released the second's lock")
	}
	second.Release(ctx)
	if _, err := g.Lock(ctx, ns, "shop-db", Copy, time.Minute); err != nil {
		t.Fatal(err)
	}
	(*Lock)(nil).Release(ctx)
}

func TestJobName(t *testing.T) {
	t.Parallel()
	at := time.Unix(1700000000, 0)
	if got := JobName("shop-db", "snapshot", at); got != "shop-db-snapshot-1700000000" {
		t.Error(got)
	}
	a, b := JobName(strings.Repeat("x", 52)+"a", "snapshot", at), JobName(strings.Repeat("x", 52)+"b", "snapshot", at)
	if len(a) > 63 || a == b {
		t.Errorf("%q %q", a, b)
	}
}

// A long operation holds its lock for as long as its server lives.
func TestLock_AbandonIsFound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	g, _ := guard(nil)
	l, err := g.Lock(ctx, ns, "shop-db", Restore, KeepTTL)
	if err != nil {
		t.Fatal(err)
	}
	kept, stop := l.Keep(ctx)
	if gone, _ := g.Abandoned(ctx, ns, "shop-db", Restore); gone {
		t.Fatal("a held lock counts as abandoned")
	}
	if err := l.setUntil(ctx, time.Now().Add(KeepTTL)); err != nil {
		t.Fatalf("renew: %v", err)
	}
	stop()
	if kept.Err() == nil {
		t.Error("the context outlived the lock")
	}
	l.Abandon(ctx)
	if gone, err := g.Abandoned(ctx, ns, "shop-db", Restore); !gone || err != nil {
		t.Errorf("abandoned = %t, %v", gone, err)
	}
	if gone, _ := g.Abandoned(ctx, ns, "shop-db", Image); gone {
		t.Error("abandoned as another operation")
	}
	again, err := g.Lock(ctx, ns, "shop-db", Restore, KeepTTL)
	if err != nil {
		t.Fatal(err)
	}
	again.Release(ctx)
	if gone, _ := g.Abandoned(ctx, ns, "shop-db", Restore); gone {
		t.Error("a finished one counts as abandoned")
	}
}
