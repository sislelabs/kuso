package auth

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"

	"kuso/server/internal/db"
)

// The production rule: a project editor changes non-production environments
// freely; changing what production runs with needs a project admin. Editors
// may still deploy what production is already set up to run
// (productionRoutes).
//
// It is the environment limit of scope.go with the limit "non-production".
// CheckTokenScope closes every changing request of an editor, so the caller
// counts as a viewer. The request opens once the environments it acts on are
// known and none of them is production (OpenNonProduction), so a route that
// never finds out refuses editors.

// ProductionPolicy reports the instance setting that lets editors change
// production (db.EditorsMayEditProductionSetting).
type ProductionPolicy func(ctx context.Context) (editorsMayEdit bool, err error)

// SetProductionPolicy installs the setting's lookup. Without one, or when it
// fails, editors may not. Call once at startup.
func (i *Issuer) SetProductionPolicy(fn ProductionPolicy) { i.policy = fn }

// ProductionChange is how far a request may change production's objects.
type ProductionChange int

const (
	// ProductionAny is a read, a request that never went through
	// CheckTokenScope, or one the setting or the caller's role allows.
	ProductionAny ProductionChange = iota
	// ProductionServing: which version runs, and that it runs. One of
	// productionRoutes.
	ProductionServing
	// ProductionRevert: production's own config from when a version it
	// already served was live.
	ProductionRevert
	ProductionNone
)

// ErrProduction is a change to production by someone below project admin.
var ErrProduction = errors.New("this would change production, which needs the project admin role")

// productionRoutes are the changing requests a project editor may make on
// production: they run what it is already set up to run, or change nothing
// it runs with. Each handler keeps its own checks (tracked branch, same
// repository, promotion gates).
var productionRoutes = map[string]ProductionChange{
	"POST /api/projects/{project}/services/{service}/builds":                            ProductionServing,
	"POST /api/projects/{project}/services/{service}/builds/{build}/cancel":             ProductionServing,
	"POST /api/projects/{project}/services/{service}/builds/{build}/rollback":           ProductionServing,
	"POST /api/projects/{project}/services/{service}/builds/{build}/retry-release":      ProductionServing,
	"POST /api/projects/{project}/services/{service}/promote":                           ProductionServing,
	"POST /api/projects/{project}/services/{service}/envs/{env}/serving-revert":         ProductionRevert,
	"POST /api/projects/{project}/services/{service}/restart":                           ProductionServing,
	"POST /api/projects/{project}/services/{service}/envs/{env}/domains/{host}/reissue": ProductionServing,
	// A fix makes its API calls through the router, where each one meets
	// the production rule itself (a config undo there still needs an admin).
	"POST /api/projects/{project}/fixes/{playbook}":                                  ProductionServing,
	"POST /api/projects/{project}/services/{service}/wake":                           ProductionServing,
	"POST /api/projects/{project}/services/{service}/crons/{name}/run":               ProductionServing,
	"POST /api/projects/{project}/crons/{name}/run":                                  ProductionServing,
	"POST /api/projects/{project}/services/{service}/errors/{fingerprint}/resolve":   ProductionServing,
	"DELETE /api/projects/{project}/services/{service}/errors/{fingerprint}/resolve": ProductionServing,
	"POST /api/projects/{project}/services/{service}/healthcheck/test":               ProductionServing,
	"POST /api/projects/{project}/services/{service}/vulns/scan":                     ProductionServing,
	"POST /api/projects/{project}/addons/{addon}/vulns/scan":                         ProductionServing,
	// A draft changes nothing that runs; deploying it meets the rule itself.
	"PUT /api/projects/{project}/staged/{service}":    ProductionServing,
	"DELETE /api/projects/{project}/staged/{service}": ProductionServing,
	"DELETE /api/projects/{project}/staged":           ProductionServing,
	"POST /api/alerts/{id}/test":                      ProductionServing,
}

// ProductionRoutes returns a copy of productionRoutes.
func ProductionRoutes() map[string]ProductionChange { return maps.Clone(productionRoutes) }

// gateProduction decides once per request what an editor may do.
func (c *Claims) gateProduction(r *http.Request, pattern string) {
	c.production, c.opened = ProductionAny, ""
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return
	}
	if c.policy != nil && c.editsAnywhere() {
		if open, err := c.policy(r.Context()); err == nil && open {
			return
		}
	}
	c.production = ProductionNone
	if may, ok := productionRoutes[r.Method+" "+pattern]; ok {
		c.production = may
	}
}

