package kusoCli

import (
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/spf13/cobra"
)

// An environment other than production usually runs on its own copy of
// each database (db-staging for staging's db). Every `kuso db` command
// takes --env and resolves the copy the way the server pairs them, so
// nobody has to know the copy's name.

const (
	annAddonSource     = "kuso.sislelabs.com/env-group-source-addon"
	labelPreviewSource = "kuso.sislelabs.com/preview-source"
)

// addonInEnv is the short name of env's copy of addon, or addon itself
// when env shares it; note says so in that case.
func addonInEnv(project, addon, env string) (name, note string, err error) {
	if env == "" || env == "production" {
		return addon, "", nil
	}
	resp, err := api.GetAddonsForProject(project)
	if err := checkRespErr(resp, err); err != nil {
		return "", "", fmt.Errorf("list addons: %w", err)
	}
	var addons []map[string]any
	if err := json.Unmarshal(resp.Body(), &addons); err != nil {
		return "", "", fmt.Errorf("decode addons: %w", err)
	}
	c, found := envCopyOfAddon(addons, project, addon, env)
	if c != "" || !found {
		// Not found: the command's own 404 lists the project's addons.
		return cmp.Or(c, addon), "", nil
	}
	resp, err = api.GetEnvironments(project)
	if err := checkRespErr(resp, err); err != nil {
		return "", "", fmt.Errorf("list environments: %w", err)
	}
	var envs []map[string]any
	if err := json.Unmarshal(resp.Body(), &envs); err != nil {
		return "", "", fmt.Errorf("decode environments: %w", err)
	}
	groups := []string{"production"}
	for _, e := range envs {
		if g := asString(mapAt(mapAt(e, "metadata"), "labels")[labelEnvGroup]); g != "" && !slices.Contains(groups, g) {
			groups = append(groups, g)
		}
	}
	if !slices.Contains(groups, env) {
		return "", "", fmt.Errorf("%s has no environment %q (environments: %s)", project, env, strings.Join(groups, ", "))
	}
	return addon, fmt.Sprintf("%s has no copy of %s, so it uses production's %s", env, addon, addon), nil
}

// envCopyOfAddon pairs a copy with its source by the source it records,
// falling back to the <addon>-<env> name; mirrors seedSourceForScope in
// server-go/internal/previewdb. An addon that already is env's own is its
// own answer; found is false when the project has no addon called addon.
func envCopyOfAddon(addons []map[string]any, project, addon, env string) (name string, found bool) {
	var source map[string]any
	for _, a := range addons {
		if short(resourceName(a), project) == addon {
			source = a
		}
	}
	if source == nil {
		return "", false
	}
	if asString(mapAt(mapAt(source, "metadata"), "labels")[labelEnvGroup]) == env {
		return addon, true
	}
	kind := asString(mapAt(source, "spec")["kind"])
	byName, fallback := addon+"-"+env, ""
	for _, a := range addons {
		meta := mapAt(a, "metadata")
		labels := mapAt(meta, "labels")
		if asString(labels[labelEnvGroup]) != env || asString(mapAt(a, "spec")["kind"]) != kind {
			continue
		}
		name := short(resourceName(a), project)
		if asString(mapAt(meta, "annotations")[annAddonSource]) == resourceName(source) || asString(labels[labelPreviewSource]) == addon {
			return name, true
		}
		if name == byName {
			fallback = name
		}
	}
	return fallback, true
}

// resolveAddonEnvs gives every `kuso db` command that takes an addon --env.
func resolveAddonEnvs(root *cobra.Command) {
	for _, c := range root.Commands() {
		if c.Name() == "db" {
			wrapAddonEnvs(c)
		}
	}
}

func wrapAddonEnvs(c *cobra.Command) {
	fields := strings.Fields(c.Use)
	if c.RunE != nil && len(fields) >= 3 && fields[1] == "<project>" && fields[2] == "<addon>" &&
		c.Flags().Lookup("env") == nil && c.Annotations[addonEnvWrapped] == "" {
		if c.Annotations == nil {
			c.Annotations = map[string]string{}
		}
		c.Annotations[addonEnvWrapped] = "1"
		c.Flags().String("env", "", "environment whose copy of the addon to use (default production)")
		run := c.RunE
		c.RunE = func(cmd *cobra.Command, args []string) error {
			env, _ := cmd.Flags().GetString("env")
			if len(args) < 2 || api == nil || env == "" || env == "production" {
				return run(cmd, args)
			}
			name, note, err := addonInEnv(args[0], args[1], env)
			if err != nil {
				return err
			}
			if note != "" {
				fmt.Fprintln(os.Stderr, "note: "+note)
			}
			args = slices.Clone(args)
			args[1] = name
			return run(cmd, args)
		}
	}
	for _, sub := range c.Commands() {
		wrapAddonEnvs(sub)
	}
}

const addonEnvWrapped = "kuso.addon-env-wrapped"
