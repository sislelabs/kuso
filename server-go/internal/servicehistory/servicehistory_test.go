package servicehistory

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/db"
	"kuso/server/internal/kube"
)

type fakeStore struct {
	renames, unrecorded []db.RecordedRename
	moves               []string
}

func (f *fakeStore) RecordServiceRename(_ context.Context, project, from, to string, at time.Time) (db.RecordedRename, error) {
	r := db.RecordedRename{ID: int64(len(f.renames) + 1), Project: project, From: from, To: to, At: at}
	f.renames = append(f.renames, r)
	return r, nil
}
func (f *fakeStore) ListServiceRenames(context.Context) ([]db.RecordedRename, error) {
	return slices.Clone(f.renames), nil
}
func (f *fakeStore) UnrecordedServiceRenames(context.Context) ([]db.RecordedRename, error) {
	return f.unrecorded, nil
}
func (f *fakeStore) MoveServiceHistory(_ context.Context, r db.RecordedRename, until time.Time) error {
	f.moves = append(f.moves, fmt.Sprintf("%s>%s+%s", r.From, r.To, until.Sub(r.At)))
	return nil
}
func (f *fakeStore) MoveServiceLines(context.Context, db.RecordedRename, time.Time) error { return nil }
func (f *fakeStore) MarkServiceHistoryMoved(_ context.Context, id int64) error {
	f.renames[id-1].HistoryMoved = true
	return nil
}

func TestEarlierRenames(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	ago := func(h int) time.Time { return now.Add(-time.Duration(h) * time.Hour) }
	svc := func(name string, created, since time.Time) kube.KusoService {
		s := kube.KusoService{ObjectMeta: metav1.ObjectMeta{Name: "p-" + name, CreationTimestamp: metav1.NewTime(created)}}
		if !since.IsZero() {
			s.Annotations = map[string]string{kube.AnnFirstCreated: since.Format(time.RFC3339)}
		}
		return s
	}
	for _, c := range []struct {
		name     string
		services []kube.KusoService
		want     []string
	}{
		{"renamed twice", []kube.KusoService{svc("c", ago(1), ago(9))}, []string{"a>b+1m0s", "b>c+1m0s"}},
		{"the first name was taken at once", []kube.KusoService{svc("c", ago(1), ago(9)), svc("a", ago(5).Add(5*time.Second), time.Time{})}, []string{"a>b+5s", "b>c+1m0s"}},
		{"deleted since", nil, nil},
		{"another service has the last name now", []kube.KusoService{svc("c", ago(0), time.Time{})}, nil},
	} {
		st := &fakeStore{unrecorded: []db.RecordedRename{{Project: "p", From: "a", To: "b", At: ago(5)}, {Project: "p", From: "b", To: "c", At: ago(1)}}}
		m := &Mover{Store: st, Logger: slog.Default(), Services: func(context.Context, string) ([]kube.KusoService, error) { return c.services, nil }}
		if err := m.adopt(context.Background()); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if err := m.pass(context.Background(), now); err != nil {
				t.Fatal(err)
			}
		}
		if !slices.Equal(st.moves, c.want) {
			t.Errorf("%s: moved %v, want %v", c.name, st.moves, c.want)
		}
	}
}
