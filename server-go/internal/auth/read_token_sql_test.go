package auth

import (
	"testing"

	"kuso/server/internal/db"
)

// A read token with data access reads production data with SQL, as its
// owner may; it gets no other admin permission, and an editor's read token
// no SQL at all. Without data access a read token gets neither SQL nor
// plain values, whoever owns it.
func TestReadTokenRunsSQLAsItsOwner(t *testing.T) {
	t.Parallel()
	tenancy := func(role db.ProjectRole) db.GroupTenancy {
		return db.GroupTenancy{ProjectMemberships: []db.ProjectMembership{{Project: "shop", Role: role}}}
	}
	read := &Claims{Scope: &TokenScope{Access: AccessRead, Projects: []string{"shop"}}}
	data := &Claims{Scope: &TokenScope{Access: AccessRead, Projects: []string{"shop"}, Data: true}}
	deploy := &Claims{Scope: &TokenScope{Access: AccessDeploy, Projects: []string{"shop"}, Data: true}}
	for _, c := range []struct {
		name    string
		claims  *Claims
		role    db.ProjectRole
		project string
		perm    Permission
		want    bool
	}{
		{"admin's data read token, sql", data, db.ProjectRoleAdmin, "shop", PermSQLRead, true},
		{"admin's data read token, secrets", data, db.ProjectRoleAdmin, "shop", PermSecretsRead, false},
		{"admin's data read token, shell", data, db.ProjectRoleAdmin, "shop", PermShellExec, false},
		{"editor's data read token, sql", data, db.ProjectRoleEditor, "shop", PermSQLRead, false},
		{"admin's data read token, other project", data, db.ProjectRoleAdmin, "other", PermSQLRead, false},
		{"admin's read token, sql", read, db.ProjectRoleAdmin, "shop", PermSQLRead, false},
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
	if !ReadTokenOwnerHas(data, tenancy(db.ProjectRoleAdmin), "shop", PermSecretsRead) {
		t.Error("ReadTokenOwnerHas: an admin's data read token's owner may read secrets")
	}
	if ReadTokenOwnerHas(read, tenancy(db.ProjectRoleAdmin), "shop", PermSecretsRead) {
		t.Error("ReadTokenOwnerHas: a read token without data access sees plain values")
	}
}
