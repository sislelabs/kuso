package coolify

import (
	"fmt"
	"slices"
)

// EnvironmentMove is one Coolify environment that gets a kuso project of
// its own.
type EnvironmentMove struct {
	Project string // Coolify project
	Env     string // Coolify environment
	Name    string // the ProjectName its items now carry
	Count   int
}

// PlaceEnvironments keeps the environments of one Coolify project apart.
// Coolify holds a copy of each app and database per environment; imported
// into one kuso project, staging's app becomes a second production service
// there and mounts production's database Secret. So only a project's
// production environment (or its only one) keeps the project's name; the
// items of every other environment come back with a ProjectName of their
// own, and so land in their own kuso project with their own addons.
func PlaceEnvironments(items []Item) ([]Item, []EnvironmentMove) {
	envs := map[string][]string{}
	names := map[string]bool{}
	for _, it := range items {
		names[it.ProjectName] = true
		if it.ProjectName != "" && !slices.Contains(envs[it.ProjectName], it.EnvName) {
			envs[it.ProjectName] = append(envs[it.ProjectName], it.EnvName)
		}
	}
	keeps := func(project, env string) bool {
		all := envs[project]
		return len(all) == 1 || (env == "production" && slices.Contains(all, "production"))
	}
	out := make([]Item, len(items))
	var moves []EnvironmentMove
	at := map[[2]string]int{}
	for i, it := range items {
		out[i] = it
		if it.ProjectName == "" || keeps(it.ProjectName, it.EnvName) {
			continue
		}
		key := [2]string{it.ProjectName, it.EnvName}
		m, seen := at[key]
		if !seen {
			name := fmt.Sprintf("%s (%s)", it.ProjectName, it.EnvName)
			for names[name] {
				name += " environment"
			}
			names[name] = true
			m = len(moves)
			at[key] = m
			moves = append(moves, EnvironmentMove{Project: it.ProjectName, Env: it.EnvName, Name: name})
		}
		moves[m].Count++
		out[i].ProjectName = moves[m].Name
	}
	return out, moves
}