// editsAnywhere spares everyone the rule doesn't hold the policy's lookup.
func (c *Claims) editsAnywhere() bool {
	return c.tenancy == nil || slices.ContainsFunc(c.tenancy.ProjectMemberships, func(m db.ProjectMembership) bool {
		return m.Role == db.ProjectRoleEditor && len(m.Environments) == 0
	})
}

// ProductionGated reports an editor's request that may not touch production,
// whether or not it was opened to other environments.
func (c *Claims) ProductionGated(project string) bool {
	return c != nil && c.production == ProductionNone && c.baseRole(project) == db.ProjectRoleEditor
}

// OpenNonProduction opens an editor's request when it acts on at least one
// environment and none of labels is production's. A later call with labels
// that don't qualify closes it again.
func (c *Claims) OpenNonProduction(project string, labels ...string) bool {
	c.opened = ""
	if !coversEnvironments([]string{EnvNonProduction}, labels) {
		return false
	}
	c.opened = project
	return true
}

// LeaveProduction makes an editor's request of productionRoutes one to the
// environments in labels, when none of them is production's: what it may do
// to production is not for reaching it from there.
func (c *Claims) LeaveProduction(project string, labels ...string) {
	if c == nil || c.production != ProductionRevert || c.baseRole(project) != db.ProjectRoleEditor {
		return
	}
	if c.OpenNonProduction(project, labels...) {
		c.production = ProductionNone
	}
}

// AllowServing opens an editor's request to a version production already
// ran, as productionRoutes do. Its handler must have checked that it is one.
func (c *Claims) AllowServing(project string) {
	if c.ProductionGated(project) {
		c.production = ProductionServing
	}
}

// ProductionChange is how far this request may change production's objects,
// for the check of the writes themselves. Callers who reach project only
// through environments never change production.
func (c *Claims) ProductionChange(project string) ProductionChange {
	switch {
	case CallerIsInstanceAdmin(c):
		return ProductionAny
	case c.EnvConfined(project):
		return ProductionNone
	case c.baseRole(project) == db.ProjectRoleEditor:
		return c.production
	}
	return ProductionAny
}

// MayChangeProduction reports whether the production rule would let this
// caller change production's objects in project, whatever the method of the
// request. A read that hands out a credential acting on production asks it.
func (c *Claims) MayChangeProduction(ctx context.Context, project string) bool {
	switch {
	case c == nil:
		return false
	case CallerIsInstanceAdmin(c):
		return true
	case c.EnvConfined(project):
		return false
	}
	switch c.baseRole(project) {
	case db.ProjectRoleAdmin:
		return true
	case db.ProjectRoleEditor:
		if c.policy == nil {
			return false
		}
		open, err := c.policy(ctx)
		return err == nil && open
	}
	return false
}

// ReachesProduction reports whether labels include production's, or one
// that can't be told from it, or are empty.
func ReachesProduction(labels []string) bool {
	return !coversEnvironments([]string{EnvNonProduction}, labels)
}

// ProductionLimited reports whether ProductionChange is less than any for
// some project.
func (c *Claims) ProductionLimited() bool {
	if c == nil || CallerIsInstanceAdmin(c) {
		return false
	}
	return c.production != ProductionAny && c.editsAnywhere() || c.Scope.EnvLimited() || c.tenancyFailed ||
		c.tenancy != nil && slices.ContainsFunc(c.tenancy.ProjectMemberships, func(m db.ProjectMembership) bool { return len(m.Environments) > 0 })
}

// ProductionRefusal is the 403 for a change the rule refuses. instead is the
// command that makes the change elsewhere.
func ProductionRefusal(project, instead string) error {
	return fmt.Errorf("%w. Project editors can deploy %s and change its other environments. Ask a project admin of %s, or make the change outside production: %s", ErrProduction, project, project, instead)
}

// ProductionReadRefusal is the 403 for reading production's data, such as a
// read-only query of its database.
func ProductionReadRefusal(project, instead string) error {
	return fmt.Errorf("reading production's data needs the project admin role. Ask a project admin of %s, or read another environment's: %s", project, instead)
}
