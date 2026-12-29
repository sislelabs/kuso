package handlers

import (
	"reflect"
	"strings"
	"testing"

	"kuso/server/internal/kube"
)

func TestSumVisibleTrafficOnlyCountsVisibleProjects(t *testing.T) {
	t.Parallel()
	series := map[string][][2]float64{
		"kuso-a-web-production-80@kubernetes":      {{100, 1}, {700, 2}},
		"kuso-a-web-staging-80@kubernetes":         {{100, 0.5}},
		"kuso-secret-api-production-80@kubernetes": {{100, 10}, {700, 10}},
		"dashboard@internal":                       {{100, 99}},
	}
	// The activator's mirror of an env with a long name has it cut.
	long := "a-" + strings.Repeat("x", 60)
	series["kuso-a-"+strings.Repeat("x", 51)+"-activator-80@kubernetes"] = [][2]float64{{700, 1}}
	visible := map[string]bool{}
	for _, env := range []string{"a-web-production", "a-web-staging", long} {
		for _, svc := range kube.TraefikServices("kuso", env) {
			visible[svc] = true
		}
	}
	got := sumVisibleTraffic(series, visible)
	want := [][2]float64{{100, 90}, {700, 180}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}
