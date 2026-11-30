package projects

import (
	"context"
	"log/slog"
	"testing"

	"kuso/server/internal/kube"
)

func TestHealIngressAuthMarkers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _ := accessFixture(t, kube.KusoEnvironmentSpec{BasicAuthSecret: "team-preview-auth"})
	s.HealIngressAuthMarkers(ctx, slog.Default())
	marker := accessSpec(t, s, "alpha-web-staging").BasicAuthMarker
	if len(marker) != 32 {
		t.Fatalf("marker = %q", marker)
	}
	if got := accessSpec(t, s, "alpha-web-production").BasicAuthMarker; got != "" {
		t.Errorf("public env got a marker: %q", got)
	}
	s.HealIngressAuthMarkers(ctx, slog.Default())
	if got := accessSpec(t, s, "alpha-web-staging").BasicAuthMarker; got != marker {
		t.Errorf("second run changed the marker: %q", got)
	}
}
