package addons

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"

	"kuso/server/internal/cost"
	"kuso/server/internal/kube"
)

// Sizes must be exactly the CRD's spec.size enum: a size only one of them
// knows is either refused up front or a CRD 422.
func TestSizes_MatchCRDEnum(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../../operator/config/crd/bases/application.kuso.sislelabs.com_kusoaddons.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var crd struct {
		Spec struct {
			Versions []struct {
				Schema struct {
					OpenAPIV3Schema struct {
						Properties struct {
							Spec struct {
								Properties struct {
									Size struct {
										Enum []string `json:"enum"`
									} `json:"size"`
								} `json:"properties"`
							} `json:"spec"`
						} `json:"properties"`
					} `json:"openAPIV3Schema"`
				} `json:"schema"`
			} `json:"versions"`
		} `json:"spec"`
	}
	if err := yaml.Unmarshal(raw, &crd); err != nil {
		t.Fatal(err)
	}
	enum := crd.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties.Spec.Properties.Size.Enum
	if !slices.Equal(enum, Sizes) {
		t.Fatalf("CRD size enum %v != addons.Sizes %v", enum, Sizes)
	}
}

// tiny is offered for engines that idle well under its 96Mi request.
// ClickHouse, Redpanda, MySQL, MongoDB, RabbitMQ and MinIO hold more than
// that from the start, so a tiny request would only mislead the scheduler.
func TestTinySize_AcceptedOnlyForLightEngines(t *testing.T) {
	t.Parallel()
	for _, k := range []string{"postgres", "redis", "valkey"} {
		if !slices.Contains(tinyKinds, k) {
			t.Errorf("%s should take tiny", k)
		}
	}
	for _, k := range SupportedKinds {
		err := validateCreateShape(CreateAddonRequest{Name: "db", Kind: k, Size: "tiny"})
		heavy := slices.Contains([]string{"clickhouse", "redpanda", "mysql", "mongodb", "rabbitmq", "s3"}, k)
		switch {
		case heavy && !errors.Is(err, ErrInvalid):
			t.Errorf("%s tiny: got %v, want ErrInvalid", k, err)
		case heavy && !strings.Contains(err.Error(), "small"):
			t.Errorf("%s tiny: message %q should name the smallest size it takes", k, err.Error())
		case !heavy && err != nil:
			t.Errorf("%s tiny: %v", k, err)
		}
	}
}

// The cost estimate, the chart and this package must agree on which kinds
// really get tiny's requests.
func TestTinyKinds_MatchCostAndChart(t *testing.T) {
	t.Parallel()
	helpers, err := os.ReadFile("../../../operator/helm-charts/kusoaddon/templates/_helpers.tpl")
	if err != nil {
		t.Fatal(err)
	}
	quoted := make([]string, len(tinyKinds))
	for i, k := range tinyKinds {
		quoted[i] = `"` + k + `"`
	}
	if want := `(eq .Values.size "tiny") (has .Values.kind (list ` + strings.Join(quoted, " ") + `))`; !strings.Contains(string(helpers), want) {
		t.Errorf("kusoaddon.resources no longer gates tiny on %v", tinyKinds)
	}
	for _, k := range SupportedKinds {
		mem := cost.AddonShape(k, "tiny", false, "", nil).MemBytes
		if tiny := slices.Contains(tinyKinds, k); tiny != (mem == 96<<20) {
			t.Errorf("%s: cost estimate for tiny = %d bytes, tiny kind = %v", k, mem, tiny)
		}
	}
}

func TestUpdate_TinySize(t *testing.T) {
	t.Parallel()
	tiny := "tiny"
	s := fakeService(t,
		seedProj("alpha"),
		seedAddonSpec("alpha", "pg", kube.KusoAddonSpec{Kind: "postgres", Size: "small"}),
		seedAddonSpec("alpha", "events", kube.KusoAddonSpec{Kind: "redpanda", Size: "small"}),
	)
	got, err := s.Update(context.Background(), "alpha", "pg", UpdateAddonRequest{Size: &tiny})
	if err != nil {
		t.Fatalf("postgres small → tiny: %v", err)
	}
	if got.Spec.Size != "tiny" {
		t.Fatalf("postgres size = %q, want tiny", got.Spec.Size)
	}
	if _, err := s.Update(context.Background(), "alpha", "events", UpdateAddonRequest{Size: &tiny}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("redpanda small → tiny: got %v, want ErrInvalid", err)
	}
}

// A new light engine reserves tiny's 96Mi; heavier engines and an explicit
// size keep what they asked for.
func TestAdd_DefaultSizeIsTinyForLightEngines(t *testing.T) {
	t.Parallel()
	s := fakeService(t, seedProj("alpha"))
	for _, tc := range []struct{ name, kind, size, want string }{
		{"pg", "postgres", "", "tiny"},
		{"cache", "redis", "", "tiny"},
		{"ch", "clickhouse", "", "small"},
		{"big", "postgres", "small", "small"},
	} {
		got, err := s.Add(context.Background(), "alpha", CreateAddonRequest{Name: tc.name, Kind: tc.kind, Size: tc.size})
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got.Spec.Size != tc.want {
			t.Errorf("%s (%s, size %q): spec.size = %q, want %q", tc.name, tc.kind, tc.size, got.Spec.Size, tc.want)
		}
	}
	for _, k := range SupportedKinds {
		if want := map[bool]string{true: "tiny", false: "small"}[slices.Contains(tinyKinds, k)]; DefaultSize(k) != want {
			t.Errorf("DefaultSize(%s) = %q, want %q", k, DefaultSize(k), want)
		}
	}
}
