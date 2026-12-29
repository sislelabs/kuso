package updater

import "testing"

func TestCompareTags(t *testing.T) {
	t.Parallel()
	ordered := []string{"v0.9.0", "v0.53.1-alpha", "v0.53.1-rc.1", "v0.53.1-rc.2", "v0.53.1-rc.10", "v0.53.1-rc.10.1", "v0.53.1", "v0.53.2-rc.1", "v0.53.2", "v0.54.0", "v1.0.0"}
	for i, a := range ordered {
		for j, b := range ordered {
			want := 0
			if i < j {
				want = -1
			} else if i > j {
				want = 1
			}
			if got := compareTags(a, b); got != want {
				t.Errorf("compareTags(%s, %s) = %d, want %d", a, b, got, want)
			}
		}
	}
}
