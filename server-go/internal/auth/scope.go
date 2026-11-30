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
	// Environments limits the token to environments with those names. Empty
	// means every environment. Production is never reachable through a
	// non-empty list.
	Environments []string `json:"environments,omitempty"`
}

// EnvNonProduction in Environments means every environment except
// production.
const EnvNonProduction = "non-production"

const productionEnv = "production"

// MaxScopeEnvironments: see MaxScopeProjects.
const MaxScopeEnvironments = 20

// MaxScopeProjects keeps the claim small enough for an Authorization
// header.
const MaxScopeProjects = 50

// ErrInvalidScope wraps every scope a token request may not ask for.
var ErrInvalidScope = errors.New("invalid token scope")

var scopeProjectRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// NewTokenScope validates a requested scope. Full access to every project
// and environment is nil, so such a token's claims are what they always
// were.
func NewTokenScope(access string, projects, environments []string) (*TokenScope, error) {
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
	for _, e := range environments {
		if e == productionEnv {
			return nil, fmt.Errorf("%w: a token can't be limited to production; leave the environments out to include it", ErrInvalidScope)
		}
		if !scopeProjectRE.MatchString(e) {
			return nil, fmt.Errorf("%w: %q is not an environment name", ErrInvalidScope, e)
		}
	}
	es := slices.Clone(environments)
	slices.Sort(es)
	es = slices.Compact(es)
	if len(es) > MaxScopeEnvironments {
		return nil, fmt.Errorf("%w: at most %d environments", ErrInvalidScope, MaxScopeEnvironments)
	}
	if a == AccessFull && len(ps) == 0 && len(es) == 0 {
		return nil, nil
	}
	return &TokenScope{Access: a, Projects: ps, Environments: es}, nil
}

// EnvLimited reports whether the scope names environments.
func (s *TokenScope) EnvLimited() bool {
	return s != nil && len(s.Environments) > 0
}

// AllowsEnvironment reports whether the scope covers environments with this
// kuso.sislelabs.com/env label. An unlabelled (legacy) environment can't be
// told from production, so an env-limited scope refuses it too.
func (s *TokenScope) AllowsEnvironment(label string) bool {
	if !s.EnvLimited() {
		return true
	}
	if label == "" || label == productionEnv {
		return false
	}
	return slices.Contains(s.Environments, label) || slices.Contains(s.Environments, EnvNonProduction)
}

// envState is what an env-limited token may do within one request.
type envState int

const (
	// envDenied is the zero value, so a handler that never checks the
	// environment refuses the token.
	envDenied envState = iota
	// envMetadata: read project metadata as a viewer.
	envMetadata
	// envGranted: the request acts on environments the scope covers.
	envGranted
)

// EnvLimited reports whether the caller's token is limited to environments.
func (c *Claims) EnvLimited() bool {
	return c != nil && c.Scope.EnvLimited()
}

// GrantEnvironments opens the request to an env-limited token when its
// scope covers every label and there is at least one. Callers pass the
// labels of all environments the request is about to act on. Always true
// for other callers.
func (c *Claims) GrantEnvironments(labels ...string) bool {
	if !c.EnvLimited() {
		return true
	}
	if len(labels) == 0 {
		return false
	}
	for _, l := range labels {
		if !c.Scope.AllowsEnvironment(l) {
			return false
		}
	}
	c.env = envGranted
	return true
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
	out := string(s.Access) + " access"
	if len(s.Projects) > 0 {
		out += ", limited to " + strings.Join(s.Projects, ", ")
	}
	if len(s.Environments) > 0 {
		out += ", environments " + strings.Join(s.Environments, ", ")
	}
	return out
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
	if c.EnvLimited() && c.env != envGranted {
		if c.env == envMetadata {
			return db.ProjectRoleViewer
		}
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
