package auth

import (
	"testing"

	"kuso/server/internal/db"
)

// A read token reads production data with SQL, as its owner may; it gets
// no other admin permission, and an editor's read token no SQL at all.
func TestReadTokenRunsSQLAsItsOwner(t *testing.T) {
	tenancy := func(role db.ProjectRole) db.GroupTenancy {
		return db.GroupTenancy{ProjectMemberships: []db.ProjectMembership{{Project: "shop", Role: role}}}
	}
	read := &Claims{Scope: &TokenScope{Access: AccessRead, Projects: []string{"shop"}}}
	deploy := &Claims{Scope: &TokenScope{Access: AccessDeploy, Projects: []string{"shop"}}}
	for _, c := range []struct {
		name    string
		claims  *Claims
		role    db.ProjectRole
		project string
		perm    Permission
		want    bool
	}{
		{"admin's read token, sql", read, db.ProjectRoleAdmin, "shop", PermSQLRead, true},
		{"admin's read token, secrets", read, db.ProjectRoleAdmin, "shop", PermSecretsRead, false},
		{"admin's read token, shell", read, db.ProjectRoleAdmin, "shop", PermShellExec, false},
		{"editor's read token, sql", read, db.ProjectRoleEditor, "shop", PermSQLRead, false},
		{"admin's read token, other project", read, db.ProjectRoleAdmin, "other", PermSQLRead, false},
		{"admin's deploy token, sql", deploy, db.ProjectRoleAdmin, "shop", PermSQLRead, false},
	} {
		tn := tenancy(c.role)
		if c.project == "other" {
			tn.ProjectMemberships = append(tn.ProjectMemberships, db.ProjectMembership{Project: "other", Role: db.ProjectRoleAdmin})
		}
		if got := CallerHasProjectPerm(c.claims, tn, c.project, c.perm); got != c.want {
			t.Errorf("%s: %t, want %t", c.name, got, c.want)
		}
	}
	if !ReadTokenOwnerHas(read, tenancy(db.ProjectRoleAdmin), "shop", PermSecretsRead) {
		t.Error("ReadTokenOwnerHas: an admin's read token's owner may read secrets")
	}
}
