package kube

import (
	"fmt"
	"os/exec"
	"testing"
)

// The s3 snapshot script against a bucket in memory: random histories with
// runs that die halfway, addons made again and adopted, lost objects,
// retention, and days on the v0.62.0 chart with its own prune. testdata/engines/s3_snapshot_sim.py says what has to hold.
func TestS3SnapshotRetention(t *testing.T) {
	t.Parallel()
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("no python3")
	}
	for i := range 4 {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			out, err := exec.Command(python, "testdata/engines/s3_snapshot_sim.py", "../../../operator/helm-charts/kusoaddon/files/s3-snapshot.py",
				fmt.Sprint(i*75), fmt.Sprint(i*75+75)).CombinedOutput()
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
		})
	}
}
