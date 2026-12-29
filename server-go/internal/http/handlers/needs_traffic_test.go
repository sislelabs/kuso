package handlers

import (
	"context"
	"strings"
	"testing"

	"kuso/server/internal/needs"
)

func TestNeedsServerErrors(t *testing.T) {
	t.Parallel()
	var queries []string
	h := &ProjectsHandler{PromByService: func(_ context.Context, q string) (map[string]float64, error) {
		queries = append(queries, q)
		if strings.Contains(q, `code=~"5.."`) {
			return map[string]float64{
				"kuso-shop-web-production-8080@kubernetes": 73,
				"kuso-shop-api-production-80@kubernetes":   4,
				"kuso-shop-web-staging-8080@kubernetes":    15,
				"kuso-shop-jobs-production-80@kubernetes":  36,
			}, nil
		}
		return map[string]float64{
			"kuso-shop-web-production-8080@kubernetes": 76,
			"kuso-shop-api-production-80@kubernetes":   400,
			"kuso-shop-web-staging-8080@kubernetes":    19, // under the floor
			"kuso-shop-jobs-production-80@kubernetes":  40, // already reported as down
		}, nil
	}}
	envs := map[string]needsEnv{
		"kuso/shop-web-production":  {ns: "kuso", cr: "shop-web-production", project: "shop", service: "web", env: "production"},
		"kuso/shop-web-staging":     {ns: "kuso", cr: "shop-web-staging", project: "shop", service: "web", env: "staging"},
		"kuso/shop-api-production":  {ns: "kuso", cr: "shop-api-production", project: "shop", service: "api", env: "production"},
		"kuso/shop-jobs-production": {ns: "kuso", cr: "shop-jobs-production", project: "shop", service: "jobs", env: "production"},
	}
	items, err := h.needsServerErrors(t.Context(), envs, map[string]bool{needs.ID("", "shop", "jobs", "production"): true})
	if err != nil {
		t.Fatal(err)
	}
	if len(queries) != 2 {
		t.Fatalf("one grouped query per series, got %d", len(queries))
	}
	if len(items) != 1 {
		t.Fatalf("want only web production, got %+v", items)
	}
	it := items[0]
	if it.ID != "server-errors:shop:web:production" || it.Severity != needs.Critical {
		t.Fatalf("item = %+v", it)
	}
	if !strings.Contains(it.Cause, "73 of 76 requests") {
		t.Fatalf("cause = %q", it.Cause)
	}
	if len(it.Fixes) == 0 || it.Fixes[0].CLI != "kuso requests shop web --env production --status 5xx --since 15m" {
		t.Fatalf("fixes = %+v", it.Fixes)
	}
}
