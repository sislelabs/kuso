package spec

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// TestAddonTLSRoundTrip pins the kuso.yml surface for addon tls: a
// `tls: require` entry in the YAML reaches the create request, and a
// live tls=require CR exports back to the same YAML — so export→apply
// round-trips without silently downgrading the DB to plaintext.
func TestAddonTLSRoundTrip(t *testing.T) {
	t.Parallel()

	req := addonCreateReq(AddonSpec{Name: "db", Kind: "postgres", TLS: "require", Variant: "postgis"})
	if req.Variant != "postgis" {
		t.Errorf("addonCreateReq variant = %q", req.Variant)
	}
	if req.TLS != "require" {
		t.Errorf("addonCreateReq tls = %q, want require", req.TLS)
	}

	exported := exportAddon("shop", kube.KusoAddon{
		ObjectMeta: metav1.ObjectMeta{Name: "shop-db", Namespace: "kuso"},
		Spec:       kube.KusoAddonSpec{Project: "shop", Kind: "postgres", TLS: "require", Variant: "postgis"},
	})
	if exported.Variant != "postgis" {
		t.Errorf("exportAddon variant = %q", exported.Variant)
	}
	if _, f, d := diffAddon(AddonSpec{Kind: "postgres"}, AddonSpec{Kind: "postgres", Variant: "standard"}); len(f)+len(d) != 0 {
		t.Errorf("standard reads as drift: %v", d)
	}
	if exported.TLS != "require" {
		t.Errorf("exportAddon tls = %q, want require", exported.TLS)
	}
}

// An addon made while small was the default keeps planning as a no-op after
// tiny became the default: its export still says small, and a file that
// leaves size out doesn't ask for the new default.
func TestAddonSizeDefaultChangeKeepsOldAddonsStill(t *testing.T) {
	t.Parallel()
	for _, live := range []string{"small", ""} {
		exported := exportAddon("shop", kube.KusoAddon{
			ObjectMeta: metav1.ObjectMeta{Name: "shop-db", Namespace: "kuso"},
			Spec:       kube.KusoAddonSpec{Project: "shop", Kind: "postgres", Size: live},
		})
		if exported.Size != live {
			t.Errorf("live size %q exports as %q", live, exported.Size)
		}
		for _, desired := range []AddonSpec{exported, {Name: "db", Kind: "postgres"}} {
			if _, f, d := diffAddon(exported, desired); len(f)+len(d) != 0 {
				t.Errorf("live size %q, file size %q: plans %v %v", live, desired.Size, f, d)
			}
		}
	}
}
