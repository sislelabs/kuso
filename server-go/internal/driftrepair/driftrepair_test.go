package driftrepair

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/addonop"
	"kuso/server/internal/db"
	"kuso/server/internal/helmrelease"
	"kuso/server/internal/kube"
	"kuso/server/internal/notify"
)

type emitted []notify.Event

func (e *emitted) EmitDurable(ev notify.Event) error {
	*e = append(*e, ev)
	return nil
}

type world struct {
	t    *testing.T
	w    *Watcher
	cs   *kubefake.Clientset
	now  time.Time
	have map[string]bool // "deployments ns/name"
	sent emitted
	fail map[string]bool
}

type down struct{}

func (down) EmitDurable(notify.Event) error { return errors.New("database is down") }

func TestPass_AlertAndAllClearSurviveAFailedWrite(t *testing.T) {
	t.Parallel()
	x := newWorld(t, cr("KusoEnvironment", "alpha-web-production"))
	x.deploy("alpha-web-production", "kusoenvironment", 1, doc("apps/v1", "Deployment", "alpha-web-production"))
	up := x.w.Notify
	x.w.Notify = down{}
	for range 10 {
		x.pass(Interval)
	}
	x.w.Notify = up
	x.pass(Interval)
	if len(x.sent) != 1 || x.sent[0].Type != notify.EventAlertFired {
		t.Fatalf("sent = %+v, want the alert once the write works", x.sent)
	}
	x.have["deployments kuso/alpha-web-production"] = true
	x.w.Notify = down{}
	x.pass(Interval)
	x.w.Notify = up
	x.pass(Interval)
	x.pass(Interval)
	if len(x.sent) != 2 || x.sent[1].Extra["state"] != "resolved" {
		t.Fatalf("sent = %+v, want one all-clear", x.sent)
	}
}

func newWorld(t *testing.T, crs ...*unstructured.Unstructured) *world {
	t.Helper()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRProjects: "KusoProjectList", kube.GVRServices: "KusoServiceList", kube.GVREnvironments: "KusoEnvironmentList",
		kube.GVRAddons: "KusoAddonList", kube.GVRCrons: "KusoCronList",
	})
	x := &world{t: t, cs: kubefake.NewSimpleClientset(), now: time.Now(), have: map[string]bool{}, fail: map[string]bool{}}
	for _, cr := range crs {
		gvr := kube.GVREnvironments
		if cr.GetKind() == "KusoAddon" {
			gvr = kube.GVRAddons
		}
		if err := dyn.Tracker().Create(gvr, cr, "kuso"); err != nil {
			t.Fatal(err)
		}
	}
	x.w = &Watcher{Kube: &kube.Client{Dynamic: dyn, Clientset: x.cs}, Notify: &x.sent, Logger: slog.New(slog.DiscardHandler),
		Now: func() time.Time { return x.now }}
	x.w.List = func(ctx context.Context, gvr schema.GroupVersionResource, opts metav1.ListOptions) ([]metav1.PartialObjectMetadata, error) {
		if x.fail[gvr.Resource] {
			return nil, errors.New("forbidden")
		}
		var out []metav1.PartialObjectMetadata
		if gvr == secretsGVR {
			l, err := x.cs.CoreV1().Secrets("").List(ctx, metav1.ListOptions{LabelSelector: opts.LabelSelector})
			if err != nil {
				return nil, err
			}
			for _, s := range l.Items {
				out = append(out, metav1.PartialObjectMetadata{ObjectMeta: s.ObjectMeta})
			}
			return out, nil
		}
		for k := range x.have {
			if res, id, _ := strings.Cut(k, " "); res == gvr.Resource {
				ns, name, _ := strings.Cut(id, "/")
				out = append(out, metav1.PartialObjectMetadata{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}})
			}
		}
		return out, nil
	}
	return x
}

func cr(kind, name string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "application.kuso.sislelabs.com/v1alpha1", "kind": kind,
		"metadata": map[string]any{"name": name, "namespace": "kuso"},
		"spec":     map[string]any{"project": "alpha", "kind": "redis"},
	}}
}

