package auth

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"kuso/server/internal/db"
)

// Access is how much of its owner's authority an API token may use.
type Access string

const (
	AccessRead   Access = "read"
	AccessDeploy Access = "deploy"
	AccessFull   Access = "full"
)

// rank is 0 for anything unknown, which no route admits.
func (a Access) rank() int {
	switch a {
	case AccessRead:
		return 1
	case AccessDeploy:
		return 2
	case AccessFull:
		return 3
	}
	return 0
}

// TokenScope narrows a token below its owner's live permissions. It is
// carried in the signed claims; a nil scope is an unrestricted token.
// Empty Projects means every project the owner can reach.
type TokenScope struct {
	Access   Access   `json:"access"`
	Projects []string `json:"projects,omitempty"`
}

// MaxScopeProjects keeps the claim small enough for an Authorization
// header.
const MaxScopeProjects = 50

// ErrInvalidScope wraps every scope a token request may not ask for.
var ErrInvalidScope = errors.New("invalid token scope")

var scopeProjectRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// NewTokenScope validates a requested scope. Full access to every
// project is nil, so such a token's claims are what they always were.
func NewTokenScope(access string, projects []string) (*TokenScope, error) {
	a := Access(access)
	if a == "" {
		a = AccessFull
	}
	if a.rank() == 0 {
		return nil, fmt.Errorf("%w: access %q must be read, deploy or full", ErrInvalidScope, access)
	}
	for _, p := range projects {
		if !scopeProjectRE.MatchString(p) {
			return nil, fmt.Errorf("%w: %q is not a project name", ErrInvalidScope, p)
		}
	}
	ps := slices.Clone(projects)
	slices.Sort(ps)
	ps = slices.Compact(ps)
	if len(ps) > MaxScopeProjects {
		return nil, fmt.Errorf("%w: at most %d projects", ErrInvalidScope, MaxScopeProjects)
	}
	if a == AccessFull && len(ps) == 0 {
		return nil, nil
	}
	return &TokenScope{Access: a, Projects: ps}, nil
}

// AllowsProject reports whether the scope covers project.
func (s *TokenScope) AllowsProject(project string) bool {
	if s == nil {
		return true
	}
	return project != "" && (len(s.Projects) == 0 || slices.Contains(s.Projects, project))
}

// String is the scope for audit rows and error messages.
func (s *TokenScope) String() string {
	if s == nil {
		return string(AccessFull) + " access"
	}
	if len(s.Projects) == 0 {
		return string(s.Access) + " access"
	}
	return string(s.Access) + " access, limited to " + strings.Join(s.Projects, ", ")
}

// CallerProjectRole is the caller's effective role on project: the
// owner's live role, capped by the token's scope.
func CallerProjectRole(c *Claims, t db.GroupTenancy, project string) db.ProjectRole {
	role := ProjectRoleFor(t, project)
	if c == nil || c.Scope == nil {
		return role
	}
	if role == "" || !c.Scope.AllowsProject(project) {
		return ""
	}
	switch c.Scope.Access {
	case AccessFull:
		return role
	case AccessDeploy:
		if role == db.ProjectRoleAdmin {
			return db.ProjectRoleEditor
		}
		return role
	case AccessRead:
		return db.ProjectRoleViewer
	}
	return ""
}

// CallerHasProjectPerm is HasProjectPerm for a request's caller. A deploy
// token needs the editor role to deploy, but none of its config or
// secret permissions.
func CallerHasProjectPerm(c *Claims, t db.GroupTenancy, project string, want Permission) bool {
	if !HasProjectPerm(CallerProjectRole(c, t, project), want) {
		return false
	}
	if c == nil || c.Scope == nil || c.Scope.Access != AccessDeploy {
		return true
	}
	switch want {
	case PermProjectRead, PermServicesRead, PermAddonsRead, PermServicesWrite:
		return true
	}
	return false
}

// CallerIsInstanceAdmin reports whether the caller may use the instance
// admin bypass. No scoped token may, whoever owns it.
func CallerIsInstanceAdmin(c *Claims) bool {
	return c != nil && c.Scope == nil && Has(c.Permissions, PermSettingsAdmin)
}
