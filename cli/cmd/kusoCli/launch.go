package kusoCli

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/go-resty/resty/v2"
	"github.com/spf13/cobra"

	apiv1 "github.com/sislelabs/kuso/api/apiv1"

	"kuso/pkg/kusoApi"
)

// `kuso launch`: from a repo to a running URL in one confirmed plan.

var (
	launchProject string
	launchBranch  string
	launchYes     bool
	launchTimeout time.Duration
)

var launchCmd = &cobra.Command{
	Use:   "launch [path | repo-url]",
	Short: "Run a repo on kuso: look at the code, propose one plan, apply it, wait until it serves",
	Long: `Look at the code and propose one plan to run it: the project, a service
with its runtime, port, health check and migration step, the addons its
dependencies point at (Postgres for prisma or pg, Valkey for redis, S3
for an S3 SDK, ...), and the variables its .env.example lists: addon
references, generated secrets, and the ones you still have to set.

After one yes (or --yes) it writes kuso.yml next to the code, creates the
project if needed, applies the plan, builds, and waits until the app
serves, then prints its URL. Nothing changes before you confirm.

With a repo URL instead of a path the server reads the repo (public
github.com repos), and no kuso.yml is written.`,
	Example: `  kuso launch
  kuso launch ./apps/web --project shop
  kuso launch https://github.com/acme/todo --yes -o json`,
	Args: cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		target := "."
		if len(args) == 1 {
			target = args[0]
		}
		req := apiv1.LaunchPlanRequest{Project: launchProject, Branch: launchBranch}
		var dir string
		if looksLikeRepoURL(target) {
			req.RepoURL = normalizeGitURL(target)
		} else {
			var err error
			if dir, err = filepath.Abs(target); err != nil {
				return err
			}
			if p, _, err := resolveManifestPath(dir); err == nil {
				return fmt.Errorf("%s already describes this app; change it and run 'kuso apply' instead", p)
			}
			if err := readLaunchSource(dir, &req); err != nil {
				return err
			}
		}
		resp, err := api.LaunchPlan(req)
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("plan: %w", err)
		}
		var plan apiv1.LaunchPlan
		if err := json.Unmarshal(resp.Body(), &plan); err != nil {
			return fmt.Errorf("decode plan: %w", err)
		}
		jsonMode := outputFormat == "json"
		if !jsonMode {
			printLaunchPlan(plan, dir == "")
		}
		if plan.Refused != "" {
			if jsonMode {
				if err := jsonOut(map[string]any{"plan": plan, "applied": false}); err != nil {
					return err
				}
			}
			return &exitError{msg: "nothing was changed: this plan can't be applied as it is (" + plan.Refused + ")", code: 1}
		}
		if !launchYes {
			if !stdinIsTTYFn() {
				if jsonMode {
					if err := jsonOut(map[string]any{"plan": plan, "applied": false}); err != nil {
						return err
					}
				}
				return &exitError{msg: "nothing was changed: re-run with --yes to launch it", code: 1}
			}
			fmt.Fprint(os.Stderr, "\nLaunch it? [y/N] ")
			ans, _ := bufio.NewReader(os.Stdin).ReadString('\n')
			if a := strings.ToLower(strings.TrimSpace(ans)); a != "y" && a != "yes" {
				return fmt.Errorf("aborted; nothing was changed")
			}
		}
		res, err := runLaunch(plan, dir, jsonMode)
		if jsonMode {
			out := map[string]any{"plan": plan, "applied": res.Applied, "build": res.Build, "url": res.URL, "addonsStarting": res.Starting}
			if err != nil {
				out["error"] = err.Error()
			}
			if jerr := jsonOut(out); jerr != nil {
				return jerr
			}
		}
		return err
	},
}

type launchResult struct {
	Applied bool
	Build   string
	URL     string
	// Starting are the plan's addons that weren't up when launch stopped waiting.
	Starting []string
}

// launchAddonWait bounds the wait for the plan's addons after the build serves.
var launchAddonWait = 5 * time.Minute

