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
	// Data lets a read token run read-only SQL and see plain variable
	// values where its owner may (ReadTokenOwnerHas).
	Data bool `json:"data,omitempty"`
	// ReadProduction lets a token limited to environments also read
	// production as a viewer: status, logs, errors, builds, events and
	// metrics, on GET routes a read token may call. Never variable values,
	// SQL, a shell or any change. Tokens from before it have false.
	ReadProduction bool `json:"readProduction,omitempty"`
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
func NewTokenScope(access string, projects, environments []string, data, readProduction bool) (*TokenScope, error) {
	a := Access(access)
	if a == "" {
		a = AccessFull
	}
	if a.rank() == 0 {
		return nil, fmt.Errorf("%w: access %q must be read, deploy or full", ErrInvalidScope, access)
	}
	if data && a != AccessRead {
		return nil, fmt.Errorf("%w: data access is only for read tokens", ErrInvalidScope)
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
	es, err := environmentNames(environments)
	if err != nil {
		return nil, fmt.Errorf("%w: a token %w", ErrInvalidScope, err)
	}
	if readProduction && len(es) == 0 {
		return nil, fmt.Errorf("%w: reading production is for a token limited to environments; one that isn't already reaches production", ErrInvalidScope)
	}
	if a == AccessFull && len(ps) == 0 && len(es) == 0 {
		return nil, nil
	}
	return &TokenScope{Access: a, Projects: ps, Environments: es, Data: data, ReadProduction: readProduction}, nil
}

// GrantEnvironmentNames validates, sorts and dedupes the environments a
// grant or invite is limited to. Empty is no limit.
func GrantEnvironmentNames(in []string) ([]string, error) {
	out, err := environmentNames(in)
	if err != nil {
		return nil, fmt.Errorf("a grant %w", err)
	}
	return out, nil
}

func environmentNames(in []string) ([]string, error) {
	for _, e := range in {
		if e == productionEnv {
			return nil, errors.New("can't be limited to production; leave the environments out to include it")
		}
		if !scopeProjectRE.MatchString(e) {
			return nil, fmt.Errorf("can't be limited to %q: not an environment name", e)
		}
	}
	out := slices.Clone(in)
	slices.Sort(out)
	out = slices.Compact(out)
	if len(out) > MaxScopeEnvironments {
		return nil, fmt.Errorf("can name at most %d environments", MaxScopeEnvironments)
	}
	return out, nil
}

// EnvLimited reports whether the scope names environments.
func (s *TokenScope) EnvLimited() bool {
	return s != nil && len(s.Environments) > 0
}

// AllowsEnvironment reports whether the scope covers environments with this
// kuso.sislelabs.com/env label. An unlabelled (legacy) environment can't be
// told from production, so an env-limited scope refuses it too.
func (s *TokenScope) AllowsEnvironment(label string) bool {
	return !s.EnvLimited() || coversEnvironment(s.Environments, label)
}

func coversEnvironment(limit []string, label string) bool {
	if label == "" || label == productionEnv {
		return false
	}
	return slices.Contains(limit, label) || slices.Contains(limit, EnvNonProduction)
}

func coversEnvironments(limit, labels []string) bool {
	return len(labels) > 0 && !slices.ContainsFunc(labels, func(l string) bool { return !coversEnvironment(limit, l) })
}

// envState is what an env-limited caller may do within one request.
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

// EnvLimited reports whether the caller's reach into project is limited to
// environments, by the token or by the owner's grants.
func (c *Claims) EnvLimited(project string) bool {
	return c != nil && (c.Scope.EnvLimited() || c.ownerLimited(project))
}

// EnvConfined reports whether the caller acts on project only through the
// environments it is limited to. False for one who also holds a role there
// that covers every environment, unless this request was raised above it.
func (c *Claims) EnvConfined(project string) bool {
	if !c.EnvLimited(project) {
		return false
	}
	return c.Scope.EnvLimited() || c.baseRole(project) == "" || c.grantedIn(project)
}

// GrantEnvironments opens the request to a caller limited to environments
// of project when the limit covers every label and there is at least one.
// Callers pass the labels of all environments the request is about to act
// on. Always true for other callers.
func (c *Claims) GrantEnvironments(project string, labels ...string) bool {
	if !c.EnvLimited(project) {
		return true
	}
	all := labels
	if c.grantedIn(project) {
		all = slices.Concat(c.envLabels, labels)
	}
	c.env, c.prodRead = envDenied, false
	if !c.AllowsEnvironments(project, labels...) {
		if !c.readRoute || !c.readsProduction(project, labels...) {
			return false
		}
		c.prodRead = true
	}
	c.env, c.envProject, c.envLabels = envGranted, project, slices.Clone(all)
	return true
}

// readsProduction reports whether a ReadProduction scope covers labels:
// each one is production or in the scope. Only for an owner with a role on
// every environment of project.
func (c *Claims) readsProduction(project string, labels ...string) bool {
	if c == nil || c.Scope == nil || !c.Scope.ReadProduction || !c.Scope.EnvLimited() || c.ownerLimited(project) || len(labels) == 0 {
		return false
	}
	return !slices.ContainsFunc(labels, func(l string) bool { return l != productionEnv && !coversEnvironment(c.Scope.Environments, l) })
}

// AllowsEnvironments reports whether the caller's limits on project cover
// every label, without opening the request to them.
func (c *Claims) AllowsEnvironments(project string, labels ...string) bool {
	if c.Scope.EnvLimited() && !coversEnvironments(c.Scope.Environments, labels) {
		return false
	}
	return !c.ownerLimited(project) || slices.ContainsFunc(c.limits(project), func(m db.ProjectMembership) bool {
		return coversEnvironments(m.Environments, labels)
	})
}

// SeesEnvironment reports whether a row about the environment labelled
// label of project belongs in a list the caller reads: always, unless the
// caller reaches project only through environments that don't include it.
func (c *Claims) SeesEnvironment(project, label string) bool {
	return !c.EnvConfined(project) || c.AllowsEnvironments(project, label) || c.readsProduction(project, label)
}

// EnvFallback reports whether a request GrantEnvironments refused may go on
// with the role its owner holds on every environment of project.
func (c *Claims) EnvFallback(project string) bool {
	return c != nil && !c.Scope.EnvLimited() && c.baseRole(project) != ""
}

// EnvLimitString is the caller's limit on project, for error messages.
func (c *Claims) EnvLimitString(project string) string {
	if c.Scope.EnvLimited() {
		return "the token has " + c.Scope.String()
	}
	var envs []string
	for _, m := range c.limits(project) {
		envs = append(envs, m.Environments...)
	}
	slices.Sort(envs)
	return fmt.Sprintf("your access to %s is limited to environments %s", project, strings.Join(slices.Compact(envs), ", "))
}

func (c *Claims) grantedIn(project string) bool {
	return c.env == envGranted && c.envProject == project
}

// ownerLimited reports whether the owner holds a role on project only on
// some environments. A tenancy that could not be read counts as limited to
// none.
func (c *Claims) ownerLimited(project string) bool {
	return c.tenancyFailed || len(c.limits(project)) > 0
}

// limits is the owner's env-limited memberships of project.
func (c *Claims) limits(project string) []db.ProjectMembership {
	if c.tenancy == nil {
		return nil
	}
	return limitedMemberships(*c.tenancy, project)
}

func (c *Claims) baseRole(project string) db.ProjectRole {
	if c.tenancy == nil {
		return ""
	}
	return ProjectRoleFor(*c.tenancy, project)
}

func limitedMemberships(t db.GroupTenancy, project string) []db.ProjectMembership {
	if t.InstanceRole == db.InstanceRoleAdmin {
		return nil
	}
	var out []db.ProjectMembership
	for _, m := range t.ProjectMemberships {
		if m.Project == project && len(m.Environments) > 0 {
			out = append(out, m)
		}
	}
	return out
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
	if s.Data {
		out += ", with data"
	}
	if s.ReadProduction {
		out += ", reading production"
	}
	return out
}

// MostProjectRole is the highest role c could act with on project in any
// of its environments, before a request has named one: an upper bound of
// CallerProjectRole.
func MostProjectRole(c *Claims, t db.GroupTenancy, project string) db.ProjectRole {
	role := ProjectRoleFor(t, project)
	for _, m := range limitedMemberships(t, project) {
		role = higherRole(role, m.Role)
	}
	if c == nil || c.Scope == nil || role == "" {
		return role
	}
	switch {
	case !c.Scope.AllowsProject(project):
		return ""
	case c.Scope.Access == AccessRead:
		return db.ProjectRoleViewer
	case c.Scope.Access == AccessDeploy && role == db.ProjectRoleAdmin:
		return db.ProjectRoleEditor
	}
	return role
}

// CallerProjectRole is the caller's effective role on project: the
// owner's live role, capped by the token's scope. An editor counts as a
// viewer in a request the production rule closed (production.go), and
// memberships limited to environments only within what GrantEnvironments
// opened.
func CallerProjectRole(c *Claims, t db.GroupTenancy, project string) db.ProjectRole {
	role := ProjectRoleFor(t, project)
	if c != nil {
		if role == db.ProjectRoleEditor && c.production == ProductionNone && c.opened != project {
			role = db.ProjectRoleViewer
		}
		for _, m := range limitedMemberships(t, project) {
			switch {
			case c.grantedIn(project) && coversEnvironments(m.Environments, c.envLabels):
				role = higherRole(role, m.Role)
			case c.env == envMetadata:
				role = higherRole(role, db.ProjectRoleViewer)
			}
		}
	}
	if c == nil || c.Scope == nil {
		return role
	}
	if role == "" || !c.Scope.AllowsProject(project) {
		return ""
	}
	if c.Scope.EnvLimited() && !c.grantedIn(project) {
		if c.env == envMetadata {
			return db.ProjectRoleViewer
		}
		return ""
	}
	if c.prodRead {
		return db.ProjectRoleViewer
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
	if want == PermSQLRead && ReadTokenOwnerHas(c, t, project, want) {
		return true
	}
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

// ReadTokenOwnerHas reports whether the caller holds a read-access token
// with data access whose owner has want on project, within the token's
// other limits. Such a token runs SQL as its owner may: the server runs it
// in a read-only transaction.
func ReadTokenOwnerHas(c *Claims, t db.GroupTenancy, project string, want Permission) bool {
	if c == nil || c.Scope == nil || c.Scope.Access != AccessRead || !c.Scope.Data {
		return false
	}
	owner, scope := *c, *c.Scope
	scope.Access = AccessFull
	owner.Scope = &scope
	return HasProjectPerm(CallerProjectRole(&owner, t, project), want)
}

// CallerIsInstanceAdmin reports whether the caller may use the instance
// admin bypass. No scoped token may, whoever owns it.
func CallerIsInstanceAdmin(c *Claims) bool {
	return c != nil && c.Scope == nil && Has(c.Permissions, PermSettingsAdmin)
}