// deploy stores a release whose manifest is docs.
func (x *world) deploy(name, chart string, version int, docs ...string) {
	x.t.Helper()
	body, _ := json.Marshal(map[string]any{"name": name, "version": version, "manifest": "---\n" + strings.Join(docs, "\n---\n"),
		"info": map[string]any{"status": "deployed"}, "chart": map[string]any{"metadata": map[string]any{"name": chart}}})
	old, _ := x.cs.CoreV1().Secrets("kuso").List(context.Background(), metav1.ListOptions{LabelSelector: "owner=helm,name=" + name})
	for _, s := range old.Items {
		_ = x.cs.CoreV1().Secrets("kuso").Delete(context.Background(), s.Name, metav1.DeleteOptions{})
	}
	_, err := x.cs.CoreV1().Secrets("kuso").Create(context.Background(), &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: "kuso", Name: fmt.Sprintf("sh.helm.release.v1.%s.v%d", name, version),
			Labels: map[string]string{"owner": "helm", "status": "deployed", "name": name, "version": fmt.Sprint(version)}},
		Data: map[string][]byte{"release": []byte(base64.StdEncoding.EncodeToString(body))},
	}, metav1.CreateOptions{})
	if err != nil {
		x.t.Fatal(err)
	}
}

func doc(apiVersion, kind, name string) string {
	return "apiVersion: " + apiVersion + "\nkind: " + kind + "\nmetadata:\n  name: " + name
}

func (x *world) pass(after time.Duration) {
	x.t.Helper()
	x.now = x.now.Add(after)
	_ = x.w.pass(context.Background())
}

func (x *world) nudge(gvr schema.GroupVersionResource, name string) string {
	x.t.Helper()
	u, err := x.w.Kube.Dynamic.Resource(gvr).Namespace("kuso").Get(context.Background(), name, metav1.GetOptions{})
	if err != nil {
		x.t.Fatal(err)
	}
	return u.GetAnnotations()[helmrelease.ForceAnnotation]
}

// Any object a release deployed that is gone has the operator reconcile its
// CR on the second pass that misses it, whatever its kind.
func TestPass_NudgesForEveryKind(t *testing.T) {
	t.Parallel()
	for gk, gvr := range kinds {
		if gvr == secretsGVR {
			continue
		}
		t.Run(gk.Kind, func(t *testing.T) {
			x := newWorld(t, cr("KusoEnvironment", "alpha-web-production"))
			x.deploy("alpha-web-production", "kusoenvironment", 1, doc(gvr.GroupVersion().String(), gk.Kind, "thing"), doc("v1", "PersistentVolumeClaim", "vol"))
			x.have[gvr.Resource+" kuso/thing"] = true
			x.pass(0)
			x.pass(Interval)
			if x.nudge(kube.GVREnvironments, "alpha-web-production") != "" {
				t.Fatal("nudged with nothing missing")
			}
			delete(x.have, gvr.Resource+" kuso/thing")
			x.pass(Interval)
			if x.nudge(kube.GVREnvironments, "alpha-web-production") != "" {
				t.Fatal("nudged on the first pass that missed it")
			}
			x.pass(Interval)
			if x.nudge(kube.GVREnvironments, "alpha-web-production") == "" {
				t.Fatal("not nudged")
			}
		})
	}
}

// SCL6-3: kinds an informer already holds are read from it, not listed from
// the apiserver every pass.
func TestPass_ReadsCachedKindsFromTheCache(t *testing.T) {
	t.Parallel()
	x := newWorld(t, cr("KusoEnvironment", "alpha-web-production"))
	x.deploy("alpha-web-production", "kusoenvironment", 1, doc("apps/v1", "Deployment", "alpha-web-production"))
	cached := map[string]bool{"kuso/alpha-web-production": true}
	x.w.Cached = func(gvr schema.GroupVersionResource) (map[string]bool, bool) {
		return cached, gvr.Resource == "deployments"
	}
	list := x.w.List
	x.w.List = func(ctx context.Context, gvr schema.GroupVersionResource, opts metav1.ListOptions) ([]metav1.PartialObjectMetadata, error) {
		if gvr.Resource == "deployments" {
			t.Error("listed deployments from the apiserver")
		}
		return list(ctx, gvr, opts)
	}
	x.pass(0)
	x.pass(Interval)
	if x.nudge(kube.GVREnvironments, "alpha-web-production") != "" {
		t.Fatal("nudged with the Deployment in the cache")
	}
	delete(cached, "kuso/alpha-web-production")
	x.pass(Interval)
	x.pass(Interval)
	if x.nudge(kube.GVREnvironments, "alpha-web-production") == "" {
		t.Fatal("a Deployment gone from the cache was not missed")
	}
}

