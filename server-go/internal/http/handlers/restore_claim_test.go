package handlers

import (
	"context"
	"net/http"
	"testing"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// CON-9: another request passed the "is one running" check and hasn't
// created its Job yet.
func TestVolumeJobs_OneStarterAtATime(t *testing.T) {
	ctx := context.Background()
	const body = `{"key":"` + volPrefix + `20260909T040000Z.tar.gz","confirm":"data"}`
	for _, tc := range []struct {
		name, path, body string
		age              time.Duration
		started          bool
	}{
		{"restore", "restore", body, 0, false},
		{"backup", "run", "", 0, false},
		{"restore over a dead server's claim", "restore", body, time.Hour, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newVolRig(t)
			at := metav1.NewMicroTime(time.Now().Add(-tc.age))
			leases := r.cs.CoordinationV1().Leases("kuso")
			if _, err := leases.Create(ctx, &coordinationv1.Lease{
				ObjectMeta: metav1.ObjectMeta{Name: "kuso-restore-alpha-web-production", Namespace: "kuso"},
				Spec:       coordinationv1.LeaseSpec{AcquireTime: &at},
			}, metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
			rec := r.do("POST", "alpha/services/web/volumes/data/backups/"+tc.path, tc.body)
			if started := len(r.jobs()) > 0; started != tc.started || (rec.Code == http.StatusConflict) == tc.started {
				t.Fatalf("%d %s, %d jobs", rec.Code, rec.Body, len(r.jobs()))
			}
			if _, err := leases.Get(ctx, "kuso-restore-alpha-web-production", metav1.GetOptions{}); tc.started != apierrors.IsNotFound(err) {
				t.Errorf("claim after the request: %v", err)
			}
		})
	}
}
