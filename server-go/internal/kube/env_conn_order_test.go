package kube

import (
	"cmp"
	"reflect"
	"testing"
)

// Kubernetes envFrom is last-source-wins on duplicate keys. Every postgres
// addon publishes the same keys (DATABASE_URL, DIRECT_URL, POSTGRES_*), so
// when an env mounts both its OWN clone (gadgets-db-staging-conn) and a
// project-level addon (gadgets-psdb-conn), whichever is listed last decides
// which database the pod talks to. The list was alphabetical, so
// "psdb" beat "db-staging" by spelling — and gadgets-api-staging ran its
// migration release hook against production's DIRECT_URL.
//
// The env's own clone was minted FOR it; it must win. Order clones last.
func TestCloneConnsLast(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name          string
		scope         string
		serviceSecret string
		in            []string
		want          []string
	}{
		{
			name:  "named env: own clone moves after a project-level addon of the same kind",
			scope: "staging",
			in:    []string{"gadgets-cache-staging-conn", "gadgets-db-staging-conn", "gadgets-api-secrets", "gadgets-psdb-conn"},
			want:  []string{"gadgets-api-secrets", "gadgets-psdb-conn", "gadgets-cache-staging-conn", "gadgets-db-staging-conn"},
		},
		{
			name:  "preview env: clone is named -pr-N although the scope is preview-pr-N",
			scope: "preview-pr-52",
			in:    []string{"gadgets-db-pr-52-conn", "gadgets-psdb-conn", "gadgets-api-preview-pr-52-secrets"},
			want:  []string{"gadgets-psdb-conn", "gadgets-api-preview-pr-52-secrets", "gadgets-db-pr-52-conn"},
		},
		{
			name:  "production has no clones; order untouched",
			scope: "production",
			in:    []string{"gadgets-cache-conn", "gadgets-psdb-conn", "gadgets-api-secrets"},
			want:  []string{"gadgets-cache-conn", "gadgets-psdb-conn", "gadgets-api-secrets"},
		},
		{
			name:  "relative order among clones and among non-clones is stable",
			scope: "staging",
			in:    []string{"b-staging-conn", "z-conn", "a-staging-conn", "y-conn"},
			want:  []string{"z-conn", "y-conn", "b-staging-conn", "a-staging-conn"},
		},
		{
			name:  "a read-only key beats the service's Secret, not the env's own",
			scope: "staging",
			in:    []string{"a-files-readonly", "a-cache-conn", "a-web-secrets", "a-web-staging-secrets", "a-db-staging-conn"},
			want:  []string{"a-cache-conn", "a-web-secrets", "a-files-readonly", "a-web-staging-secrets", "a-db-staging-conn"},
		},
		{
			name:          "a service of an env group, named after the env",
			scope:         "staging",
			serviceSecret: "a-web-staging-secrets",
			in:            []string{"a-files-readonly", "a-web-staging-secrets", "a-web-staging-staging-secrets"},
			want:          []string{"a-web-staging-secrets", "a-files-readonly", "a-web-staging-staging-secrets"},
		},
		{
			name:  "a read-only key without the service's Secret stays where it is",
			scope: "preview-pr-5",
			in:    []string{"a-files-readonly", "a-cache-conn", "a-web-pr-5-secrets"},
			want:  []string{"a-files-readonly", "a-cache-conn", "a-web-pr-5-secrets"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			serviceSecret := cmp.Or(tc.serviceSecret, "a-web-secrets")
			got := CloneConnsLast(tc.in, tc.scope, serviceSecret)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("CloneConnsLast(%v, %q)\n got %v\nwant %v", tc.in, tc.scope, got, tc.want)
			}
		})
	}
}

func TestIsEnvScopedConn(t *testing.T) {
	t.Parallel()
	if !IsEnvScopedConn("gadgets-db-staging-conn", "staging") {
		t.Error("named-env clone not recognised")
	}
	if !IsEnvScopedConn("gadgets-db-pr-52-conn", "preview-pr-52") {
		t.Error("preview clone (-pr-N name, preview-pr-N scope) not recognised")
	}
	if IsEnvScopedConn("gadgets-psdb-conn", "staging") {
		t.Error("project-level conn misclassified as a clone")
	}
	if IsEnvScopedConn("gadgets-api-staging-secrets", "staging") {
		t.Error("a per-env managed secret is not an addon conn")
	}
	if IsEnvScopedConn("gadgets-db-staging-conn", "production") {
		t.Error("another env's clone is not this env's")
	}
}

func TestServiceSecretWins_KeepsTheEnvsOwnSecretLast(t *testing.T) {
	t.Parallel()
	got := ServiceSecretWins([]string{"a-web-secrets", "a-testdb-conn", "a-web-staging-secrets", "a-cache-conn"}, "staging", "a-web-secrets", map[string]bool{"a-testdb-conn": true})
	want := []string{"a-cache-conn", "a-web-secrets", "a-testdb-conn", "a-web-staging-secrets"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}
