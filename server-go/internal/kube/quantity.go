package kube

import (
	"strings"

	"k8s.io/apimachinery/pkg/api/resource"
)

// CPUMilli is a CPU quantity ("250m", "0.5", metrics-server's "1234567n")
// in millicores, rounded down; 0 when it doesn't parse.
func CPUMilli(s string) int64 {
	q, err := resource.ParseQuantity(strings.TrimSpace(s))
	if err != nil {
		return 0
	}
	return q.ScaledValue(resource.Nano) / 1_000_000
}

// QuantityBytes is a memory quantity ("1.5Gi", "512M", "1024") in bytes; 0
// when it doesn't parse.
func QuantityBytes(s string) int64 {
	q, err := resource.ParseQuantity(strings.TrimSpace(s))
	if err != nil {
		return 0
	}
	return q.Value()
}
