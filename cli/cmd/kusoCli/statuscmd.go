package kusoCli

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	"kuso/pkg/kusoApi"

	"github.com/spf13/cobra"
)

var statusOutput string

func init() {
	rootCmd.AddCommand(statusCmd)
	statusCmd.Flags().StringVarP(&statusOutput, "output", "o", "table", "output format: table | json")
}

// statusCmd prints a one-screen view of the project + every service +
// its production env. Pulls from the rollup endpoint /api/projects/{p}.
//
// If the working directory has a kuso.yml we use its `project:` value
// by default; otherwise the user passes the name explicitly.
var statusCmd = &cobra.Command{
	Use:     "status [project]",
	Args:    cobra.MaximumNArgs(1),
	Short:   "Show the project rollup: services, URLs, replicas, last build, addons.",
	Example: "  kuso status\n  kuso status my-product",
	RunE: func(cmd *cobra.Command, args []string) error {
		project := ""
		if len(args) > 0 {
			project = args[0]
		} else if path, note, err := resolveManifestPath("."); err == nil {
			// Accept BOTH manifest names via the shared resolver so
			// zero-arg status agrees with apply/init.
			if note != "" {
				fmt.Fprintln(os.Stderr, "note:", note)
			}
			if body, rerr := os.ReadFile(path); rerr == nil {
				project = readProjectFromYAML(body)
			}
		}
		if project == "" {
			return asUsage(fmt.Errorf("pass <project> or run from a directory containing kuso.yml (or kuso.yaml)"))
		}
		resp, err := api.GetProjectFull(project)
		if err == nil && resp.StatusCode() == 404 {
			return &apiError{msg: fmt.Sprintf("project %q not found", project), status: 404, code: "not_found"}
		}
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("status: %w", err)
		}

		var rollup struct {
			Project struct {
				Metadata struct {
					Name string `json:"name"`
				} `json:"metadata"`
				Spec struct {
					BaseDomain    string                      `json:"baseDomain"`
					NetworkPolicy *statusProjectNetworkPolicy `json:"networkPolicy,omitempty"`
				} `json:"spec"`
			} `json:"project"`
			Services []struct {
				Metadata struct {
					Name string `json:"name"`
				} `json:"metadata"`
				Spec struct {
					Runtime string `json:"runtime"`
					Port    int    `json:"port"`
				} `json:"spec"`
			} `json:"services"`
			Environments []struct {
				Metadata struct {
					Name string `json:"name"`
				} `json:"metadata"`
				Spec struct {
					Service string `json:"service"`
					Kind    string `json:"kind"`
					Host    string `json:"host"`
					Branch  string `json:"branch"`
					Image   *struct {
						Tag string `json:"tag"`
					} `json:"image,omitempty"`
					// Set only when the env is protected / in maintenance.
					BasicAuthSecret string                  `json:"basicAuthSecret,omitempty"`
					Maintenance     *kusoApi.EnvMaintenance `json:"maintenance,omitempty"`
				} `json:"spec"`
				Status map[string]any `json:"status"`
			} `json:"environments"`
		}
		if err := json.Unmarshal(resp.Body(), &rollup); err != nil {
			return fmt.Errorf("decode: %w", err)
		}
		pname := rollup.Project.Metadata.Name
		// An environment's copy of a service (web-staging) shows as that
		// environment of its service (web), not as a service of its own.
		var raw struct {
			Services     []map[string]any `json:"services"`
			Environments []map[string]any `json:"environments"`
		}
		_ = json.Unmarshal(resp.Body(), &raw)
		copies := map[string]envCopy{}
		for _, s := range raw.Services {
			if c, ok := copyOf(s, pname); ok {
				copies[resourceName(s)] = c
			}
		}
		envGroup, envBase := map[string]string{}, map[string]string{}
		for _, e := range raw.Environments {
			if g := asString(mapAt(mapAt(e, "metadata"), "labels")[labelEnvGroup]); g != "" {
				envGroup[resourceName(e)] = g
			}
			envBase[resourceName(e)] = envBaseService(e, pname)
		}
		envName := func(crName, service, kind string) string {
			if g := envGroup[crName]; g != "" {
				return g
			}
			return envShortName(crName, service, kind)
		}

		// The server lists in cache order, which changes between calls.
		sort.Slice(rollup.Services, func(i, j int) bool {
			return rollup.Services[i].Metadata.Name < rollup.Services[j].Metadata.Name
		})
		sort.SliceStable(rollup.Environments, func(i, j int) bool {
			a, b := rollup.Environments[i], rollup.Environments[j]
			if (a.Spec.Kind == "production") != (b.Spec.Kind == "production") {
				return a.Spec.Kind == "production"
			}
			return a.Metadata.Name < b.Metadata.Name
		})

		if statusOutput == "json" {
			// Re-emit the parsed shape so scripts get a stable schema
			// even if the server adds fields later, plus the per-service
			// last build and the addons the table shows (they were
			// missing, so scripts couldn't get the advertised rollup).
			type svcOut struct {
				Name      string       `json:"name"`
				Metadata  any          `json:"metadata"`
				Spec      any          `json:"spec"`
				LastBuild *statusBuild `json:"lastBuild"`
				// EnvironmentOf is set on an environment's copy of a service:
				// the service it is that environment of.
				EnvironmentOf string `json:"environmentOf,omitempty"`
			}
			doc := struct {
				Project      any              `json:"project"`
				Services     []svcOut         `json:"services"`
				Environments any              `json:"environments"`
				Addons       []map[string]any `json:"addons"`
			}{Project: rollup.Project, Services: []svcOut{}, Addons: []map[string]any{}}
			type envOut struct {
				Name        string         `json:"name"`
				ServiceName string         `json:"serviceName"`
				Metadata    any            `json:"metadata"`
				Spec        any            `json:"spec"`
				Status      map[string]any `json:"status"`
			}
			envs := []envOut{}
			for _, e := range rollup.Environments {
				envs = append(envs, envOut{
					Name:        envName(e.Metadata.Name, e.Spec.Service, e.Spec.Kind),
					ServiceName: envBase[e.Metadata.Name],
					Metadata:    e.Metadata, Spec: e.Spec, Status: e.Status,
				})
			}
			doc.Environments = envs
			for _, s := range rollup.Services {
				so := svcOut{Name: short(s.Metadata.Name, rollup.Project.Metadata.Name), Metadata: s.Metadata, Spec: s.Spec, EnvironmentOf: copies[s.Metadata.Name].base}
				if br, err := api.ListBuilds(project, short(s.Metadata.Name, rollup.Project.Metadata.Name)); err == nil && br.StatusCode() < 300 {
					var builds []statusBuild
					if json.Unmarshal(br.Body(), &builds) == nil {
						so.LastBuild = latestBuild(builds)
					}
				}
				doc.Services = append(doc.Services, so)
			}
			if ar, err := api.GetAddonsForProject(project); err == nil && ar.StatusCode() < 300 {
				_ = json.Unmarshal(ar.Body(), &doc.Addons)
			}
			return jsonOut(doc)
		}

		fmt.Printf("project %s\n", rollup.Project.Metadata.Name)
		if rollup.Project.Spec.BaseDomain != "" {
			fmt.Printf("  base   %s\n", rollup.Project.Spec.BaseDomain)
		}
		if w := isolationWarning(rollup.Project.Metadata.Name, rollup.Project.Spec.NetworkPolicy); w != "" {
			fmt.Printf("  warning: %s\n", w)
		}
		for _, s := range rollup.Services {
			if _, isCopy := copies[s.Metadata.Name]; isCopy {
				continue
			}
			svcShort := short(s.Metadata.Name, pname)
			fmt.Printf("\nservice %s   runtime=%s port=%d\n", svcShort, s.Spec.Runtime, s.Spec.Port)
			// An image service tracks no branch and has no builds.
			built := s.Spec.Runtime != "image"
			buildsOf := []envCopy{{base: svcShort, name: svcShort}}
			for _, c := range copies {
				if c.base == svcShort {
					buildsOf = append(buildsOf, c)
				}
			}
			sort.Slice(buildsOf[1:], func(i, j int) bool { return buildsOf[1+i].group < buildsOf[1+j].group })
			buildLists := map[string][]statusBuild{}
			var allBuilds []statusBuild
			for _, c := range buildsOf {
				if !built {
					break
				}
				br, err := api.ListBuilds(project, c.name)
				if err != nil || br.StatusCode() >= 300 {
					continue
				}
				var builds []statusBuild
				if json.Unmarshal(br.Body(), &builds) != nil {
					continue
				}
				buildLists[c.name] = builds
				allBuilds = append(allBuilds, builds...)
			}
			for _, e := range rollup.Environments {
				if envBase[e.Metadata.Name] != svcShort {
					continue
				}
				phase, _ := e.Status["phase"].(string)
				if phase == "" {
					phase = "unknown"
				}
				url, _ := e.Status["url"].(string)
				replicaInfo := "-"
				if r, ok := e.Status["replicas"].(map[string]any); ok {
					ready, _ := r["ready"].(float64)
					desired, _ := r["desired"].(float64)
					replicaInfo = fmt.Sprintf("%d/%d", int(ready), int(desired))
				}
				// Unified rollup (server-derived status.state) — the single
				// "is my app up?" answer. Appended (not replacing phase) so
				// existing output-parsing scripts keep their columns; absent
				// on pre-rollup servers, in which case the line is unchanged.
				state, _ := e.Status["state"].(string)
				if state == "no_image" {
					// The pods are scaled to zero because nothing was ever
					// deployed, not because the env sleeps.
					phase = "not-deployed"
				}
				stateCol := ""
				if state != "" {
					maint := map[string]any{"maintenance": map[string]any{"enabled": e.Spec.Maintenance != nil && e.Spec.Maintenance.Enabled}}
					stateCol = fmt.Sprintf("  state=%s (%s)", state, envStatusLabel(maint, e.Status))
				}
				fmt.Printf("  %s  %-10s replicas=%s%s\n", envName(e.Metadata.Name, e.Spec.Service, e.Spec.Kind), phase, replicaInfo, stateCol)
				// The plain-language reason for any state that isn't Live,
				// plus the failing-rollout / stuck facts behind it. Quiet
				// when healthy to keep the screen calm.
				if reason := envStatusReason(e.Status); reason != "" {
					fmt.Printf("    %s\n", reason)
				}
				for _, line := range envStatusFacts(e.Status, time.Now()) {
					fmt.Printf("    %s\n", line)
				}
				if m := e.Spec.Maintenance; m != nil && m.Enabled {
					line := "maintenance on: visitors get a 503"
					if m.Message != "" {
						line += " (" + m.Message + ")"
					}
					fmt.Printf("    %s\n", line)
				}
				if e.Spec.BasicAuthSecret != "" {
					fmt.Printf("    password protected\n")
				}
				if url != "" {
					fmt.Printf("    %s\n", url)
				}
				// Print the branch for EVERY env, not just production.
				// Suppressing it elsewhere hid the most diagnostic field
				// on staging/preview envs — and this is precisely where
				// it matters, since a project default-branch change that
				// fails to restamp env.spec.branch leaves an env
				// silently promoting nothing. `kuso get envs` always
				// showed it; status disagreeing made the two views
				// contradict each other.
				if e.Spec.Branch != "" && built {
					fmt.Printf("    branch %s\n", e.Spec.Branch)
				}
				if e.Spec.Image != nil && built {
					name := envName(e.Metadata.Name, e.Spec.Service, e.Spec.Kind)
					for _, line := range envBuildLines(allBuilds, name, e.Spec.Image.Tag, state) {
						fmt.Printf("    %s\n", line)
					}
				}
			}
			for _, c := range buildsOf {
				builds, ok := buildLists[c.name]
				if !ok {
					continue
				}
				if line := lastBuildLine(builds); line != "" {
					if c.group != "" {
						line = strings.Replace(line, "last build:", "last build ("+c.group+"):", 1)
					}
					fmt.Printf("  %s\n", line)
				}
			}
		}
		// The needs list can take long to build on a cold cache; status
		// doesn't wait for it.
		nctx, ncancel := context.WithTimeout(context.Background(), 4*time.Second)
		nr, err := api.GetNeedsCtx(nctx, project, false)
		ncancel()
		if err == nil && nr.StatusCode() < 300 {
			fmt.Print(failingRequestsLines(nr.Body()))
		}
		if er, err := api.RawGet("/api/projects/" + escPath(project) + "/errors/summary"); err == nil && er.StatusCode() < 300 {
			fmt.Print(errorSummaryLine(project, er.Body(), copies))
		}
		if ar, err := api.GetAddonsForProject(project); err == nil && ar.StatusCode() < 300 {
			var addons []map[string]any
			if json.Unmarshal(ar.Body(), &addons) == nil {
				fmt.Print(addonsStatusLines(project, addons))
			}
		}
		return nil
	},
}

