package projects

import (
	"errors"
	"testing"
)

func TestRewriteEnvVar_AddonRef(t *testing.T) {
	t.Parallel()
	in := EnvVar{Name: "DATABASE_URL", Value: "${{ pg.DATABASE_URL }}"}
	got, err := RewriteEnvVar(in, nil, nil)
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if got.Value != "" {
		t.Errorf("got value %q, want empty", got.Value)
	}
	if got.ValueFrom == nil {
		t.Fatal("got nil ValueFrom")
	}
	skr, ok := got.ValueFrom["secretKeyRef"].(map[string]any)
	if !ok {
		t.Fatalf("got valueFrom %+v, want secretKeyRef map", got.ValueFrom)
	}
	if skr["name"] != "pg-conn" {
		t.Errorf("name: got %v, want pg-conn", skr["name"])
	}
	if skr["key"] != "DATABASE_URL" {
		t.Errorf("key: got %v, want DATABASE_URL", skr["key"])
	}
}

// TestRewriteEnvVar_ServiceRef covers the Railway-style reference path:
// `${{api.HOST}}` resolves to a literal DNS string when the resolver
// recognises "api" as a service in the project. Also exercises the
// kuso PUBLIC_* extension (browser-reachable URL via the production
// env's host + TLS flag).
func TestRewriteEnvVar_ServiceRef(t *testing.T) {
	t.Parallel()
	resolver := func(name string) (ServiceRef, bool) {
		if name == "api" {
			return ServiceRef{
				FQN:        "myproj-api",
				Port:       8080,
				NS:         "kuso",
				PublicHost: "api.myproj.kuso.sislelabs.com",
				PublicTLS:  true,
			}, true
		}
		return ServiceRef{}, false
	}
	cases := []struct {
		key  string
		want string
	}{
		// HOST/URL/INTERNAL_URL target the production env's Service,
		// which is named <fqn>-production. PORT is always 80 (the
		// Service port, mapped to the env's containerPort).
		{"HOST", "myproj-api-production.kuso.svc.cluster.local"},
		{"PORT", "80"},
		{"URL", "http://myproj-api-production.kuso.svc.cluster.local"},
		{"INTERNAL_URL", "http://myproj-api-production.kuso.svc.cluster.local"},
		{"PUBLIC_HOST", "api.myproj.kuso.sislelabs.com"},
		{"PUBLIC_URL", "https://api.myproj.kuso.sislelabs.com"},
	}
	for _, tc := range cases {
		t.Run(tc.key, func(t *testing.T) {
			in := EnvVar{Name: "X", Value: "${{ api." + tc.key + " }}"}
			got, err := RewriteEnvVar(in, resolver, nil)
			if err != nil {
				t.Fatalf("err: %v", err)
			}
			if got.ValueFrom != nil {
				t.Errorf("got valueFrom %+v, want literal", got.ValueFrom)
			}
			if got.Value != tc.want {
				t.Errorf("got %q, want %q", got.Value, tc.want)
			}
		})
	}
}

// TestRewriteEnvVar_ServiceRef_PublicURL_NoIngress asserts that a
// service without a public host resolves PUBLIC_URL to empty rather
// than falling back to the in-cluster URL. A frontend pointing at
// `${{ worker.PUBLIC_URL }}` would silently hit a closed door — the
// empty string makes the misconfig visible at first request.
func TestRewriteEnvVar_ServiceRef_PublicURL_NoIngress(t *testing.T) {
	t.Parallel()
	resolver := func(name string) (ServiceRef, bool) {
		if name == "worker" {
			return ServiceRef{FQN: "myproj-worker", Port: 8080, NS: "kuso"}, true
		}
		return ServiceRef{}, false
	}
	in := EnvVar{Name: "X", Value: "${{ worker.PUBLIC_URL }}"}
	got, err := RewriteEnvVar(in, resolver, nil)
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if got.Value != "" {
		t.Errorf("got %q, want empty (worker has no ingress)", got.Value)
	}
}