// addonsStillStarting waits up to budget for addons to come up and returns
// the ones that didn't. A server that reports no addon states waits for none.
func addonsStillStarting(project string, addons []apiv1.LaunchAddon, budget time.Duration) []string {
	if len(addons) == 0 {
		return nil
	}
	var starting []string
	p := newPoller(5*time.Second, budget, 24)
	err := p.run("poll addons", func() (*resty.Response, error) {
		return api.GetAddonsForProject(project)
	}, func(body []byte) (bool, error) {
		var list []map[string]any
		if err := json.Unmarshal(body, &list); err != nil {
			return false, fmt.Errorf("decode addons: %w", err)
		}
		up := map[string]bool{}
		for _, a := range list {
			state, _ := addonState(a)
			up[stripPrefix(resourceName(a), project+"-")] = state == "" || state == "live" || state == "external"
		}
		starting = nil
		for _, a := range addons {
			if name := strings.TrimPrefix(a.Name, project+"-"); !up[name] {
				starting = append(starting, name)
			}
		}
		return len(starting) == 0, nil
	})
	if err != nil && starting == nil {
		for _, a := range addons {
			starting = append(starting, strings.TrimPrefix(a.Name, project+"-"))
		}
	}
	return starting
}

func runLaunch(plan apiv1.LaunchPlan, dir string, quiet bool) (launchResult, error) {
	var res launchResult
	say := func(format string, a ...any) {
		if !quiet {
			fmt.Printf(format+"\n", a...)
		}
	}
	resp, err := api.GetProject(plan.Project)
	switch {
	case err == nil && resp.StatusCode() == http.StatusNotFound:
		branch := plan.Branch
		if branch == "" {
			branch = "main"
		}
		cr, cerr := api.CreateProject(kusoApi.CreateProjectRequest{Name: plan.Project, DefaultRepo: &apiv1.RepoRef{URL: plan.RepoURL, DefaultBranch: branch}})
		if err := checkRespErr(cr, cerr); err != nil {
			return res, fmt.Errorf("create project %s: %w", plan.Project, err)
		}
		say("created project %s", plan.Project)
	default:
		if err := checkRespErr(resp, err); err != nil {
			return res, fmt.Errorf("look up project %s: %w", plan.Project, err)
		}
		if err := launchCollisions(plan); err != nil {
			return res, err
		}
	}
	if dir != "" {
		if err := os.WriteFile(filepath.Join(dir, manifestNamePrimary), []byte(plan.YAML), 0o644); err != nil {
			return res, fmt.Errorf("write kuso.yml: %w", err)
		}
		say("wrote %s", filepath.Join(dir, manifestNamePrimary))
	}
	ar, err := api.Apply(plan.Project, []byte(plan.YAML), false, false)
	if err := checkRespErr(ar, err); err != nil {
		return res, fmt.Errorf("apply: %w", err)
	}
	var applied struct {
		Errors []struct {
			Resource string `json:"resource"`
			Op       string `json:"op"`
			Message  string `json:"message"`
		} `json:"errors"`
	}
	_ = json.Unmarshal(ar.Body(), &applied)
	if len(applied.Errors) > 0 {
		var msgs []string
		for _, e := range applied.Errors {
			msgs = append(msgs, e.Resource+" "+e.Op+": "+e.Message)
		}
		return res, fmt.Errorf("apply left %d step(s) undone:\n  %s", len(msgs), strings.Join(msgs, "\n  "))
	}
	res.Applied = true
	say("applied the plan to %s", plan.Project)
	br, err := api.CreateBuild(plan.Project, plan.Service.Name, kusoApi.CreateBuildRequest{Branch: plan.Branch})
	if err := checkRespErr(br, err); err != nil {
		return res, fmt.Errorf("start the first build: %w", err)
	}
	line, id, err := triggerResultLine(br.Body(), time.Now())
	if err != nil {
		return res, err
	}
	res.Build = id
	say("%s", line)
	waitErr := func() error {
		if quiet {
			devnull, err := os.Open(os.DevNull)
			if err == nil {
				defer devnull.Close()
				orig := os.Stdout
				os.Stdout = devnull
				defer func() { os.Stdout = orig }()
			}
		}
		return waitBuild(plan.Project, plan.Service.Name, id, false, launchTimeout)
	}()
	if waitErr != nil {
		return res, fmt.Errorf("%w\n  see why: kuso build why %s %s", waitErr, plan.Project, plan.Service.Name)
	}
	res.URL = productionURL(plan.Project, plan.Service.Name)
	// The app serves errors until the addons it was wired to are up (a
	// first Postgres pull can outlast the build).
	res.Starting = addonsStillStarting(plan.Project, plan.Addons, launchAddonWait)
	switch {
	case res.URL == "":
	case len(res.Starting) > 0:
		say("\n%s is deployed at %s, but %s is still starting; the app can't reach it until it is up (check: kuso get addons %s)",
			plan.Service.Name, res.URL, strings.Join(res.Starting, ", "), plan.Project)
	default:
		say("\n%s is live at %s", plan.Service.Name, res.URL)
	}
	if len(plan.NeedValue) > 0 {
		say("still unset: %s (kuso secret set %s %s KEY -)", strings.Join(plan.NeedValue, ", "), plan.Project, plan.Service.Name)
	}
	return res, nil
}