// Retries back off, an alert follows when they don't help, and the all-clear
// when the object is back.
func TestPass_BacksOffAlertsAndResolves(t *testing.T) {
	t.Parallel()
	x := newWorld(t, cr("KusoEnvironment", "alpha-web-production"))
	x.deploy("alpha-web-production", "kusoenvironment", 1, doc("apps/v1", "Deployment", "alpha-web-production"))
	x.pass(0)
	x.pass(Interval)
	first := x.nudge(kube.GVREnvironments, "alpha-web-production")
	x.pass(Interval)
	x.pass(Interval)
	if x.nudge(kube.GVREnvironments, "alpha-web-production") != first {
		t.Error("retried at once")
	}
	for range 8 {
		x.pass(Interval)
	}
	if x.nudge(kube.GVREnvironments, "alpha-web-production") == first {
		t.Error("never retried")
	}
	if len(x.sent) != 1 || x.sent[0].Type != notify.EventAlertFired || x.sent[0].Project != "alpha" || x.sent[0].Severity != "error" {
		t.Fatalf("sent = %+v", x.sent)
	}
	x.have["deployments kuso/alpha-web-production"] = true
	x.pass(Interval)
	if len(x.sent) != 2 || x.sent[1].Extra["state"] != "resolved" {
		t.Errorf("sent = %+v", x.sent)
	}
}

// What kuso took away itself is in no release, a CR on its way out is left
// alone, and a kind that can't be listed is not missing.
func TestPass_LeavesDeliberateAbsenceAlone(t *testing.T) {
	t.Parallel()
	gone := cr("KusoEnvironment", "gone")
	gone.SetDeletionTimestamp(&metav1.Time{Time: time.Now()})
	gone.SetFinalizers([]string{"x"})
	x := newWorld(t, cr("KusoEnvironment", "asleep"), gone, cr("KusoEnvironment", "unlisted"))
	x.deploy("asleep", "kusoenvironment", 1, doc("apps/v1", "Deployment", "asleep"), doc("networking.k8s.io/v1", "Ingress", "asleep"))
	x.have["deployments kuso/asleep"] = true
	x.have["ingresses kuso/asleep"] = true
	x.deploy("gone", "kusoenvironment", 1, doc("apps/v1", "Deployment", "gone"))
	x.deploy("unlisted", "kusoenvironment", 1, doc("policy/v1", "PodDisruptionBudget", "unlisted"))
	x.deploy("other", "somebody-elses", 1, doc("apps/v1", "Deployment", "other"))
	x.fail["poddisruptionbudgets"] = true
	x.pass(0)
	delete(x.have, "ingresses kuso/asleep")
	x.deploy("asleep", "kusoenvironment", 2, doc("apps/v1", "Deployment", "asleep"))
	for range 6 {
		x.pass(time.Minute)
	}
	for _, n := range []string{"asleep", "gone", "unlisted"} {
		if x.nudge(kube.GVREnvironments, n) != "" {
			t.Errorf("%s was nudged", n)
		}
	}
	if len(x.sent) != 0 {
		t.Errorf("sent = %+v", x.sent)
	}
}

