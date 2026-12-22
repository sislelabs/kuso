package kusoCli

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"reflect"
	"sort"
	"strings"

	"github.com/go-resty/resty/v2"
	"github.com/olekukonko/tablewriter"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

// checkRespErr converts a (resty.Response, err) pair into a single
// actionable error, treating non-2xx status codes as failures the
// caller MUST surface. The original `get` commands fed every response
// — including 401 error envelopes — straight into json.Unmarshal,
// which silently produced empty result lists. CI scripts piping the
// output through jq saw "[]" and assumed the project was empty
// instead of "your token expired."
func checkRespErr(resp *resty.Response, err error) error {
	if err != nil {
		return err
	}
	if resp == nil {
		return fmt.Errorf("nil response")
	}
	if resp.StatusCode() >= 300 {
		return newAPIError(resp.StatusCode(), string(resp.Body()))
	}
	return nil
}

// emptyList prints msg for a list that came back empty, unless kuso's
// database was down: then the server answers [] for what it couldn't read,
// and "no builds yet — try kuso build trigger" would be a lie.
func emptyList(w io.Writer, msg string) {
	if api.DBUnavailable() {
		msg = "nothing returned: kuso's database is unavailable, so this list may be incomplete"
	}
	fmt.Fprintln(w, msg)
}

// apiErrorMessage renders a non-2xx response as "<message> (<status>)".
// The server speaks the JSON error envelope {"error","code","requestId"?};
// only the message and request id reach the terminal, never raw braces.
// Non-JSON bodies (older servers, proxies) pass through trimmed; an empty
// body falls back to the HTTP status text. 401 adds the re-login hint.
func apiErrorMessage(status int, body string) string {
	msg, reqID := parseErrEnvelope(body)
	msg = strings.TrimSpace(msg)
	if status == http.StatusServiceUnavailable && msg == "no available server" {
		msg = "kuso server is not ready: no replica is in service (it may be restarting, or waiting for its database); try again in a minute, and if this lasts check the control-plane Postgres"
	}
	if msg == "" {
		msg = strings.ToLower(http.StatusText(status))
		if msg == "" {
			msg = "request failed"
		}
	}
	out := fmt.Sprintf("%s (%d)", msg, status)
	if reqID != "" {
		out += fmt.Sprintf(" (request id: %s)", reqID)
	}
	if hint := proposeHint(body, msg); hint != "" {
		out += hint
	}
	if status == http.StatusUnauthorized {
		if repoAgent != nil {
			return out + ": agent " + repoAgent.Name + "'s token was revoked or has expired; a person mints it a new one with `" + setupAgentAgain(*repoAgent) + "` in this repo"
		}
		out += ": run `kuso login` to refresh the token"
	}
	return out
}

// proposeHint points a production refusal at --propose, which sends the
// change to a project admin, unless the server said it can't be proposed
// or the message already says so.
func proposeHint(body, msg string) string {
	var env struct {
		Code       string `json:"code"`
		Proposable *bool  `json:"proposable"`
	}
	if json.Unmarshal([]byte(strings.TrimSpace(body)), &env) != nil || env.Code != "production_admin_required" ||
		(env.Proposable != nil && !*env.Proposable) || strings.Contains(msg, "--propose") {
		return ""
	}
	return "; or ask a project admin to approve it: rerun with --propose"
}

// errEnvelopeMessage extracts the "error" field from a JSON error
// envelope body. Returns the input unchanged when it isn't an envelope
// (backward compat with pre-envelope servers).
func errEnvelopeMessage(body string) string {
	msg, _ := parseErrEnvelope(body)
	return msg
}

func parseErrEnvelope(body string) (msg, requestID string) {
	trimmed := strings.TrimSpace(body)
	if !strings.HasPrefix(trimmed, "{") {
		return body, ""
	}
	var env struct {
		Error     string `json:"error"`
		RequestID string `json:"requestId"`
	}
	if json.Unmarshal([]byte(trimmed), &env) == nil && env.Error != "" {
		return env.Error, env.RequestID
	}
	return body, ""
}

