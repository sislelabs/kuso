package auth

import (
	"testing"

	"kuso/server/internal/db"
)

func personClaims(ms ...db.ProjectMembership) (*Claims, db.GroupTenancy) {
	t := db.GroupTenancy{ProjectMemberships: ms}
	return &Claims{tenancy: &t}, t
}

// Labels granted one after the other must be covered together: two limited
// roles don't add up to one over both environments.
func TestGrantEnvironmentsAccumulates(t *testing.T) {
	t.Parallel()
	c, ten := personClaims(
		db.ProjectMembership{Project: "a", Role: db.ProjectRoleAdmin, Environments: []string{"qa"}},
		db.ProjectMembership{Project: "a", Role: db.ProjectRoleEditor, Environments: []string{"staging"}},
	)
	if !c.GrantEnvironments("a", "qa") || CallerProjectRole(c, ten, "a") != db.ProjectRoleAdmin {
		t.Error("qa refused")
	}
	if !c.GrantEnvironments("a", "staging") || CallerProjectRole(c, ten, "a") != "" {
		t.Errorf("role over both: %q", CallerProjectRole(c, ten, "a"))
	}
	if c.GrantEnvironments("a", "production") || CallerProjectRole(c, ten, "a") != "" {
		t.Error("a refused grant left the role behind")
	}
}

func TestEnvFallbackKeepsBaseRole(t *testing.T) {
	t.Parallel()
	c, ten := personClaims(
		db.ProjectMembership{Project: "a", Role: db.ProjectRoleViewer},
		db.ProjectMembership{Project: "a", Role: db.ProjectRoleAdmin, Environments: []string{"qa"}},
		db.ProjectMembership{Project: "b", Role: db.ProjectRoleAdmin, Environments: []string{EnvNonProduction}},
	)
	if !c.GrantEnvironments("a", "qa") || !c.EnvConfined("a") || CallerProjectRole(c, ten, "a") != db.ProjectRoleAdmin {
		t.Error("qa refused")
	}
	// The grant is for project a alone.
	if CallerProjectRole(c, ten, "b") != "" {
		t.Error("a grant on one project opened another")
	}
	if c.GrantEnvironments("a", "qa", "production") || !c.EnvFallback("a") || c.EnvConfined("a") ||
		CallerProjectRole(c, ten, "a") != db.ProjectRoleViewer {
		t.Error("production is not read as the unlimited role")
	}
	if c.EnvFallback("b") || !c.EnvConfined("b") || ProjectRoleFor(ten, "b") != "" {
		t.Error("b has no unlimited role")
	}
	if got := ProjectsAccessible(ten); len(got) != 1 || got[0] != "a" {
		t.Errorf("projects in full: %v", got)
	}
	if !HasProjectMembership(ten, "b") || HasProjectMembership(ten, "c") {
		t.Error("membership")
	}
	admin := db.GroupTenancy{InstanceRole: db.InstanceRoleAdmin, ProjectMemberships: ten.ProjectMemberships}
	if ac := (&Claims{tenancy: &admin}); ac.EnvLimited("b") || CallerProjectRole(ac, admin, "b") != db.ProjectRoleAdmin {
		t.Error("an instance admin is limited")
	}
}