// launchCollisions refuses a launch into an existing project that already
// has a service or addon of the same name: applying the plan would reset
// it to the plan's few fields. Launch only adds.
func launchCollisions(plan apiv1.LaunchPlan) error {
	resp, err := api.Apply(plan.Project, []byte(plan.YAML), true, false)
	if err := checkRespErr(resp, err); err != nil {
		return fmt.Errorf("plan against %s: %w", plan.Project, err)
	}
	var p struct {
		ServicesToUpdate  []string `json:"servicesToUpdate"`
		ServicesUnchanged []string `json:"servicesUnchanged"`
		AddonsToUpdate    []string `json:"addonsToUpdate"`
		AddonsUnchanged   []string `json:"addonsUnchanged"`
	}
	if err := json.Unmarshal(resp.Body(), &p); err != nil {
		return fmt.Errorf("decode plan: %w", err)
	}
	taken := slices.Concat(p.ServicesToUpdate, p.ServicesUnchanged, p.AddonsToUpdate, p.AddonsUnchanged)
	if len(taken) == 0 {
		return nil
	}
	return fmt.Errorf("nothing was changed: project %s already has %s, which the plan would overwrite. Launch with --project <new name>, or describe the change in kuso.yml and run 'kuso apply'", plan.Project, strings.Join(taken, ", "))
}

// productionURL is the URL the service's production environment serves.
func productionURL(project, service string) string {
	resp, err := api.GetProjectFull(project)
	if err != nil || resp.StatusCode() != http.StatusOK {
		return ""
	}
	var v struct {
		Environments []struct {
			Spec struct {
				Service string `json:"service"`
				Kind    string `json:"kind"`
			} `json:"spec"`
			Status map[string]any `json:"status"`
		} `json:"environments"`
	}
	if json.Unmarshal(resp.Body(), &v) != nil {
		return ""
	}
	for _, e := range v.Environments {
		if e.Spec.Service == project+"-"+service && e.Spec.Kind == "production" {
			u, _ := e.Status["url"].(string)
			return u
		}
	}
	return ""
}

