package backuphealth

import (
	"context"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/kube"
	"kuso/server/internal/platformdrift"
)

func TestJudgeManifest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		state   platformdrift.State
		uptime  time.Duration
		healthy bool
		want    string
	}{
		{platformdrift.StateCurrent, time.Hour, true, ""},
		{platformdrift.StateOutdated, time.Hour, false, "older than this kuso release (spec.x)"},
		{platformdrift.StatePending, time.Minute, true, "being updated"},
		{platformdrift.StatePending, time.Hour, false, "will be updated"},
		{platformdrift.StateConflict, time.Minute, false, "edited by hand (spec.x)"},
		{platformdrift.StateEdited, time.Minute, true, ""},
		{platformdrift.StateUnverified, time.Hour, false, "couldn't be compared"},
	} {
		it := platformdrift.Item{State: tc.state}
		if tc.state != platformdrift.StateCurrent && tc.state != platformdrift.StateUnverified {
			it.Fields = []string{"spec.x"}
		}
		st := judgeManifest(it, tc.uptime)
		if st.Healthy != tc.healthy || !strings.Contains(st.Detail, tc.want) || (tc.want == "") != (st.Detail == "") {
			t.Errorf("%s after %s: %+v", tc.state, tc.uptime, st)
		}
	}
}

// A backup that runs daily from an outdated CronJob is not healthy.
func TestCompute_OutdatedCronJobIsUnhealthy(t *testing.T) {
	old := processStart
	processStart = time.Now().Add(-time.Hour)
	defer func() { processStart = old }()
	now := metav1.Now()
	kc := &kube.Client{Clientset: fake.NewSimpleClientset(
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: secretName, Namespace: "kuso"}, Data: map[string][]byte{
			"AWS_ACCESS_KEY_ID": []byte("a"), "AWS_SECRET_ACCESS_KEY": []byte("b"), "KUSO_BACKUP_BUCKET": []byte("c"), "KUSO_BACKUP_ENDPOINT": []byte("d")}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: kube.ControlPlaneBackupKeySecret, Namespace: "kuso"}, Data: map[string][]byte{"key": []byte("k")}},
		&batchv1.CronJob{ObjectMeta: metav1.ObjectMeta{Name: cronJobName, Namespace: "kuso", Annotations: map[string]string{
			"kubectl.kubernetes.io/last-applied-configuration": `{"kind":"CronJob"}`}}, Status: batchv1.CronJobStatus{LastSuccessfulTime: &now}},
	)}
	s := Compute(context.Background(), kc, "kuso")
	if s.Manifest == nil || s.Manifest.Healthy || s.Healthy {
		t.Fatalf("status = %+v", s)
	}
	if !strings.Contains(s.Detail, "older than this kuso release") {
		t.Errorf("detail = %q", s.Detail)
	}
}
