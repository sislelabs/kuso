package auth

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/golang-jwt/jwt/v5"

	"kuso/server/internal/db"
)

func TestNewTokenScopeEnvironments(t *testing.T) {
	t.Parallel()
	s, err := NewTokenScope("", nil, []string{"staging", "qa", "qa"}, false, false)
	if err != nil || s == nil || s.String() != "full access, environments qa, staging" {
		t.Fatalf("got %v, %v", s, err)
	}
	if s, err := NewTokenScope("deploy", []string{"a"}, []string{EnvNonProduction}, false, false); err != nil || s.String() != "deploy access, limited to a, environments non-production" {
		t.Fatalf("got %v, %v", s, err)
	}
	for _, bad := range []string{"production", "", "*", "Staging", "a/b"} {
		if _, err := NewTokenScope("", nil, []string{bad}, false, false); !errors.Is(err, ErrInvalidScope) {
			t.Errorf("%q: err = %v, want ErrInvalidScope", bad, err)
		}
	}
	many := make([]string, MaxScopeEnvironments+1)
	for i := range many {
		many[i] = "e" + strings.Repeat("x", i)
	}
	if _, err := NewTokenScope("", nil, many, false, false); !errors.Is(err, ErrInvalidScope) {
		t.Errorf("%d environments accepted", len(many))
	}
}

// ReadProduction only widens a token limited to environments, and a claim
// signed before it existed reads as false.
func TestNewTokenScopeReadProduction(t *testing.T) {
	t.Parallel()
	s, err := NewTokenScope("full", []string{"a"}, []string{EnvNonProduction}, false, true)
	if err != nil || !s.ReadProduction || s.String() != "full access, limited to a, environments non-production, reading production" {
		t.Fatalf("got %v, %v", s, err)
	}
	if _, err := NewTokenScope("read", []string{"a"}, nil, false, true); !errors.Is(err, ErrInvalidScope) {
		t.Fatalf("a token reaching every environment took readProduction: %v", err)
	}
	var old TokenScope
	if err := json.Unmarshal([]byte(`{"access":"full","environments":["non-production"]}`), &old); err != nil || old.ReadProduction {
		t.Fatalf("old claim: %+v %v", old, err)
	}
	if b, _ := json.Marshal(TokenScope{Access: AccessFull}); strings.Contains(string(b), "readProduction") {
		t.Fatalf("a scope without it still carries the field: %s", b)
	}
}

func TestAllowsEnvironment(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		envs  []string
		label string
		want  bool
	}{
		{nil, "production", true},
		{[]string{"staging"}, "staging", true},
		{[]string{"staging"}, "qa", false},
		{[]string{"staging"}, "production", false},
		{[]string{"staging"}, "", false},
		{[]string{EnvNonProduction}, "preview-pr-7", true},
		{[]string{EnvNonProduction}, "production", false},
		{[]string{EnvNonProduction}, "", false},
		// Not issuable, but a claim naming it must not work either.
		{[]string{"production"}, "production", false},
		{[]string{"staging"}, EnvNonProduction, false},
	} {
		if got := (&TokenScope{Access: AccessFull, Environments: c.envs}).AllowsEnvironment(c.label); got != c.want {
			t.Errorf("%v allows %q = %v", c.envs, c.label, got)
		}
	}
}

