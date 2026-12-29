package registryauth

import "testing"

func TestForeignRepo(t *testing.T) {
	t.Parallel()
	cases := []struct {
		repo string
		want bool
	}{
		{"kuso-registry.kuso.svc.cluster.local:5000/alpha/api", false},
		{"kuso-registry.kuso.svc.cluster.local:5000/alpha/api:v1", false},
		{"kuso-registry.kuso.svc.cluster.local:5000/beta/api", true},
		{"KUSO-REGISTRY.kuso.svc.cluster.local:5000/Beta/api", true},
		{"kuso-registry:5000/beta/api", true},
		{"kuso-registry.kuso/beta/api", true},
		{"http://kuso-registry.kuso.svc.cluster.local:5000/beta/api", true},
		{"ghcr.io/beta/api", false},
		{"beta/api", false},
		{"nginx", false},
		{"kuso-registryx.example.com/beta/api", false},
	}
	for _, c := range cases {
		if got := ForeignRepo("alpha", c.repo); got != c.want {
			t.Errorf("ForeignRepo(alpha, %q) = %v, want %v", c.repo, got, c.want)
		}
	}
}

// ISO-R6-2: the registry named by its Service address is the same registry.
func TestForeignRepoByAddress(t *testing.T) {
	t.Parallel()
	SetInClusterAddrs("10.43.12.7", "fd00:10:43::7", "")
	t.Cleanup(func() { SetInClusterAddrs() })
	for repo, want := range map[string]bool{
		"10.43.12.7:5000/beta/api":      true,
		"10.43.12.7/beta/api":           true,
		"10.43.12.7:5000/alpha/api":     false,
		"[fd00:10:43::7]:5000/beta/api": true,
		"10.43.12.8:5000/beta/api":      false,
		"192.168.1.5:5000/beta/api":     false,
	} {
		if got := ForeignRepo("alpha", repo); got != want {
			t.Errorf("ForeignRepo(alpha, %q) = %v, want %v", repo, got, want)
		}
	}
}