// byURL: the server planned from the repo's files, not its source, so it
// never looked for a health route.
func printLaunchPlan(p apiv1.LaunchPlan, byURL bool) {
	s := p.Service
	fmt.Printf("Plan for %s\n\n", p.RepoURL)
	fmt.Printf("  project  %s\n", p.Project)
	what := s.Runtime
	if s.Framework != "" {
		what = s.Framework + ", " + s.Runtime
	}
	fmt.Printf("  service  %s: %s, port %d\n", s.Name, what, s.Port)
	switch {
	case s.HealthPath != "":
		fmt.Printf("  health   GET %s\n", s.HealthPath)
	case byURL:
		fmt.Println("  health   not checked (launch by URL); the port answering stands in")
	default:
		fmt.Println("  health   the port answering (no health route found)")
	}
	if len(s.Release) > 0 {
		fmt.Printf("  release  %s, before every deploy\n", strings.Join(s.Release, " "))
	} else {
		fmt.Println("  release  no migration step found; nothing runs before deploys")
	}
	for _, a := range p.Addons {
		fmt.Printf("  addon    %s (%s): %s\n", a.Name, a.Kind, a.Why)
	}
	for _, e := range p.Env {
		switch {
		case e.Ref != "":
			fmt.Printf("  env      %s = %s\n", e.Key, e.Ref)
		case e.Generate != "":
			fmt.Printf("  env      %s = a generated secret\n", e.Key)
		default:
			fmt.Printf("  env      %s = %s\n", e.Key, e.Value)
		}
	}
	if len(p.NeedValue) > 0 {
		fmt.Printf("  unset    %s: set them after launch with kuso secret set\n", strings.Join(p.NeedValue, ", "))
	}
	for _, w := range p.Warnings {
		fmt.Printf("  note     %s\n", w)
	}
	fmt.Println("\nWhy:")
	for _, w := range s.Why {
		fmt.Println("  " + w)
	}
}

func looksLikeRepoURL(s string) bool {
	return strings.HasPrefix(s, "https://") || strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "git@")
}

// skipDirs are never read for the plan.
var skipDirs = map[string]bool{".git": true, "node_modules": true, "vendor": true, "dist": true, "build": true, ".next": true,
	".venv": true, "venv": true, "__pycache__": true, "target": true, ".turbo": true, "coverage": true}

var (
	healthRouteRE = regexp.MustCompile("[\"'`](/healthz|/health|/api/health|/api/healthz|/livez|/up|/ping)[\"'`]")
	sourceExts    = map[string]bool{".js": true, ".mjs": true, ".cjs": true, ".ts": true, ".tsx": true, ".jsx": true,
		".py": true, ".go": true, ".rb": true, ".php": true, ".rs": true, ".java": true, ".kt": true, ".ex": true}
)

// readLaunchSource fills req from a checkout: the directory's entries,
// the files the planner reads, health routes in the source, and the repo
// and branch from git.
func readLaunchSource(dir string, req *apiv1.LaunchPlanRequest) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	req.Files = map[string]string{}
	add := func(rel string, isDir bool) {
		if isDir {
			req.Names = append(req.Names, rel+"/")
			return
		}
		req.Names = append(req.Names, rel)
		if apiv1.LaunchWantsFile(rel) {
			if b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel))); err == nil && len(b) <= apiv1.LaunchMaxFile {
				req.Files[rel] = string(b)
			}
		}
	}
	for _, e := range entries {
		if e.Name() == ".git" {
			continue
		}
		add(e.Name(), e.IsDir())
		if e.IsDir() && apiv1.LaunchWantsDir(e.Name()) {
			sub, err := os.ReadDir(filepath.Join(dir, e.Name()))
			if err != nil {
				continue
			}
			for _, s := range sub {
				add(e.Name()+"/"+s.Name(), s.IsDir())
			}
		}
	}
	for _, f := range []string{".env.example", ".env.sample", ".env.template", ".env.dist"} {
		if _, ok := req.Files[f]; !ok {
			if b, err := os.ReadFile(filepath.Join(dir, f)); err == nil && len(b) <= apiv1.LaunchMaxFile {
				req.Files[f] = string(b)
			}
		}
	}
	req.HealthPaths = findHealthRoutes(dir)
	root, repoURL, head, origin := gitInfo(dir)
	if req.RepoURL == "" {
		req.RepoURL = repoURL
	}
	if root != "" {
		if rel, err := filepath.Rel(root, dir); err == nil && rel != "." {
			req.Path = filepath.ToSlash(rel)
		}
	}
	if req.Branch == "" {
		req.Branch = origin
		if req.Branch == "" {
			req.Branch = head
		}
	}
	if req.RepoURL == "" {
		return fmt.Errorf("%s has no git remote: push it to GitHub (or any git host) first, then run kuso launch again", dir)
	}
	return nil
}

