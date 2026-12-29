package nodemetrics

import (
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// Without metrics-server the whole row used to be dropped, disk included,
// so the disk rule went blind too.
func TestMetricRow_DiskSurvivesMissingMetricsServer(t *testing.T) {
	t.Parallel()
	n := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "n1"},
		Status: corev1.NodeStatus{Capacity: corev1.ResourceList{
			corev1.ResourceCPU: resource.MustParse("4"), corev1.ResourceMemory: resource.MustParse("8Gi"),
		}},
	}
	disks := map[string]kube.NodeFS{"n1": {CapacityBytes: 100, AvailableBytes: 10}}
	row, ok := metricRow(n, nil, disks, time.Now())
	if !ok || row.DiskCapacityBytes != 100 || row.DiskAvailBytes != 10 {
		t.Fatalf("disk figures lost: ok=%v row=%+v", ok, row)
	}
	if row.CPUCapacityMilli != 0 || row.MemCapacityBytes != 0 {
		t.Errorf("unknown cpu/mem must read as no data, got %+v", row)
	}
	row, ok = metricRow(n, map[string]usage{"n1": {cpuMilli: 500, memBytes: 1}}, nil, time.Now())
	if !ok || row.CPUCapacityMilli != 4000 || row.MemCapacityBytes == 0 || row.DiskCapacityBytes != 0 {
		t.Errorf("usage row = %+v ok=%v", row, ok)
	}
	if _, ok := metricRow(n, nil, nil, time.Now()); ok {
		t.Error("a row was written with no data at all")
	}
}