// envShortName is the name --env takes: "staging" for shop-web-staging.
// Production keeps its name and an unrecognised shape falls back to kind.
func envShortName(crName, service, kind string) string {
	if kind == "production" {
		return kind
	}
	if n, ok := strings.CutPrefix(crName, service+"-"); ok && n != "" {
		return n
	}
	return kind
}

type statusBuild struct {
	ID           string      `json:"id"`
	ImageTag     string      `json:"imageTag,omitempty"`
	Status       string      `json:"status"`
	Branch       string      `json:"branch"`
	StartedAt    string      `json:"startedAt"`
	CreatedAt    string      `json:"createdAt,omitempty"`
	ErrorMessage string      `json:"errorMessage,omitempty"`
	Stalled      *buildStall `json:"stalled,omitempty"`
	ServingEnvs  []string    `json:"servingEnvs,omitempty"`
}

// lastBuildLine summarises the newest build. The list is live CRs
// followed by archived records, so its order isn't trusted.
func lastBuildLine(builds []statusBuild) string {
	latest := latestBuild(builds)
	if latest == nil {
		return "last build: none"
	}
	line := fmt.Sprintf("last build: %s  %s", latest.Status, latest.ID)
	if latest.Branch != "" {
		line += "  branch=" + latest.Branch
	}
	if latest.Status == "failed" && latest.ErrorMessage != "" {
		line += "\n    " + latest.ErrorMessage
	}
	if latest.Stalled != nil && latest.Stalled.Summary != "" {
		line += "\n    stalled: " + latest.Stalled.Summary
	}
	return line
}

