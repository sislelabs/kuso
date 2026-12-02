package scaledown

import "testing"

func TestTraefikServiceOf_DoesNotSpanSiblingPRs(t *testing.T) {
	t.Parallel()
	if !traefikServiceOf("kuso-shop-web-pr-1-http@kubernetes", "kuso", "shop-web-pr-1") {
		t.Error("pr-1's own service not matched")
	}
	if traefikServiceOf("kuso-shop-web-pr-12-http@kubernetes", "kuso", "shop-web-pr-1") {
		t.Error("pr-1 also counts pr-12's traffic")
	}
}
