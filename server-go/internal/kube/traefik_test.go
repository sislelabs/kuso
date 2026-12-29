package kube

import (
	"slices"
	"strings"
	"testing"
)

func TestTraefikServices(t *testing.T) {
	t.Parallel()
	want := []string{"kuso-shop-web-staging-http@kubernetes", "kuso-shop-web-staging-80@kubernetes", "kuso-shop-web-staging-activator-80@kubernetes"}
	if got := TraefikServices("kuso", "shop-web-staging"); !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	// The chart cuts a long name before it adds "-activator", and Traefik
	// folds "--" into "-".
	long := strings.Repeat("a", 50) + "--bcdef"
	if got := TraefikServices("t", long)[2]; got != "t-"+strings.Repeat("a", 50)+"-b-activator-80@kubernetes" {
		t.Errorf("long name: %q", got)
	}
}