// envBuildLines names the build an environment is set to and, while that one's
// pods don't run, the build that serves instead.
func envBuildLines(builds []statusBuild, env, tag, state string) []string {
	set := buildOfTag(builds, tag)
	if set == nil {
		return nil
	}
	var lines []string
	switch state {
	case "deploying":
		lines = append(lines, "deploying build "+set.ID)
	case "rollout_failing", "crashlooping", "stuck":
		lines = append(lines, "deployed build "+set.ID+" (not serving)")
	default:
		return []string{"serving build " + set.ID}
	}
	for _, b := range builds {
		if b.ID != set.ID && slices.Contains(b.ServingEnvs, env) {
			lines = append(lines, "serving build "+b.ID)
		}
	}
	return lines
}

// buildOfTag is the build that made the image tag an environment is set to:
// after a rollback or a promote it isn't the newest one.
func buildOfTag(builds []statusBuild, tag string) *statusBuild {
	if tag == "" {
		return nil
	}
	for i := range builds {
		if builds[i].ImageTag == tag {
			return &builds[i]
		}
	}
	return nil
}

// latestBuild ranks by creation time, falling back to startedAt for
// archived records (the server sends createdAt for live builds only).
// Ranking by startedAt alone hid a queued build, or one that failed
// before it started, behind the previous green build.
func latestBuild(builds []statusBuild) *statusBuild {
	var latest *statusBuild
	var latestAt time.Time
	for i := range builds {
		at := builds[i].CreatedAt
		if at == "" {
			at = builds[i].StartedAt
		}
		t, _ := time.Parse(time.RFC3339, at)
		if latest == nil || t.After(latestAt) {
			latest, latestAt = &builds[i], t
		}
	}
	return latest
}