func TestRewriteEnvVar_PassthroughValueFrom(t *testing.T) {
	t.Parallel()
	in := EnvVar{
		Name: "X",
		ValueFrom: map[string]any{
			"secretKeyRef": map[string]any{"name": "other", "key": "K"},
		},
	}
	got, err := RewriteEnvVar(in, nil, nil)
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if got.Name != "X" || got.ValueFrom == nil {
		t.Errorf("got %+v", got)
	}
}

// TestRewriteEnvVar_AllowPendingSpeculativeSecretRef is the regression test
// for the kuso-apply migration bug: a `${{ db.DATABASE_URL }}` ref to an addon
// whose conn Secret doesn't exist yet (provisioned async in the same apply)
// must become a speculative secretKeyRef in pending mode — NOT be left as a
// literal string (which the pod would receive verbatim, crashing Prisma with
// "scheme not recognized"). This is what SetEnvPending (used by apply) relies
// on.
func TestRewriteEnvVar_AllowPendingSpeculativeSecretRef(t *testing.T) {
	t.Parallel()
	// No addon resolver match (conn secret not created yet) + AllowPending.
	noAddon := func(string) (string, bool) { return "", false }
	out, err := RewriteEnvVarWithOpts(
		EnvVar{Name: "DATABASE_URL", Value: "${{ db.DATABASE_URL }}"},
		nil, noAddon, RewriteOpts{AllowPending: true},
	)
	if err != nil {
		t.Fatalf("AllowPending should not error on a pending addon ref: %v", err)
	}
	if out.Value != "" {
		t.Errorf("pending ref must NOT stay a literal value, got %q", out.Value)
	}
	if out.ValueFrom == nil {
		t.Fatalf("pending ref must emit a speculative secretKeyRef, got nil valueFrom")
	}
	ref, _ := out.ValueFrom["secretKeyRef"].(map[string]any)
	if ref == nil || ref["key"] != "DATABASE_URL" {
		t.Errorf("speculative secretKeyRef wrong: %+v", out.ValueFrom)
	}

	// Strict mode (apply's OLD behaviour) errors instead — proving the
	// distinction the fix turns on.
	if _, err := RewriteEnvVarWithOpts(
		EnvVar{Name: "DATABASE_URL", Value: "${{ db.DATABASE_URL }}"},
		nil, noAddon, RewriteOpts{AllowPending: false},
	); err == nil {
		t.Error("strict mode should error on an unresolvable ref (the old apply bug kept it literal via a different path)")
	}
}

// The pending-mode name check had no %w ErrInvalid, so handlers mapped it
// to a bare 500 and the user never saw why the ref was refused.
func TestRewriteEnvVar_PendingBadNameIsErrInvalid(t *testing.T) {
	t.Parallel()
	noAddon := func(string) (string, bool) { return "", false }
	_, err := RewriteEnvVarWithOpts(
		EnvVar{Name: "DATABASE_URL", Value: "${{ My_DB.DATABASE_URL }}"},
		nil, noAddon, RewriteOpts{AllowPending: true},
	)
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("err = %v, want ErrInvalid", err)
	}
}

func TestRewriteEnvVars_Multiple(t *testing.T) {
	in := []EnvVar{
		{Name: "A", Value: "literal"},
		{Name: "B", Value: "${{ pg.URL }}"},
		{Name: "C", Value: ""},
	}
	out, err := RewriteEnvVars(in, nil, nil)
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if len(out) != 3 {
		t.Fatalf("got len %d, want 3", len(out))
	}
	if out[0].Value != "literal" || out[0].ValueFrom != nil {
		t.Errorf("idx 0: got %+v", out[0])
	}
	if out[1].ValueFrom == nil {
		t.Errorf("idx 1: got %+v, want valueFrom set", out[1])
	}
	if out[2].Value != "" {
		t.Errorf("idx 2: got %+v", out[2])
	}
}
