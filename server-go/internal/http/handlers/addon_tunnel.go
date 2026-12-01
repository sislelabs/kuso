package handlers

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"kuso/server/internal/addons"
	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	"kuso/server/internal/kube"
)

// errTunnelRefused is an addon the caller may not connect to directly.
var errTunnelRefused = errors.New("forbidden")

// addonTunnels decides who may reach an addon directly: open a tunnel to it
// and, to log in there, read its connection values.
//
//   - Instance admins: any addon, and the shared instance servers, which
//     hold every project's databases.
//   - Project admins: any addon of the project.
//   - Project editors: an addon that belongs to a non-production environment
//     and that production doesn't use. Any other may hold production's data,
//     or have held it until an editor unsubscribed production from it.
//   - Callers limited to environments: an addon that is one of those
//     environments' own (addonEnvTargets) and that production doesn't use.
type addonTunnels struct {
	Kube      *kube.Client
	Namespace string
	DB        *db.DB
	// Production is projects.Service.ProductionAddons.
	Production func(ctx context.Context, project string) (map[string]bool, error)
}

// instanceServersProject owns the instance-shared database servers.
const instanceServersProject = "kuso-instance"

// check returns nil when the caller may reach the addon. A caller limited to
// environments must have been granted one in this request.
func (t *addonTunnels) check(ctx context.Context, project, addon string) error {
	claims, ok := auth.ClaimsFromContext(ctx)
	if !ok {
		return errTunnelRefused
	}
	if auth.CallerIsInstanceAdmin(claims) {
		return nil
	}
	if project == instanceServersProject {
		return fmt.Errorf("%w: the shared instance servers need an instance admin", errTunnelRefused)
	}
	if !callerHasProjectPerm(ctx, t.DB, project, auth.PermAddonsWrite) {
		return fmt.Errorf("%w: connecting to an addon needs the project editor role", errTunnelRefused)
	}
	confined := claims.EnvConfined(project)
	if !confined && callerCanReadSecrets(ctx, t.DB, project) {
		return nil
	}
	if t.Kube == nil || t.Production == nil {
		return errTunnelRefused
	}
	ns := projectNamespace(ctx, t.Kube, t.Namespace, project)
	if ns == "" {
		return errTunnelRefused
	}
	a, err := t.Kube.GetKusoAddon(ctx, ns, addons.CRName(project, addon))
	if err != nil || a.Spec.Project != project {
		return fmt.Errorf("%w: connecting to this addon needs the project admin role", errTunnelRefused)
	}
	if isExternalAddon(a) || isInstanceAddon(a) {
		return fmt.Errorf("%w: an external addon, or a database on a shared server, needs the project admin role", errTunnelRefused)
	}
	if confined {
		labels, err := addonEnvTargets(t.Kube, t.Namespace, project, addon)(ctx)
		if err != nil || !claims.AllowsEnvironments(project, labels...) {
			return fmt.Errorf("%w: %s, and this addon isn't one environment's own", errTunnelRefused, claims.EnvLimitString(project))
		}
	}
	inProduction, err := t.Production(ctx, project)
	if err != nil {
		return fmt.Errorf("%w: could not tell whether production uses this addon, try again", errTunnelRefused)
	}
	switch label := a.Labels[kube.LabelEnv]; {
	case inProduction[a.Name]:
		return fmt.Errorf("%w: production uses this addon, so connecting to it needs the project admin role", errTunnelRefused)
	case label == "" || label == "production" || a.Spec.RestoreFrom != nil:
		return fmt.Errorf("%w: this addon doesn't belong to a non-production environment, so connecting to it needs the project admin role", errTunnelRefused)
	}
	return nil
}

// productionAddonsTTL is how long a tunnel's check may rely on the last look
// at what production uses: an app opens its whole connection pool at once.
const productionAddonsTTL = 5 * time.Second

// cachedProductionAddons is fn with each project's answer reused for productionAddonsTTL.
func cachedProductionAddons(fn func(ctx context.Context, project string) (map[string]bool, error)) func(context.Context, string) (map[string]bool, error) {
	type entry struct {
		mu   sync.Mutex
		at   time.Time
		uses map[string]bool
	}
	var mu sync.Mutex
	entries := map[string]*entry{}
	return func(ctx context.Context, project string) (map[string]bool, error) {
		mu.Lock()
		e := entries[project]
		if e == nil {
			e = &entry{}
			entries[project] = e
		}
		mu.Unlock()
		e.mu.Lock()
		defer e.mu.Unlock()
		if e.uses != nil && time.Since(e.at) < productionAddonsTTL {
			return e.uses, nil
		}
		uses, err := fn(ctx, project)
		if err != nil {
			return nil, err
		}
		e.at, e.uses = time.Now(), uses
		return uses, nil
	}
}
