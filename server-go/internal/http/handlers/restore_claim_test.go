package handlers

import (
	"context"
	"net/http"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/addonop"
)

// CON-9: another request passed the "is one running" check and hasn't
// created its Job yet.
func TestVolumeJobs_OneStarterAtATime(t *testing.T) {
	t.Parallel()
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
			_, err := addonop.For(r.h.Kube).Lock(ctx, "kuso", "alpha-web-production", addonop.Restore, time.Minute-tc.age)
			if err != nil {
				t.Fatal(err)
			}
			rec := r.do("POST", "alpha/services/web/volumes/data/backups/"+tc.path, tc.body)
			if started := len(r.jobs()) > 0; started != tc.started || (rec.Code == http.StatusConflict) == tc.started {
				t.Fatalf("%d %s, %d jobs", rec.Code, rec.Body, len(r.jobs()))
			}
			if _, err := r.cs.CoreV1().Secrets("kuso").Get(ctx, "alpha-web-production"+addonop.LockSuffix, metav1.GetOptions{}); tc.started != apierrors.IsNotFound(err) {
				t.Errorf("claim after the request: %v", err)
			}
		})
	}
}
