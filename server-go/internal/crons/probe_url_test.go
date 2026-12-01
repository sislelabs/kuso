package crons

import (
	"context"
	"errors"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// S-6: the URL reaches curl's argv.
func TestProjectCronURL(t *testing.T) {
	for u, ok := range map[string]bool{
		"https://example.com/x?a=b": true, " http://10.0.0.1:8080/ ": true, "HTTPS://example.com": true,
		"-K/proc/self/environ": false, "file:///etc/passwd": false, "example.com": false, "https://": false, "gopher://x/": false,
	} {
		if err := validateProbeURL(u); (err == nil) != ok {
			t.Errorf("validateProbeURL(%q) = %v, want ok %v", u, err, ok)
		}
	}
	old := &kube.KusoCron{
		ObjectMeta: metav1.ObjectMeta{Name: "a-ping", Namespace: "kuso"},
		Spec:       kube.KusoCronSpec{Project: "a", Kind: "http", URL: "example.com/old", Schedule: "0 0 * * *"},
	}
	s := overlapFixture(t, old)
	for u, ok := range map[string]bool{"example.com/old": true, "-Kx": false, "https://example.com/new": true} {
		if _, err := s.UpdateProject(context.Background(), "a", "ping", UpdateProjectCronRequest{URL: &u}); (err == nil) != ok || (!ok && !errors.Is(err, ErrInvalid)) {
			t.Errorf("update url %q: %v, want ok %v", u, err, ok)
		}
		if u == "https://example.com/new" {
			reset := "http://example.com/old"
			if _, err := s.UpdateProject(context.Background(), "a", "ping", UpdateProjectCronRequest{URL: &reset}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := s.AddProject(context.Background(), "a", CreateProjectCronRequest{Name: "n", Kind: "http", URL: "-Kx", Schedule: "0 0 * * *"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("create with an option as url: %v", err)
	}
}