// Everything wiped at once is worked off a few CRs per pass.
func TestPass_NoMassNudge(t *testing.T) {
	t.Parallel()
	var crs []*unstructured.Unstructured
	for i := range 35 {
		crs = append(crs, cr("KusoEnvironment", fmt.Sprintf("e%d", i)))
	}
	x := newWorld(t, crs...)
	for i := range 35 {
		x.deploy(fmt.Sprintf("e%d", i), "kusoenvironment", 1, doc("v1", "Service", fmt.Sprintf("e%d", i)))
	}
	nudged := func() (n int) {
		for i := range 35 {
			if x.nudge(kube.GVREnvironments, fmt.Sprintf("e%d", i)) != "" {
				n++
			}
		}
		return n
	}
	x.pass(0)
	x.pass(Interval)
	if n := nudged(); n != maxActionsPerPass {
		t.Fatalf("%d nudges in one pass", n)
	}
	for range 3 {
		x.pass(Interval)
	}
	if n := nudged(); n != 35 {
		t.Errorf("%d of 35 nudged in the end", n)
	}
}

// A lost addon Secret comes back with its old value before the operator is
// asked to render; an operation on the addon in progress is waited for.
func TestPass_RestoresAddonSecrets(t *testing.T) {
	t.Parallel()
	x := newWorld(t, cr("KusoAddon", "alpha-db"))
	repaired := make(chan string, 4)
	x.w.RepairAddon = func(_ context.Context, a *kube.KusoAddon) error { repaired <- a.Name; return nil }
	x.deploy("alpha-db", "kusoaddon", 4, doc("v1", "Secret", "alpha-db-conn")+"\ndata:\n  REDIS_PASSWORD: b2xk")
	lock, err := addonop.For(x.w.Kube).Lock(context.Background(), "kuso", "alpha-db", addonop.Restore, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	x.pass(0)
	x.pass(Interval)
	if x.nudge(kube.GVRAddons, "alpha-db") != "" {
		t.Fatal("nudged during a restore")
	}
	lock.Release(context.Background())
	x.pass(Interval)
	sec, err := x.cs.CoreV1().Secrets("kuso").Get(context.Background(), "alpha-db-conn", metav1.GetOptions{})
	if err != nil || string(sec.Data["REDIS_PASSWORD"]) != "old" {
		t.Fatalf("%+v %v", sec, err)
	}
	if x.nudge(kube.GVRAddons, "alpha-db") == "" || <-repaired != "alpha-db" {
		t.Error("addon not repaired")
	}
}

// The conn Secret of an external addon is in no release.
func TestPass_ExternalConnSecret(t *testing.T) {
	t.Parallel()
	a := cr("KusoAddon", "alpha-ext")
	_ = unstructured.SetNestedField(a.Object, "src", "spec", "external", "secretName")
	fresh := cr("KusoAddon", "alpha-new")
	_ = unstructured.SetNestedField(fresh.Object, "pg", "spec", "useInstanceAddon")
	fresh.SetCreationTimestamp(metav1.Now())
	x := newWorld(t, a, fresh)
	repaired := make(chan string, 4)
	x.w.RepairAddon = func(_ context.Context, a *kube.KusoAddon) error { repaired <- a.Name; return nil }
	x.pass(0)
	x.pass(Interval)
	if got := <-repaired; got != "alpha-ext" || len(repaired) != 0 {
		t.Errorf("repaired %q and %d more", got, len(repaired))
	}
}

// An alert from before a restart is closed once a whole pass finds nothing
// missing, and not by a pass that could not look everywhere.
func TestPass_ClosesAlertFromEarlierProcess(t *testing.T) {
	t.Parallel()
	x := newWorld(t, cr("KusoEnvironment", "alpha-web-production"))
	x.deploy("alpha-web-production", "kusoenvironment", 1, doc("apps/v1", "Deployment", "alpha-web-production"))
	x.have["deployments kuso/alpha-web-production"] = true
	x.w.OpenAlerts = func(context.Context) ([]db.OpenAlert, error) {
		return []db.OpenAlert{{RuleID: "missing-objects:kuso/alpha-web-production", Project: "alpha", Severity: "error"}}, nil
	}
	x.fail["services"] = true
	_ = x.w.pass(context.Background())
	if len(x.sent) != 0 {
		t.Fatalf("closed without having read every kind: %+v", x.sent)
	}
	x.fail["services"] = false
	x.pass(Interval)
	if len(x.sent) != 1 || x.sent[0].Extra["state"] != "resolved" || x.sent[0].Project != "alpha" || x.sent[0].Extra["severity"] != "error" {
		t.Fatalf("sent = %+v", x.sent)
	}
}
