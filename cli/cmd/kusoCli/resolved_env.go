package kusoCli

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"

	"kuso/pkg/kusoApi"
)

// Shared by `kuso env pull` and `kuso dev`: pick the environment, read its
// plaintext values, and refuse production unless it was asked for.

type resolveOpts struct {
	env        string
	production bool
	yes        bool
}

func resolveEnvForLocalUse(project, service string, o resolveOpts) (*kusoApi.ResolvedEnv, error) {
	env := o.env
	if env == "" {
		if o.production {
			env = "production"
		} else {
			var err error
			if env, err = defaultLocalEnv(project, service); err != nil {
				return nil, err
			}
		}
	}
	if env == "production" && !o.production {
		return nil, needsProduction()
	}
	resp, err := api.GetResolvedEnv(project, service, env)
	if err := checkRespErr(resp, err); err != nil {
		return nil, fmt.Errorf("read environment %s: %w", env, err)
	}
	var out kusoApi.ResolvedEnv
	if err := json.Unmarshal(resp.Body(), &out); err != nil {
		return nil, fmt.Errorf("decode response: %w", err)
	}
	if err := checkLocalProduction(&out, o); err != nil {
		return nil, err
	}
	fmt.Fprintf(os.Stderr, "[kuso] environment: %s\n", out.Name)
	if len(out.Unresolved) > 0 {
		fmt.Fprintf(os.Stderr, "[kuso] not set, the secret or key behind them is missing: %s\n", strings.Join(out.Unresolved, ", "))
	}
	if len(out.Withheld) > 0 {
		fmt.Fprintf(os.Stderr, "[kuso] not set, your access doesn't include their values: %s\n", strings.Join(out.Withheld, ", "))
	}
	return &out, nil
}

// needsProduction names both flags where there is no terminal: the
// confirmation --production leads to would refuse next.
func needsProduction() error {
	return fmt.Errorf("refusing to use production values locally; pass --production%s to do it anyway", yesIfNoTTY())
}

func yesIfNoTTY() string {
	if stdinIsTTYFn() {
		return ""
	}
	return " --yes"
}

// checkLocalProduction also covers a non-production environment whose
// addons production uses: its DATABASE_URL is the production database.
func checkLocalProduction(env *kusoApi.ResolvedEnv, o resolveOpts) error {
	var shared []string
	hits := addonHostsInValues(env)
	for _, a := range env.Addons {
		if a.UsedByProduction && (a.Mounted || hits[a.Host]) {
			shared = append(shared, a.Name)
		}
	}
	switch {
	case !env.Production && len(shared) == 0:
		return nil
	case !o.production && env.Production:
		return needsProduction()
	case !o.production:
		return fmt.Errorf("environment %s uses addons that production uses too (%s), so local code would read and write production data; pass --production%s to do it anyway", env.Name, strings.Join(shared, ", "), yesIfNoTTY())
	}
	what := "production values"
	if !env.Production {
		what = "production addons (" + strings.Join(shared, ", ") + ")"
	}
	if !o.yes && !stdinIsTTYFn() {
		return fmt.Errorf("refusing to put %s on this machine without a confirmation, and there is no terminal to ask in; add --yes to --production to do it anyway", what)
	}
	return confirmDestructive(o.yes, fmt.Sprintf("Use %s on this machine?", what))
}

// defaultLocalEnv picks the service's only named environment, or staging
// when it has several. Previews and production are never picked.
func defaultLocalEnv(project, service string) (string, error) {
	resp, err := api.GetEnvironments(project)
	if err := checkRespErr(resp, err); err != nil {
		return "", fmt.Errorf("list environments: %w", err)
	}
	var envs []map[string]any
	if err := json.Unmarshal(resp.Body(), &envs); err != nil {
		return "", fmt.Errorf("decode environments: %w", err)
	}
	fqn := service
	if !strings.HasPrefix(service, project+"-") {
		fqn = project + "-" + service
	}
	var names []string
	for _, e := range envs {
		spec, name := mapAt(e, "spec"), envGroupOf(e)
		owner := asString(spec["service"])
		if name == "" || name == "production" || asString(spec["kind"]) == "preview" ||
			strings.HasPrefix(name, "preview-pr-") || owner != fqn && owner != fqn+"-"+name {
			continue
		}
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	switch {
	case len(names) == 1:
		return names[0], nil
	case slices.Contains(names, "staging"):
		return "staging", nil
	case len(names) == 0:
		return "", fmt.Errorf("%s/%s has no non-production environment; pass --env <name> (a preview works too), or --production for production", project, service)
	}
	return "", fmt.Errorf("%s/%s has several environments (%s); pick one with --env", project, service, strings.Join(names, ", "))
}
