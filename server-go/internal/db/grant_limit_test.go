package db

import (
	"slices"
	"testing"
)

// A grant's environment limit survives a role change, an older replica's
// re-grant (which knows only the role column) and an inherited role, and an
// older replica reading it sees no role.
func TestProjectGrantEnvironments(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := t.Context()
	seedUser(t, d, "u1")
	set := func(role ProjectRole, envs *[]string) {
		t.Helper()
		if _, err := d.SetProjectGrant(ctx, "p1", "u1", "", role, envs); err != nil {
			t.Fatal(err)
		}
	}
	check := func(what string, role ProjectRole, envs ...string) {
		t.Helper()
		grants, err := d.ListProjectGrants(ctx, "p1")
		if err != nil || len(grants) != 1 || grants[0].RoleOverride != role || !slices.Equal(grants[0].Environments, envs) {
			t.Fatalf("%s: %+v, %v", what, grants, err)
		}
		a, err := d.ListUserAccess(ctx, "u1")
		if err != nil {
			t.Fatal(err)
		}
		m := a.Tenancy().ProjectMemberships
		want := role
		if want == "" {
			want = ProjectRoleViewer
		}
		if len(m) != 1 || m[0].Role != want || !slices.Equal(m[0].Environments, envs) {
			t.Fatalf("%s: memberships %+v", what, m)
		}
	}
	stored := func() (role string) {
		t.Helper()
		if err := d.QueryRowContext(ctx, `SELECT COALESCE("roleOverride", '') FROM "ProjectGrant"`).Scan(&role); err != nil {
			t.Fatal(err)
		}
		return role
	}
	set(ProjectRoleEditor, &[]string{"qa", "staging"})
	check("limited", ProjectRoleEditor, "qa", "staging")
	if r := stored(); r == "editor" || r == "admin" || r == "viewer" || r == "" {
		t.Errorf("an older server would read role %q", r)
	}
	set(ProjectRoleAdmin, nil)
	check("role change keeps the limit", ProjectRoleAdmin, "qa", "staging")
	if r := stored(); r != "limited:admin" {
		t.Errorf("stored role %q", r)
	}
	set("", nil)
	check("inherited role keeps the limit", "", "qa", "staging")
	if _, err := d.ExecContext(ctx, `UPDATE "ProjectGrant" SET "roleOverride" = 'editor'`); err != nil {
		t.Fatal(err)
	}
	check("older replica's re-grant", ProjectRoleEditor, "qa", "staging")
	set(ProjectRoleEditor, &[]string{})
	check("lifted", ProjectRoleEditor)
	set(ProjectRoleEditor, nil)
	check("still unlimited", ProjectRoleEditor)

	// A limit whose environments were lost confers nothing, and a role
	// change doesn't widen it.
	if _, err := d.ExecContext(ctx, `UPDATE "ProjectGrant" SET "roleOverride" = 'limited:admin', environments = NULL`); err != nil {
		t.Fatal(err)
	}
	set(ProjectRoleAdmin, nil)
	if a, err := d.ListUserAccess(ctx, "u1"); err != nil || len(a.Tenancy().ProjectMemberships) != 0 {
		t.Errorf("limit without environments: %+v, %v", a, err)
	}
}

func TestTenancyKeepsLimitedGrantsApart(t *testing.T) {
	t.Parallel()
	a := UserAccess{Grants: []UserAccessGrant{
		{Project: "p1", RoleOverride: ProjectRoleViewer},
		{Project: "p1", RoleOverride: ProjectRoleEditor, Limited: true, Environments: []string{"staging"}},
		{Project: "p1", RoleOverride: ProjectRoleViewer, Limited: true, Environments: []string{"qa"}},
		{Project: "p2", RoleOverride: ProjectRoleAdmin, Limited: true, Environments: []string{"staging"}},
		{Project: "p3", RoleOverride: ProjectRoleAdmin, Limited: true},
	}}
	var got []string
	for _, m := range a.Tenancy().ProjectMemberships {
		got = append(got, m.Project+" "+string(m.Role)+" "+slices.Concat(m.Environments, []string{""})[0])
	}
	if want := []string{"p1 viewer ", "p1 editor staging", "p2 admin staging"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

// Redeeming an invite limited to environments grants exactly that.
func TestRedeemInviteEnvironments(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := t.Context()
	seedUser(t, d, "u1")
	seedInvite(t, d, CreateInviteInput{ID: "i1", Token: "tok", MaxUses: 1, Projects: []InviteProject{
		{Project: "p1", Role: ProjectRoleEditor, Environments: []string{"staging"}}, {Project: "p2", Role: ProjectRoleEditor},
	}})
	invs, err := d.ListInvites(ctx)
	if err != nil || len(invs) != 1 || len(invs[0].Projects) != 2 || invs[0].Projects[0].Role != ProjectRoleEditor ||
		!slices.Equal(invs[0].Projects[0].Environments, []string{"staging"}) || invs[0].Projects[1].Environments != nil {
		t.Fatalf("invites: %+v, %v", invs, err)
	}
	if _, err := d.RedeemInviteExistingUser(ctx, "tok", "u1"); err != nil {
		t.Fatal(err)
	}
	ten, err := d.ListUserTenancy(ctx, "u1")
	if err != nil || len(ten.ProjectMemberships) != 2 {
		t.Fatalf("%+v, %v", ten, err)
	}
	for _, m := range ten.ProjectMemberships {
		if limited := m.Project == "p1"; m.Role != ProjectRoleEditor || limited != slices.Equal(m.Environments, []string{"staging"}) {
			t.Errorf("%+v", m)
		}
	}
}

func TestGroupProjectRolesEnvironments(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := t.Context()
	seedGroupWithRole(t, d, "g1", InstanceRoleViewer)
	if _, err := d.SetProjectGrant(ctx, "p1", "", "g1", ProjectRoleAdmin, &[]string{"staging"}); err != nil {
		t.Fatal(err)
	}
	got, err := d.GroupProjectRoles(ctx, "g1")
	if err != nil || len(got) != 1 || got[0].Role != ProjectRoleAdmin || !slices.Equal(got[0].Environments, []string{"staging"}) {
		t.Errorf("%+v, %v", got, err)
	}
}