// getCmd is the agent-friendly read entrypoint. v0.2 surfaces:
//
//	kuso get projects [-o json]
//	kuso get services <project> [-o json]
//	kuso get envs <project> [-o json]
//	kuso get addons <project> [-o json]
//
// Output is deterministic (stable sort) so JSON diffs round-trip cleanly.
var getCmd = &cobra.Command{
	Use:   "get",
	Short: "Read kuso resources non-interactively",
	Long: `Read kuso resources non-interactively. Supports -o json|table for
machine and human consumption respectively. Designed to be safe to call
from scripts, CI, and AI agents.`,
}

// ---------------- get projects ----------------

var getProjectsCmd = &cobra.Command{
	Use:     "projects",
	Args:    cobra.NoArgs,
	Aliases: []string{"project", "p"},
	Short:   "List projects the caller has access to",
	Example: `  kuso get projects
  kuso get projects -o json | jq '.[].metadata.name'`,
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		resp, err := api.GetProjects()
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("fetch projects: %w", err)
		}
		var items []map[string]any
		if err := json.Unmarshal(resp.Body(), &items); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
		sort.Slice(items, func(i, j int) bool {
			return projectName(items[i]) < projectName(items[j])
		})
		switch outputFormat {
		case "json":
			return jsonOut(items)
		case "table", "":
			t := tablewriter.NewWriter(os.Stdout)
			t.SetHeader([]string{"NAME", "REPO", "BRANCH", "PREVIEWS"})
			for _, p := range items {
				spec := mapAt(p, "spec")
				repo := mapAt(spec, "defaultRepo")
				previews := mapAt(spec, "previews")
				t.Append([]string{
					projectName(p),
					asString(repo["url"]),
					asString(repo["defaultBranch"]),
					boolText(previews["enabled"]),
				})
			}
			t.Render()
			return nil
		default:
			return fmt.Errorf("unsupported output format %q", outputFormat)
		}
	},
}

// ---------------- get services <project> ----------------

var getServicesCmd = &cobra.Command{
	Use:     "services <project> [service]",
	Aliases: []string{"service", "s"},
	Short:   "List services in a project, or show one",
	Args:    cobra.RangeArgs(1, 2),
	Example: `  kuso get services analiz
  kuso get services analiz web
  kuso get services analiz -o json`,
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		resp, err := api.GetServices(args[0])
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("fetch services: %w", err)
		}
		var items []map[string]any
		if err := json.Unmarshal(resp.Body(), &items); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
		sort.Slice(items, func(i, j int) bool {
			return resourceName(items[i]) < resourceName(items[j])
		})
		if len(args) == 2 {
			one, err := pickService(items, args[0], args[1])
			if err != nil {
				return err
			}
			if outputFormat == "json" {
				return jsonOut(one)
			}
			items = []map[string]any{one}
		}
		switch outputFormat {
		case "json":
			return jsonOut(items)
		case "table", "":
			t := tablewriter.NewWriter(os.Stdout)
			// Column header "SERVICE" disambiguates against the JSON
			// path's metadata.name, which is the FQ "<project>-<svc>"
			// form. The short name shown here is what kuso commands
			// accept on subsequent invocations (kuso build, kuso env,
			// kuso shell, …) — JSON consumers should pass --output
			// json and parse `metadata.name`.
			// STATUS/REASON are the production env's rollup, as on the
			// dashboard canvas. Best-effort: blank when envs can't be read.
			// An environment's copy of a service (web-staging) is a row of
			// ENVIRONMENTS on its service, not a service of its own.
			envs := envsByService(args[0])
			t.SetHeader([]string{"SERVICE", "RUNTIME", "PORT", "PATH", "STATUS", "REASON", "ENVIRONMENTS"})
			for _, s := range items {
				if _, isCopy := copyOf(s, args[0]); isCopy {
					continue
				}
				spec := mapAt(s, "spec")
				repo := mapAt(spec, "repo")
				short := stripPrefix(resourceName(s), args[0]+"-")
				var prod map[string]any
				var others []string
				for _, e := range envs[short] {
					if g := envGroupOf(e); g == "production" {
						prod = e
					} else {
						others = append(others, g+": "+envStatusLabel(mapAt(e, "spec"), mapAt(e, "status")))
					}
				}
				sort.Strings(others)
				status := mapAt(prod, "status")
				t.Append([]string{
					short,
					asString(spec["runtime"]),
					asString(spec["port"]),
					asString(repo["path"]),
					envStatusLabel(mapAt(prod, "spec"), status),
					envStatusShortReason(status),
					strings.Join(others, ", "),
				})
			}
			t.Render()
			return nil
		default:
			return fmt.Errorf("unsupported output format %q", outputFormat)
		}
	},
}

