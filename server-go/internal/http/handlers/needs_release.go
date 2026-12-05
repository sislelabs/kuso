package handlers

import (
	"fmt"
	"sort"
	"time"

	"kuso/server/internal/needs"
	"kuso/server/internal/notify"
)

// needsReleaseHooks lists image deploys held back because their release
// hook failed. They leave no build record, so needsBuilds never sees them.
func needsReleaseHooks(envs map[string]needsEnv) []needs.Item {
	var out []needs.Item
	for _, e := range envs {
		if e.releaseFailure == "" || e.spec == nil || e.spec.PendingImage == nil {
			continue
		}
		tag := e.spec.PendingImage.Tag
		envFlag := ""
		if e.env != "" && e.env != "production" {
			envFlag = " --env " + e.env
		}
		settings := notify.ServiceLink(e.project, e.service, "settings", e.env)
		it := needs.Item{
			ID:   needs.ID(needs.KindBuildFailing, e.project, e.service, "release-"+e.env),
			Kind: needs.KindBuildFailing, Severity: needs.High,
			Project: e.project, Service: e.service, Env: e.env, Episode: e.spec.PendingImage.TagRef(),
			Title:  fmt.Sprintf("%s (%s): the release hook of %s failed", e.service, e.env, tag),
			Cause:  "The " + e.releaseFailure + ".",
			Impact: "The new image is not serving, and the database may be half-migrated.",
			Fixes: []needs.Fix{
				needs.CommandFix("Deploy a fixed image", fmt.Sprintf("kuso deploy image %s %s%s --tag <fixed tag> --wait", e.project, e.service, envFlag), notify.ServiceLink(e.project, e.service, "deployments", e.env)),
				needs.CommandFix("Change the release command", fmt.Sprintf("kuso service set %s %s --release-cmd '<command>'", e.project, e.service), settings),
			},
		}
		if t, err := time.Parse(time.RFC3339, e.releaseFailedAt); err == nil {
			it.Since = timePtr(t)
		}
		if e.env != "production" {
			it.Severity = needs.Medium
		}
		out = append(out, it)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}
