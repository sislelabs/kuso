package kusoCli

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/spf13/cobra"
)

// An environment made with `kuso environment create` (an env group) copies
// every service: staging of web runs as its own service, web-staging. That
// copy is how kuso stores it, not something a user should have to name, so
// every command that takes a service also takes --env and resolves
// "web --env staging" to the copy, and a copy named directly acts in its own
// environment.

const (
	labelEnvGroup  = "kuso.sislelabs.com/env"
	annGroupSource = "kuso.sislelabs.com/env-group-source-service"
)

// envCopy is one service's copy in an environment.
type envCopy struct {
	base, name, group string
}

// envCopyTarget is the copy the running command was resolved to, nil when
// it acts on a plain service.
var envCopyTarget *envCopy

// envCopiesOf reads project's services and returns every env-group copy,
// keyed by its short name.
func envCopiesOf(project string) (map[string]envCopy, []string, error) {
	resp, err := api.GetServices(project)
	if err := checkRespErr(resp, err); err != nil {
		return nil, nil, err
	}
	var items []map[string]any
	if err := json.Unmarshal(resp.Body(), &items); err != nil {
		return nil, nil, fmt.Errorf("decode services: %w", err)
	}
	copies := map[string]envCopy{}
	var all []string
	for _, s := range items {
		name := short(resourceName(s), project)
		all = append(all, name)
		if c, ok := copyOf(s, project); ok {
			copies[name] = c
		}
	}
	return copies, all, nil
}

// copyOf reports whether service s is an env group's copy, and of what.
func copyOf(s map[string]any, project string) (envCopy, bool) {
	meta := mapAt(s, "metadata")
	group := asString(mapAt(meta, "labels")[labelEnvGroup])
	if group == "" || group == "production" {
		return envCopy{}, false
	}
	name := short(resourceName(s), project)
	base := short(asString(mapAt(meta, "annotations")[annGroupSource]), project)
	if base == "" {
		base = strings.TrimSuffix(name, "-"+group)
	}
	return envCopy{base: base, name: name, group: group}, true
}

// copyIn is base's copy in group.
func copyIn(copies map[string]envCopy, base, group string) (envCopy, bool) {
	for _, c := range copies {
		if c.base == base && c.group == group {
			return c, true
		}
	}
	return envCopy{}, false
}

// resolveServiceEnv maps the service and env a user named to the service
// the server knows. hasEnvFlag is false when the command acts on the whole
// service and got --env only from addEnvCopyFlag: then an env other than
// production must be a copy. env "" means the command's default.
func resolveServiceEnv(project, service, env string, hasEnvFlag bool) (*envCopy, error) {
	copies, all, err := envCopiesOf(project)
	if err != nil {
		// The command's own request reports what is wrong.
		return nil, nil
	}
	if s := stripPrefix(service, project+"-"); !slices.Contains(all, service) && slices.Contains(all, s) {
		service = s
	}
	if c, ok := copies[service]; ok {
		if env != "" && env != c.group {
			return nil, fmt.Errorf("%s is the %s environment of %s; to reach %s, name %s with --env %s", service, c.group, c.base, env, c.base, env)
		}
		return &c, nil
	}
	if env == "" || env == "production" {
		return nil, nil
	}
	if c, ok := copyIn(copies, service, env); ok {
		return &c, nil
	}
	if !hasEnvFlag && slices.Contains(all, service) {
		return nil, fmt.Errorf("this command changes the whole service, so --env names only a copy made by 'kuso environment create', and %s has no %s copy. Run it without --env to act on every environment of %s. For one environment's own settings: kuso environment override %s %s --env %s --set <field>=<value>; kuso environment list %s lists the environments", service, env, service, project, service, env, project)
	}
	return nil, nil
}

// serviceArgIndex is the position of the service in c's arguments, or -1.
// An optional [service] counts only when the arguments after it are
// present too.
func serviceArgIndex(c *cobra.Command, args []string) int {
	fields := strings.Fields(c.Use)
	if len(fields) < 3 || fields[1] != "<project>" {
		return -1
	}
	switch fields[2] {
	case "<service>":
		if len(args) > 1 {
			return 1
		}
	case "[service]":
		required := 0
		for _, f := range fields[3:] {
			if strings.HasPrefix(f, "<") {
				required++
			}
		}
		if len(args) >= 2+required {
			return 1
		}
	}
	return -1
}

