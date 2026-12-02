package projects

import "testing"

// Every Service an addon chart creates next to <addon> names that addon in
// a value; HA Redis's REDIS_URL points at <addon>-primary.
func TestAddonHostRE_ChartServices(t *testing.T) {
	t.Parallel()
	re := addonHostRE("p-cache")
	for _, v := range []string{
		"redis://default:pw@p-cache-primary:6379", "p-cache-sentinel", "p-cache-0.p-cache", "p-cache",
		"postgres://u:pw@p-cache-rw:5432/x", "p-cache-pooler", "p-cache-cluster",
	} {
		if !re.MatchString(v) {
			t.Errorf("%q does not name p-cache", v)
		}
	}
	if re.MatchString("redis://p-cache-other:6379") {
		t.Error("p-cache-other names p-cache")
	}
}