// addonState is the server's rollup of an addon, "" on older servers.
func addonState(a map[string]any) (state, detail string) {
	st := mapAt(a, "status")
	return asString(st["state"]), asString(st["stateDetail"])
}

// addonsStatusLines renders the project's addons as "name (kind version)",
// then a line for each one that isn't up.
func addonsStatusLines(project string, addons []map[string]any) string {
	if len(addons) == 0 {
		return "\naddons: none\n"
	}
	parts := make([]string, 0, len(addons))
	var down []string
	for _, a := range addons {
		spec := mapAt(a, "spec")
		desc := asString(spec["kind"])
		if v := asString(spec["version"]); v != "" {
			desc += " " + v
		}
		name := stripPrefix(resourceName(a), project+"-")
		parts = append(parts, fmt.Sprintf("%s (%s)", name, desc))
		if state, detail := addonState(a); state != "" && state != "live" && state != "external" {
			down = append(down, fmt.Sprintf("  %s is %s: %s\n", name, state, detail))
		}
	}
	sort.Strings(parts)
	sort.Strings(down)
	return "\naddons: " + strings.Join(parts, ", ") + "\n" + strings.Join(down, "")
}

func short(full, project string) string {
	prefix := project + "-"
	if len(full) > len(prefix) && full[:len(prefix)] == prefix {
		return full[len(prefix):]
	}
	return full
}