// envCopySkip are commands with a <service> that must not be resolved:
// promote names its environments with --from/--to, and the environment
// commands manage the base service's own environments.
var envCopySkip = []string{"kuso promote", "kuso environment add", "kuso project env add", "kuso env-group"}

func takesService(c *cobra.Command) bool {
	if !c.Runnable() || c.Annotations[envCopyWrapped] != "" {
		return false
	}
	for _, p := range envCopySkip {
		if c.CommandPath() == p || strings.HasPrefix(c.CommandPath(), p+" ") {
			return false
		}
	}
	fields := strings.Fields(c.Use)
	return len(fields) >= 3 && fields[1] == "<project>" && (fields[2] == "<service>" || fields[2] == "[service]")
}

// envReadCommands, by name, only read a service. Given --env for an
// environment that is not a copy (one made by `kuso environment add`), they
// show the whole service with a note; a command that changes the service is
// refused instead, since it would change every environment.
var envReadCommands = map[string]bool{
	"list": true, "get": true, "show": true, "status": true, "logs": true, "runs": true,
	"wait": true, "branches": true, "drift": true, "detected": true, "example": true,
	"image-check": true, "download": true, "job": true, "builds": true, "services": true, "crons": true,
}

const envCopyWrapped = "kuso.env-copy-wrapped"

// envNameRE is what an environment may be called; anything else is left
// for the command to reject.
var envNameRE = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)

// resolveEnvCopies gives every command that takes a service --env and
// resolves the copy before the command runs.
func resolveEnvCopies(c *cobra.Command) {
	if takesService(c) {
		wrapEnvCopy(c)
	}
	for _, sub := range c.Commands() {
		resolveEnvCopies(sub)
	}
}

func wrapEnvCopy(c *cobra.Command) {
	if c.Annotations == nil {
		c.Annotations = map[string]string{}
	}
	c.Annotations[envCopyWrapped] = "1"
	hasEnvFlag := c.Flags().Lookup("env") != nil || c.InheritedFlags().Lookup("env") != nil
	if !hasEnvFlag {
		c.Flags().String("env", "", "environment (default production)")
	}
	readsService := !hasEnvFlag && envReadCommands[c.Name()]
	run := c.RunE
	c.RunE = func(cmd *cobra.Command, args []string) error {
		envCopyTarget = nil
		i := serviceArgIndex(cmd, args)
		if i < 0 || api == nil {
			return run(cmd, args)
		}
		env, _ := cmd.Flags().GetString("env")
		// A copy's name always has a dash (web-staging); a plain name in
		// production needs no lookup.
		if (env == "" || env == "production") && !strings.Contains(args[i], "-") || env != "" && !envNameRE.MatchString(env) {
			return run(cmd, args)
		}
		target, err := resolveServiceEnv(args[0], args[i], env, hasEnvFlag || readsService)
		if err != nil {
			return err
		}
		if readsService && target == nil && env != "" && env != "production" {
			fmt.Fprintf(cmd.ErrOrStderr(), "note: %s shows the whole service; --env %s does not narrow it\n", cmd.CommandPath(), env)
		}
		// A copy named as itself keeps its own --env default; the waits
		// find its one environment by name.
		if target != nil {
			envCopyTarget = target
			args = slices.Clone(args)
			args[i] = target.name
		}
		return run(cmd, args)
	}
}

// envCopyGroups is "staging" or "qa, staging".
func envCopyGroups(cs []envCopy) string {
	groups := make([]string, len(cs))
	for i, c := range cs {
		groups[i] = c.group
	}
	return strings.Join(groups, ", ")
}

// defaultEnv is the environment a command acts in when --env is env: the
// copy's own one when a copy was named, else production.
func defaultEnv(env string) string {
	switch {
	case env != "":
		return env
	case envCopyTarget != nil:
		return envCopyTarget.group
	}
	return "production"
}

func envWord(n int) string {
	if n == 1 {
		return "environment"
	}
	return "environments"
}

// displayService is how output names svc: a copy by its base service.
func displayService(svc string) string {
	if envCopyTarget != nil && svc == envCopyTarget.name {
		return envCopyTarget.base
	}
	return svc
}
