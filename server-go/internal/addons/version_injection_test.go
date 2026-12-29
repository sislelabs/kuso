package addons

import (
	"context"
	"errors"
	"testing"
)

// spec.version is rendered inside a quoted `image:` line in every engine
// template. A quote + newline + `---` would inject a whole extra manifest
// (a privileged hostPath Pod was reproducible), so Add must reject it.
func TestAdd_RejectsVersionThatCouldInjectManifests(t *testing.T) {
	t.Parallel()
	for _, v := range []string{
		"7-alpine\"\n---\napiVersion: v1\nkind: Pod",
		"16\nfoo: bar",
		"16 ",
		"16\"",
		"{{ .Release.Name }}",
		"-16",
		"16:latest",
		"a/b",
	} {
		s := fakeService(t, seedProj("alpha"))
		_, err := s.Add(context.Background(), "alpha", CreateAddonRequest{Name: "pg", Kind: "postgres", Version: v})
		if !errors.Is(err, ErrInvalid) {
			t.Errorf("version %q: got %v, want ErrInvalid", v, err)
		}
	}
}
