package addons

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/kube"
	"kuso/server/internal/testsh"
)

func TestAdd_Variant(t *testing.T) {
	t.Parallel()
	s := fakeService(t, seedProj("alpha"))
	got, err := s.Add(context.Background(), "alpha", CreateAddonRequest{Name: "pg", Kind: "postgres", Version: "17", Variant: "pgvector"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Spec.Variant != "pgvector" || got.Spec.ImagePin == nil || got.Spec.ImagePin.Image != "pgvector/pgvector:pg17" || !strings.HasPrefix(got.Spec.ImagePin.Digest, "sha256:") {
		t.Errorf("spec = %+v pin %+v", got.Spec.Variant, got.Spec.ImagePin)
	}
	if !got.Spec.AppRole {
		t.Error("a variant addon needs appRole: its init script creates the extension")
	}
	// The default version is a bare major, so no version works too.
	if got, err = s.Add(context.Background(), "alpha", CreateAddonRequest{Name: "geo", Kind: "postgres", Variant: "postgis"}); err != nil || got.Spec.ImagePin == nil {
		t.Errorf("default version: %v %+v", err, got)
	}
	if got, err = s.Add(context.Background(), "alpha", CreateAddonRequest{Name: "std", Kind: "postgres", Variant: "standard"}); err != nil || got.Spec.Variant != "" || got.Spec.ImagePin != nil {
		t.Errorf("standard: %v %+v", err, got)
	}
	for name, req := range map[string]CreateAddonRequest{
		"unknown":  {Kind: "postgres", Variant: "timescale"},
		"mysql":    {Kind: "mysql", Variant: "pgvector"},
		"ha":       {Kind: "postgres", Version: "17", HA: true, Variant: "pgvector"},
		"external": {Kind: "postgres", Variant: "pgvector", ExternalCredentials: map[string]string{"DATABASE_URL": "postgres://x"}},
		"instance": {Kind: "postgres", Variant: "pgvector", UseInstanceAddon: "pg"},
		"minor":    {Kind: "postgres", Version: "17.2", Variant: "pgvector"},
		"old":      {Kind: "postgres", Version: "15", Variant: "postgis"},
	} {
		req.Name = "x"
		if _, err := s.Add(context.Background(), "alpha", req); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
}

// A restored copy holds the source's data directory, so it runs the source's
// image build, not the one a new addon would get.
func TestAddRestored_KeepsVariantAndPin(t *testing.T) {
	t.Parallel()
	s := fakeService(t, seedProj("alpha"))
	pin := &kube.KusoAddonImagePin{Image: "pgvector/pgvector:pg17", Digest: "sha256:" + strings.Repeat("a", 64)}
	src := &kube.KusoAddon{Spec: kube.KusoAddonSpec{Project: "alpha", Kind: "postgres", Version: "17", Variant: "pgvector", ImagePin: pin, AppRole: true}}
	got, err := s.AddRestored(context.Background(), "alpha", "copy", src, kube.KusoAddonRestoreFrom{ID: "r"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got.Spec.Variant != "pgvector" || got.Spec.ImagePin == nil || *got.Spec.ImagePin != *pin {
		t.Errorf("variant %q pin %+v", got.Spec.Variant, got.Spec.ImagePin)
	}
}

// The chart applies a pin only when its reference is the one it renders, so a
// mismatch would silently run an unpinned image.
func TestVariantPinsMatchChart(t *testing.T) {
	t.Parallel()
	testsh.SkipUnderRace(t)
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm not found on PATH")
	}
	for variant, majors := range postgresVariants {
		for major, pin := range majors {
			out, err := exec.Command(helm, "template", "rel", "../../../operator/helm-charts/kusoaddon", "--set",
				"project=p,kind=postgres,appRole=true,version="+major+",variant="+variant+",imagePin.image="+pin.Image+",imagePin.digest="+pin.Digest).CombinedOutput()
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			if !strings.Contains(string(out), `image: "`+pin.Image+"@"+pin.Digest+`"`) {
				t.Errorf("%s %s: the chart doesn't run %s@%s", variant, major, pin.Image, pin.Digest)
			}
			if strings.Contains(string(out), "postgres:"+major+`"`) {
				t.Errorf("%s %s: the standard image is still rendered", variant, major)
			}
			if !strings.Contains(string(out), "CREATE EXTENSION IF NOT EXISTS") || strings.Contains(string(out), "kubernetes.io/arch: amd64") != (variant == "postgis") {
				t.Errorf("%s %s: extension script or node selector wrong", variant, major)
			}
		}
	}
}

func storageClient() *kubefake.Clientset {
	yes := true
	return kubefake.NewClientset(
		&storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: "grows"}, AllowVolumeExpansion: &yes},
		&storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: "local-path"}, Provisioner: "rancher.io/local-path"},
	)
}