func pickService(items []map[string]any, project, service string) (map[string]any, error) {
	var names []string
	for _, s := range items {
		if _, isCopy := copyOf(s, project); isCopy {
			continue
		}
		short := stripPrefix(resourceName(s), project+"-")
		if short == service || resourceName(s) == service {
			return s, nil
		}
		names = append(names, short)
	}
	return nil, fmt.Errorf("no service %q in project %s (services: %s)", service, project, strings.Join(names, ", "))
}

// ---------------- get envs <project> ----------------

var getEnvsCmd = &cobra.Command{
	Use:     "envs <project>",
	Aliases: []string{"env", "environments", "e"},
	Short:   "List environments in a project",
	Args:    cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		resp, err := api.GetEnvironments(args[0])
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("fetch environments: %w", err)
		}
		var items []map[string]any
		if err := json.Unmarshal(resp.Body(), &items); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
		sort.Slice(items, func(i, j int) bool {
			return resourceName(items[i]) < resourceName(items[j])
		})
		switch outputFormat {
		case "json":
			return jsonOut(items)
		case "table", "":
			t := tablewriter.NewWriter(os.Stdout)
			// STATUS is the server's per-env rollup (status.state) in the
			// web's vocabulary (Live, Rollout failing, Stuck, ...); REASON
			// is the plain-language why. Raw state stays in -o json.
			// GROUP, not spec.kind: an env-group clone's env is
			// kind=production, so KIND said "production" for staging.
			t.SetHeader([]string{"NAME", "SERVICE", "GROUP", "BRANCH", "HOST", "STATUS", "REASON"})
			for _, e := range items {
				spec := mapAt(e, "spec")
				status := mapAt(e, "status")
				name, svc := envRow(e, args[0])
				t.Append([]string{
					name,
					svc,
					envGroupOf(e),
					asString(spec["branch"]),
					asString(spec["host"]),
					envStatusLabel(spec, status),
					envStatusShortReason(status),
				})
			}
			t.Render()
			return nil
		default:
			return fmt.Errorf("unsupported output format %q", outputFormat)
		}
	},
}

// ---------------- get crons <project> [service] ----------------

var getCronsCmd = &cobra.Command{
	Use:     "crons <project> [service]",
	Aliases: []string{"cron"},
	Short:   "List crons in a project (optionally filtered by service)",
	Args:    cobra.RangeArgs(1, 2),
	RunE:    func(cmd *cobra.Command, args []string) error { return cronListCmd.RunE(cmd, args) },
}

// ---------------- get addons <project> ----------------

var getAddonsCmd = &cobra.Command{
	Use:     "addons <project>",
	Aliases: []string{"addon", "a"},
	Short:   "List addons in a project",
	Args:    cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		resp, err := api.GetAddonsForProject(args[0])
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("fetch addons: %w", err)
		}
		var items []map[string]any
		if err := json.Unmarshal(resp.Body(), &items); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
		sort.Slice(items, func(i, j int) bool {
			return resourceName(items[i]) < resourceName(items[j])
		})
		switch outputFormat {
		case "json":
			return jsonOut(items)
		case "table", "":
			t := tablewriter.NewWriter(os.Stdout)
			t.SetHeader([]string{"NAME", "KIND", "VERSION", "SIZE", "HA", "STATE"})
			for _, a := range items {
				spec := mapAt(a, "spec")
				short := stripPrefix(resourceName(a), args[0]+"-")
				state, detail := addonState(a)
				if state != "live" && state != "" && detail != "" {
					state += ": " + detail
				}
				t.Append([]string{
					short,
					asString(spec["kind"]),
					asString(spec["version"]),
					asString(spec["size"]),
					boolText(spec["ha"]),
					state,
				})
			}
			t.Render()
			return nil
		default:
			return fmt.Errorf("unsupported output format %q", outputFormat)
		}
	},
}

// ---------------- helpers ----------------

