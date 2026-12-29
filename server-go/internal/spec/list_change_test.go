package spec

import (
	"slices"
	"testing"

	"kuso/server/internal/kube"
)

// Two lists that read the same once joined with spaces are still a change.
func TestPlan_ListsThatJoinToTheSameTextDiffer(t *testing.T) {
	t.Parallel()
	const from, to = `["-c", "a b"]`, `["-c", "a", "b"]`
	for _, field := range []string{"command", "watchPaths", "publicEnv", "release"} {
		t.Run(field, func(t *testing.T) {
			live := &kube.KusoServiceSpec{}
			a, b := []string{"-c", "a b"}, []string{"-c", "a", "b"}
			d := ServiceSpec{Name: "web"}
			switch field {
			case "command":
				live.Command, d.Command = a, b
			case "watchPaths":
				live.WatchPaths, d.WatchPaths = a, b
			case "publicEnv":
				live.PublicEnv, d.PublicEnv = a, b
			case "release":
				live.Release, d.Release = &kube.KusoReleaseSpec{Command: a, TimeoutSeconds: 900}, &ReleaseSpec{Command: b}
			}
			_, changes := diffServiceSpec(&kube.KusoService{Spec: *live}, d)
			if !slices.ContainsFunc(changes, func(c FieldChange) bool { return c.Field == field && c.From != c.To }) {
				t.Errorf("%s from %s to %s: planned %+v", field, from, to, changes)
			}
		})
	}
}