func TestUpdate_StorageGrowth(t *testing.T) {
	t.Parallel()
	phase := corev1.ClaimBound
	run := func(spec kube.KusoAddonSpec, class string, owned bool, req UpdateAddonRequest) (*kube.KusoAddon, error) {
		s := fakeService(t, seedProj("alpha"), seedAddonSpec("alpha", "pg", spec))
		cs := storageClient()
		ann, labels, name := map[string]string{}, map[string]string{}, "data-alpha-pg-0"
		if owned {
			ann["meta.helm.sh/release-name"] = "alpha-pg"
		}
		if spec.HA {
			labels["cnpg.io/cluster"], name = "alpha-pg", "alpha-pg-1"
		}
		if class != "" {
			if _, err := cs.CoreV1().PersistentVolumeClaims("kuso").Create(context.Background(), &corev1.PersistentVolumeClaim{
				ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso", Annotations: ann, Labels: labels},
				Spec: corev1.PersistentVolumeClaimSpec{StorageClassName: &class, Resources: corev1.VolumeResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("5Gi")}}},
				Status: corev1.PersistentVolumeClaimStatus{Phase: phase},
			}, metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
		}
		s.Kube.Clientset = cs
		return s.Update(context.Background(), "alpha", "pg", req)
	}
	str := func(s string) *string { return &s }
	pg := kube.KusoAddonSpec{Kind: "postgres", Size: "small"}

	if got, err := run(pg, "grows", true, UpdateAddonRequest{StorageSize: str("30Gi")}); err != nil || got.Spec.StorageSize != "30Gi" {
		t.Errorf("grow: %v", err)
	}
	if got, err := run(pg, "grows", true, UpdateAddonRequest{Size: str("large")}); err != nil || got.Spec.Size != "large" {
		t.Errorf("grow by size: %v", err)
	}
	ha := pg
	ha.HA = true
	if _, err := run(ha, "grows", false, UpdateAddonRequest{StorageSize: str("30Gi")}); err != nil {
		t.Errorf("grow HA: %v", err)
	}
	if got, err := run(pg, "local-path", true, UpdateAddonRequest{StorageSize: str("5Gi"), Size: str("large")}); err != nil || got.Spec.StorageSize != "5Gi" || got.Spec.Size != "large" {
		t.Errorf("pinning the current size must not need expansion: %v", err)
	}
	for name, c := range map[string]struct {
		class string
		owned bool
		req   UpdateAddonRequest
		want  string
		spec  kube.KusoAddonSpec
	}{
		"local-path":     {"local-path", true, UpdateAddonRequest{StorageSize: str("30Gi")}, "the size isn't enforced", pg},
		"older addon":    {"grows", false, UpdateAddonRequest{StorageSize: str("30Gi")}, "created by an older kuso", pg},
		"shrink":         {"grows", true, UpdateAddonRequest{StorageSize: str("1Gi")}, "can't shrink", pg},
		"no disk yet":    {"", true, UpdateAddonRequest{StorageSize: str("30Gi")}, "doesn't exist yet", pg},
		"size too big":   {"local-path", true, UpdateAddonRequest{Size: str("large")}, "addon upgrade", pg},
		"redis ha":       {"grows", true, UpdateAddonRequest{StorageSize: str("30Gi")}, "HA postgres only", kube.KusoAddonSpec{Kind: "redis", HA: true}},
		"instance addon": {"grows", true, UpdateAddonRequest{StorageSize: str("30Gi")}, "no disk of its own", kube.KusoAddonSpec{Kind: "postgres", UseInstanceAddon: "pg"}},
	} {
		if _, err := run(c.spec, c.class, c.owned, c.req); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want a conflict saying %q", name, err, c.want)
		}
	}
	phase = corev1.ClaimPending
	if _, err := run(pg, "grows", true, UpdateAddonRequest{StorageSize: str("30Gi")}); !errors.Is(err, ErrConflict) {
		t.Errorf("an unbound disk can't be resized: %v", err)
	}
	if _, err := run(pg, "grows", true, UpdateAddonRequest{StorageSize: str("ten")}); !errors.Is(err, ErrInvalid) {
		t.Errorf("bad quantity: %v", err)
	}
}

func TestAdd_PostgisNeedsAnAmd64Node(t *testing.T) {
	t.Parallel()
	s := fakeService(t, seedProj("alpha"))
	node := func(name, arch string) *corev1.Node {
		return &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{corev1.LabelArchStable: arch}}}
	}
	s.Kube.Clientset = kubefake.NewSimpleClientset(node("a", "arm64"))
	req := CreateAddonRequest{Name: "geo", Kind: "postgres", Version: "17", Variant: "postgis"}
	if _, err := s.Add(context.Background(), "alpha", req); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "amd64") {
		t.Fatalf("arm64-only cluster: %v", err)
	}
	s.Kube.Clientset = kubefake.NewSimpleClientset(node("a", "arm64"), node("b", "amd64"))
	if _, err := s.Add(context.Background(), "alpha", req); err != nil {
		t.Fatalf("with an amd64 node: %v", err)
	}
}