// findHealthRoutes looks through the source for a health route, reading
// at most a few thousand small files.
func findHealthRoutes(dir string) []string {
	var found []string
	seen := 0
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if p != dir && (skipDirs[d.Name()] || strings.HasPrefix(d.Name(), ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !sourceExts[filepath.Ext(p)] {
			return nil
		}
		if seen++; seen > 3000 {
			return filepath.SkipAll
		}
		info, err := d.Info()
		if err != nil || info.Size() > apiv1.LaunchMaxFile {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return nil
		}
		for _, m := range healthRouteRE.FindAllSubmatch(b, -1) {
			if r := string(m[1]); !slices.Contains(found, r) {
				found = append(found, r)
			}
		}
		return nil
	})
	return found
}

// gitInfo finds the checkout dir belongs to: its root, origin URL, the
// branch checked out, and origin's default branch when git recorded it.
func gitInfo(dir string) (root, repoURL, head, originHead string) {
	var gitDir string
	for d := dir; ; d = filepath.Dir(d) {
		gitDir = filepath.Join(d, ".git")
		if st, err := os.Stat(gitDir); err == nil {
			root = d
			if !st.IsDir() {
				// A worktree: ".git" names the real git dir.
				if b, err := os.ReadFile(gitDir); err == nil {
					if p, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "gitdir: "); ok {
						if !filepath.IsAbs(p) {
							p = filepath.Join(d, p)
						}
						gitDir = p
					}
				}
			}
			break
		}
		if filepath.Dir(d) == d {
			return "", "", "", ""
		}
	}
	common := gitDir
	if b, err := os.ReadFile(filepath.Join(gitDir, "commondir")); err == nil {
		common = filepath.Join(gitDir, strings.TrimSpace(string(b)))
	}
	if b, err := os.ReadFile(filepath.Join(gitDir, "HEAD")); err == nil {
		head, _ = strings.CutPrefix(strings.TrimSpace(string(b)), "ref: refs/heads/")
		if strings.HasPrefix(head, "ref:") || len(head) == 40 {
			head = ""
		}
	}
	if b, err := os.ReadFile(filepath.Join(common, "refs", "remotes", "origin", "HEAD")); err == nil {
		originHead, _ = strings.CutPrefix(strings.TrimSpace(string(b)), "ref: refs/remotes/origin/")
	}
	if b, err := os.ReadFile(filepath.Join(common, "config")); err == nil {
		repoURL = originURL(string(b))
	}
	return root, repoURL, head, originHead
}

func originURL(config string) string {
	in := false
	for _, line := range strings.Split(config, "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "[") {
			in = t == `[remote "origin"]`
			continue
		}
		if k, v, ok := strings.Cut(t, "="); in && ok && strings.TrimSpace(k) == "url" {
			return normalizeGitURL(strings.TrimSpace(v))
		}
	}
	return ""
}

func init() {
	rootCmd.AddCommand(launchCmd)
	launchCmd.Flags().StringVar(&launchProject, "project", "", "project name (default: the repo's name)")
	launchCmd.Flags().StringVar(&launchBranch, "branch", "", "branch production deploys (default: the repo's default branch)")
	launchCmd.Flags().BoolVarP(&launchYes, "yes", "y", false, "launch without asking")
	launchCmd.Flags().DurationVar(&launchTimeout, "timeout", 20*time.Minute, "how long to wait for the first build to serve")
	launchCmd.Flags().StringVarP(&outputFormat, "output", "o", "table", "output format [table, json]")
}
