package projects

import "testing"

// r9:L5: a revert preview shows the size it would put back.
func TestPlainValueShowsSize(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		res  map[string]any
		want string
	}{
		{map[string]any{"limits": map[string]any{"cpu": "500m", "memory": "512Mi"}, "requests": map[string]any{"cpu": "100m"}}, "cpu 500m, memory 512Mi"},
		{map[string]any{"requests": map[string]any{"memory": "256Mi"}}, "memory 256Mi"},
		{nil, "default"},
	} {
		if got := plainValue("Resources", c.res); got != c.want {
			t.Errorf("plainValue(%v) = %q, want %q", c.res, got, c.want)
		}
	}
}