// A server that knows scopes but not environments strips ".scoped" and
// looks the rest up; it must find no key. The kid and the claim must agree
// in every direction.
func TestEnvScopedTokenKid(t *testing.T) {
	t.Parallel()
	iss, _ := NewIssuer("test-secret", 0)
	env := &TokenScope{Access: AccessFull, Environments: []string{"staging"}}
	plain := &TokenScope{Access: AccessFull, Projects: []string{"a"}}
	tok, _ := iss.Sign(Claims{UserID: "u", Scope: env})
	hdr, _, err := jwt.NewParser().ParseUnverified(tok, &Claims{})
	if err != nil {
		t.Fatal(err)
	}
	kid, _ := hdr.Header["kid"].(string)
	if old, _ := strings.CutSuffix(kid, ".scoped"); old == KeyID("test-secret") {
		t.Errorf("kid %q would verify on a server without environments", kid)
	}
	c, err := iss.Verify(tok)
	if err != nil || !c.EnvLimited("a") || len(c.Permissions) != 0 {
		t.Fatalf("env-scoped token: %+v, %v", c, err)
	}
	for _, forged := range []struct {
		suffix string
		scope  *TokenScope
	}{
		{"", env}, {scopedKidSuffix, env},
		{"", plain}, {envScopedKidSuffix, plain},
		{scopedKidSuffix, nil}, {envScopedKidSuffix, nil},
		{scopedKidSuffix + envScopedKidSuffix, env}, {envScopedKidSuffix + scopedKidSuffix, plain},
	} {
		j := jwt.NewWithClaims(jwt.SigningMethodHS256, Claims{UserID: "u", Scope: forged.scope})
		j.Header["kid"] = KeyID("test-secret") + forged.suffix
		s, _ := j.SignedString([]byte("test-secret"))
		if _, err := iss.Verify(s); err == nil {
			t.Errorf("suffix %q with scope %v verified", forged.suffix, forged.scope)
		}
	}
	ticket, _ := iss.SignWSTicket(*c, "/ws/projects/a/services/s/logs")
	if tc, err := iss.Verify(ticket); err != nil || !tc.EnvLimited("a") {
		t.Errorf("ticket lost the environments: %+v, %v", tc, err)
	}
	next, _ := NewIssuer("next-secret", 0)
	next.SetPreviousSecrets([]string{"test-secret"})
	if rc, err := next.Verify(tok); err != nil || !rc.EnvLimited("a") {
		t.Errorf("after secret rotation: %+v, %v", rc, err)
	}
}

func TestEnvLimitedCallerRole(t *testing.T) {
	t.Parallel()
	admin := db.GroupTenancy{InstanceRole: db.InstanceRoleAdmin}
	claims := func(a Access) *Claims {
		return &Claims{Scope: &TokenScope{Access: a, Environments: []string{"staging"}}}
	}
	c := claims(AccessFull)
	if r := CallerProjectRole(c, admin, "a"); r != "" {
		t.Errorf("before any check: role %q", r)
	}
	for _, labels := range [][]string{nil, {"production"}, {""}, {"staging", "production"}, {"staging", "qa"}} {
		if c.GrantEnvironments("a", labels...) || CallerProjectRole(c, admin, "a") != "" {
			t.Errorf("%v granted", labels)
		}
	}
	if !c.GrantEnvironments("a", "staging") || CallerProjectRole(c, admin, "a") != db.ProjectRoleAdmin {
		t.Error("staging refused")
	}
	meta := claims(AccessFull)
	meta.env = envMetadata
	if CallerProjectRole(meta, admin, "a") != db.ProjectRoleViewer || CallerHasProjectPerm(meta, admin, "a", PermSecretsRead) {
		t.Error("metadata reads are more than a viewer's")
	}
	dep := claims(AccessDeploy)
	dep.GrantEnvironments("a", "staging")
	if CallerProjectRole(dep, admin, "a") != db.ProjectRoleEditor || CallerHasProjectPerm(dep, admin, "a", PermSecretsRead) {
		t.Error("deploy access widened by the environment")
	}
	iss, _ := NewIssuer("test-secret", 0)
	tok, _ := iss.Sign(*c)
	if rc, _ := iss.Verify(tok); rc == nil || CallerProjectRole(rc, admin, "a") != "" {
		t.Error("a signed token carried a grant")
	}
	lim := &Claims{Scope: &TokenScope{Access: AccessFull, Projects: []string{"b"}, Environments: []string{"staging"}}}
	lim.GrantEnvironments("a", "staging")
	if CallerProjectRole(lim, admin, "a") != "" {
		t.Error("project limit dropped")
	}
}
