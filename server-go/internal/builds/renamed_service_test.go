package builds

import (
	"context"
	"slices"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"kuso/server/internal/kube"
)

// web was called api when its older images were pushed, and api is another
// service now. Retention counts web's builds as one window and untags each
// where it was pushed.
func TestSweepImagesPastWindow_RenamedService(t *testing.T) {
	t.Parallel()
	s := fakeService(t, seedProductionEnv("alpha", "web"))
	row := func(service, builtAs, tag string, at int64) ArchivedImageRecord {
		return ArchivedImageRecord{BuildName: "alpha-" + service + "-" + tag, Project: "alpha", Service: service, BuiltAs: builtAs, ImageTag: tag, Status: "succeeded", CreatedAt: time.Unix(at, 0)}
	}
	lister := &fakeArchivedLister{rows: []ArchivedImageRecord{
		row("web", "api", "o1", 100), row("web", "api", "o2", 200), row("web", "web", "n1", 300),
		row("api", "api", "x1", 400),
	}}
	del := &fakeDeleter{digests: map[string]string{"alpha/api:o1": "sha256:o1", "alpha/api:o2": "sha256:o2", "alpha/web:n1": "sha256:n1", "alpha/api:x1": "sha256:x1"}}
	if _, err := SweepImagesPastWindow(context.Background(), s.Kube, "kuso", lister, del, 2, nil); err != nil {
		t.Fatal(err)
	}
	if want := []string{"alpha/api:o1"}; !slices.Equal(del.deleted, want) {
		t.Errorf("untagged %v, want %v", del.deleted, want)
	}
}

// The images production had before the rename are still its own window:
// staging builds made since don't take them.
func TestSweepImagesPastWindow_RenamedServiceKeepsProductionsWindow(t *testing.T) {
	t.Parallel()
	env := seedProductionEnv("alpha", "web")
	if err := unstructured.SetNestedField(env.obj.Object, "main", "spec", "branch"); err != nil {
		t.Fatal(err)
	}
	s := fakeService(t, env)
	row := func(builtAs, branch, tag string, at int64) ArchivedImageRecord {
		return ArchivedImageRecord{BuildName: tag, Project: "alpha", Service: "web", BuiltAs: builtAs, Branch: branch, ImageTag: tag, Status: "succeeded", CreatedAt: time.Unix(at, 0)}
	}
	lister := &fakeArchivedLister{rows: []ArchivedImageRecord{
		row("api", "main", "p1", 100), row("api", "main", "p2", 200), row("web", "main", "p3", 300),
		row("api", "dev", "d1", 400), row("web", "dev", "d2", 500), row("web", "dev", "d3", 600),
	}}
	del := &fakeDeleter{digests: map[string]string{
		"alpha/api:p1": "sha256:p1", "alpha/api:p2": "sha256:p2", "alpha/web:p3": "sha256:p3",
		"alpha/api:d1": "sha256:d1", "alpha/web:d2": "sha256:d2", "alpha/web:d3": "sha256:d3"}}
	if _, err := SweepImagesPastWindow(context.Background(), s.Kube, "kuso", lister, del, 2, nil); err != nil {
		t.Fatal(err)
	}
	slices.Sort(del.deleted)
	if want := []string{"alpha/api:d1", "alpha/api:p1"}; !slices.Equal(del.deleted, want) {
		t.Errorf("untagged %v, want %v", del.deleted, want)
	}
}

// The old name's repository has no service, but holds what the renamed one
// can still be rolled back to.
func TestSweepOrphanRepositories_KeepsARenamedServicesImages(t *testing.T) {
	t.Parallel()
	f := newFakeRegistry()
	f.put("live/api", "kept", "sha256:kept", oldImage)
	f.put("live/api", "aged", "sha256:aged", oldImage)
	reg := startFakeRegistry(t, f)
	kc, _, _ := fakeClusterKube(t, []seed{seedProject("live", "main", "https://github.com/example/live", 0), seedService("live", "web")}, []*corev1.Pod{}...)
	archive := &fakeArchivedLister{rows: []ArchivedImageRecord{{BuildName: "b", Project: "live", Service: "web", BuiltAs: "api", ImageTag: "kept", Status: "succeeded"}}}
	if _, err := SweepOrphanRepositories(context.Background(), kc, reg, archive, OrphanSweepOn, OrphanSweepGrace, sweepNow, quietLogger); err != nil {
		t.Fatal(err)
	}
	if got, want := f.deletedSorted(), []string{"live/api@sha256:aged"}; !slices.Equal(got, want) {
		t.Errorf("deleted %v, want %v", got, want)
	}
}

func TestRollback_ToABuildFromBeforeTheRename(t *testing.T) {
	t.Parallel()
	s := fakeService(t, seedService("alpha", "web"), seedProductionEnv("alpha", "web"))
	none := ""
	s.RecordLookup = archive{"alpha-api-1": {Service: "web", Repo: ServiceRepo("alpha", "api"), Tag: "o1", Phase: "succeeded", Branch: "main", PreviewEnv: &none}}
	env, err := s.Rollback(context.Background(), "alpha", "web", "production", "alpha-api-1", RollbackOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := env.Spec.Image.TagRef(), ServiceRepo("alpha", "api")+":o1"; got != want {
		t.Errorf("rolled back to %s, want %s", got, want)
	}
}

func TestArchiveRecord_RemembersWhereTheImageIs(t *testing.T) {
	t.Parallel()
	for svc, want := range map[string]string{"alpha-web": "api", "alpha-api": "api"} {
		b := &kube.KusoBuild{Spec: kube.KusoBuildSpec{Project: "alpha", Service: svc, Image: &kube.KusoImage{Repository: ServiceRepo("alpha", "api"), Tag: "t"}}}
		if got := builtAs(b); got != want {
			t.Errorf("%s: built as %q, want %q", svc, got, want)
		}
	}
}