// errorSummaryLine renders GET /errors/summary (open error groups per
// service in the last 24h; resolved groups that haven't recurred don't
// count) as one line, naming an env group's copy "web (staging)". "" when
// the body can't be read.
func errorSummaryLine(project string, body []byte, copies map[string]envCopy) string {
	var sum struct {
		Services map[string]struct {
			Occurrences int64 `json:"occurrences"`
			Groups      int64 `json:"groups"`
		} `json:"services"`
	}
	if json.Unmarshal(body, &sum) != nil {
		return ""
	}
	if len(sum.Services) == 0 {
		return "\nerrors (24h): none\n"
	}
	names := make([]string, 0, len(sum.Services))
	for n := range sum.Services {
		names = append(names, n)
	}
	sort.Strings(names)
	label := map[string]string{}
	for _, c := range copies {
		label[c.name] = c.base + " (" + c.group + ")"
	}
	parts := make([]string, 0, len(names))
	for _, n := range names {
		s := sum.Services[n]
		parts = append(parts, fmt.Sprintf("%s %d in %d group(s)", cmp.Or(label[n], n), s.Occurrences, s.Groups))
	}
	return "\nerrors (24h): " + strings.Join(parts, ", ") + "  (kuso service errors " + project + " <service>)\n"
}

// failingRequestsLines lists the envs the "Needs you" list says answer
// most requests with a 5xx. The errors line counts logged errors only,
// so an app that fails every request without logging one read as fine.
func failingRequestsLines(body []byte) string {
	var view kusoApi.NeedsView
	if json.Unmarshal(body, &view) != nil {
		return ""
	}
	var b strings.Builder
	for _, it := range view.Items {
		if it.Kind != "server-errors" {
			continue
		}
		fmt.Fprintf(&b, "\nfailing requests: %s\n  %s\n", it.Title, it.Cause)
		for _, f := range it.Fixes {
			if f.CLI != "" {
				fmt.Fprintf(&b, "  %s: %s\n", f.Label, f.CLI)
			}
		}
	}
	return b.String()
}

type statusProjectNetworkPolicy struct {
	Enabled            *bool `json:"enabled"`
	EnvIsolation       *bool `json:"envIsolation"`
	IsolateNonProdEnvs *bool `json:"isolateNonProdEnvs"`
}

// isolationWarning is the status line for a project whose envs aren't
// network-isolated (ISO-5): projects created before isolation stay flat
// until someone turns it on.
func isolationWarning(project string, np *statusProjectNetworkPolicy) string {
	on := func(b *bool) bool { return b != nil && *b }
	switch {
	case np != nil && np.Enabled != nil && !*np.Enabled:
		return ""
	case np == nil || !on(np.EnvIsolation):
		return "env isolation off: previews and staging can reach production pods and addons (kuso project isolation enable " + project + ")"
	case !on(np.IsolateNonProdEnvs):
		return "non-production envs can reach each other (kuso project isolation enable " + project + ")"
	}
	return ""
}
