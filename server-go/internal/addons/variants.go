package addons

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"kuso/server/internal/kube"
	"kuso/server/internal/placement"
)

// postgresVariants maps variant → Postgres major → the image a new addon
// runs: official images of the extension projects, pinned by index digest.
// The references must match kusoaddon.postgresRef in the chart. Raising a
// digest only affects addons created later; existing ones keep their
// spec.imagePin until someone runs an image update.
var postgresVariants = map[string]map[string]kube.KusoAddonImagePin{
	"pgvector": {
		"16": {Image: "pgvector/pgvector:pg16", Digest: "sha256:484e838076e04939d27d3e176e91c86eea96236126023be8d3059761122e579f"},
		"17": {Image: "pgvector/pgvector:pg17", Digest: "sha256:b513c48566e4777cd3370451400000c78eda6a08131d68f4c31d4a76f27bd8fd"},
		"18": {Image: "pgvector/pgvector:pg18", Digest: "sha256:38681dc6eaf55308e2a4c6de392d131652dcfac70e1263e35cd9b5ea3fe39782"},
	},
	// amd64 only; the chart adds the node selector.
	"postgis": {
		"16": {Image: "postgis/postgis:16-3.6", Digest: "sha256:d07ce3f06f657b6516c7511412232e97174d7e9dcf4c9fe520109b682b44a201"},
		"17": {Image: "postgis/postgis:17-3.6", Digest: "sha256:1ac10b2551ba84ae05db8e7da477afcd0a3fede99bcb7705da2ee157390cb095"},
		"18": {Image: "postgis/postgis:18-3.6", Digest: "sha256:4a43e3c3e5d55b9208240fc71db543b79c638766280c625a425bd0a2390989c4"},
	},
}

// NormVariant maps the spelled-out default to the stored one.
func NormVariant(v string) string {
	if v == "standard" {
		return ""
	}
	return v
}

// checkVariantArch refuses a variant whose image runs on none of the nodes
// the addon may use: only postgis, which is published for amd64 alone.
func (s *Service) checkVariantArch(ctx context.Context, req CreateAddonRequest) error {
	if req.Variant != "postgis" || s.Kube == nil || s.Kube.Clientset == nil {
		return nil
	}
	nodes, err := s.Kube.ListNodesOrLive(ctx)
	if err != nil {
		return fmt.Errorf("list nodes: %w", err)
	}
	if have := placement.Archs(req.Placement, nodes); len(have) > 0 && !slices.Contains(have, "amd64") {
		return fmt.Errorf("%w: variant postgis is only published for amd64, and the nodes this addon can use are %s; use variant pgvector or standard, or add an amd64 node", ErrInvalid, strings.Join(have, ", "))
	}
	return nil
}

// checkVariant validates a create request's variant against its other fields.
func checkVariant(req CreateAddonRequest, isExternal bool) error {
	if req.Variant == "" {
		return nil
	}
	majors, ok := postgresVariants[req.Variant]
	switch {
	case !ok:
		return fmt.Errorf("%w: unknown variant %q; supported: standard, %s", ErrInvalid, req.Variant, strings.Join(slices.Sorted(maps.Keys(postgresVariants)), ", "))
	case req.Kind != "postgres":
		return fmt.Errorf("%w: variant only supports kind=postgres", ErrInvalid)
	case isExternal || req.UseInstanceAddon != "":
		return fmt.Errorf("%w: variant only applies to a database kuso runs; install the extension on that server instead", ErrInvalid)
	case req.HA:
		return fmt.Errorf("%w: variant %s is not supported with ha=true", ErrInvalid, req.Variant)
	}
	if _, ok := majors[req.Version]; !ok {
		return fmt.Errorf("%w: variant %s needs version 16, 17 or 18 (the bare major, got %q)", ErrInvalid, req.Variant, req.Version)
	}
	return nil
}

// variantPin is the image pin a new addon starts from; nil without a variant.
func variantPin(variant, version string) *kube.KusoAddonImagePin {
	pin, ok := postgresVariants[variant][version]
	if !ok {
		return nil
	}
	return &pin
}