// envGroupOf is the env-group an env belongs to: its
// kuso.sislelabs.com/env label, or spec.kind for unlabelled legacy CRs.
func envGroupOf(e map[string]any) string {
	if labels, ok := mapAt(e, "metadata")["labels"].(map[string]any); ok {
		if g := asString(labels["kuso.sislelabs.com/env"]); g != "" {
			return g
		}
	}
	return asString(mapAt(e, "spec")["kind"])
}

func mapAt(m map[string]any, key string) map[string]any {
	if v, ok := m[key].(map[string]any); ok {
		return v
	}
	return map[string]any{}
}

func projectName(p map[string]any) string {
	return resourceName(p)
}

func resourceName(o map[string]any) string {
	return asString(mapAt(o, "metadata")["name"])
}

func asString(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

func boolText(v any) string {
	if b, ok := v.(bool); ok {
		if b {
			return "true"
		}
		return "false"
	}
	return ""
}

func stripPrefix(s, prefix string) string {
	if len(s) > len(prefix) && s[:len(prefix)] == prefix {
		return s[len(prefix):]
	}
	return s
}

func jsonOut(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	// Indentation is a quarter of the output, and a program doesn't need it.
	if stdoutIsTTYFn() {
		enc.SetIndent("", "  ")
	}
	// The server sends null for some empty lists, and a script iterates over
	// what a list command prints.
	if r := reflect.ValueOf(v); r.Kind() == reflect.Slice && r.IsNil() {
		_, err := fmt.Fprintln(os.Stdout, "[]")
		return err
	}
	return enc.Encode(slimJSON(v))
}

var stdoutIsTTYFn = func() bool { return term.IsTerminal(int(os.Stdout.Fd())) }

// slimJSON drops what only Kubernetes reads from the resources in v.
func slimJSON(v any) any {
	switch t := v.(type) {
	case []map[string]any:
		for i := range t {
			slimJSON(t[i])
		}
	case []any:
		for i := range t {
			t[i] = slimJSON(t[i])
		}
	case map[string]any:
		if meta, ok := t["metadata"].(map[string]any); ok && meta["name"] != nil {
			delete(t, "apiVersion")
			for _, k := range []string{"uid", "resourceVersion", "generation", "finalizers", "ownerReferences", "managedFields", "selfLink"} {
				delete(meta, k)
			}
			if anns, ok := meta["annotations"].(map[string]any); ok {
				for k := range anns {
					if strings.HasPrefix(k, "kubectl.kubernetes.io/") || strings.HasPrefix(k, "meta.helm.sh/") || strings.HasPrefix(k, "helm.sdk.operatorframework.io/") {
						delete(anns, k)
					}
				}
			}
			if st, ok := t["status"].(map[string]any); ok {
				delete(st, "conditions")
				delete(st, "deployedRelease")
			}
		}
		for k, e := range t {
			if e == nil {
				delete(t, k)
				continue
			}
			t[k] = slimJSON(e)
		}
	}
	return v
}

// joinAny renders a JSON array value (as decoded into []any) as a
// comma-joined string for table cells. "-" when empty/absent.
func joinAny(v any) string {
	arr, ok := v.([]any)
	if !ok || len(arr) == 0 {
		return "-"
	}
	parts := make([]string, 0, len(arr))
	for _, e := range arr {
		parts = append(parts, asString(e))
	}
	return strings.Join(parts, ", ")
}

func init() {
	rootCmd.AddCommand(getCmd)
	getCmd.AddCommand(getProjectsCmd)
	getCmd.AddCommand(getServicesCmd)
	getCmd.AddCommand(getEnvsCmd)
	getCmd.AddCommand(getAddonsCmd)
	getCmd.AddCommand(getCronsCmd)

	getCmd.PersistentFlags().StringVarP(&outputFormat, "output", "o", "table", "output format [table, json]")
}

// envsByService maps a service's short name to its environments, its
// copies' included. Best-effort: nil when the envs can't be read.
func envsByService(project string) map[string][]map[string]any {
	resp, err := api.GetEnvironments(project)
	if err != nil || resp.StatusCode() >= 300 {
		return nil
	}
	var envs []map[string]any
	if json.Unmarshal(resp.Body(), &envs) != nil {
		return nil
	}
	out := map[string][]map[string]any{}
	for _, e := range envs {
		base := envBaseService(e, project)
		out[base] = append(out[base], e)
	}
	return out
}
