package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	gogithub "github.com/google/go-github/v66/github"
)

// RepoTreeEntry is the wire shape for /api/github/installations/.../tree.
type RepoTreeEntry struct {
	Path string `json:"path"`
	Type string `json:"type"` // "blob" or "tree"
	Size int    `json:"size"`
}

// ListRepoTree walks a repo's git tree at HEAD of the given branch.
// Optionally filters by path prefix and strips it from returned paths
// (mirrors the TS behaviour).
func (c *Client) ListRepoTree(ctx context.Context, installationID int64, owner, repo, branch, pathPrefix string) ([]RepoTreeEntry, error) {
	cli, err := c.Installation(installationID)
	if err != nil {
		return nil, err
	}
	return listRepoTree(ctx, cli, owner, repo, branch, pathPrefix)
}

func listRepoTree(ctx context.Context, cli *gogithub.Client, owner, repo, branch, pathPrefix string) ([]RepoTreeEntry, error) {
	br, resp, err := cli.Repositories.GetBranch(ctx, owner, repo, branch, 1)
	if err != nil {
		return nil, classifyAPIError("get branch", resp, err)
	}
	if br == nil || br.Commit == nil || br.Commit.Commit == nil || br.Commit.Commit.Tree == nil || br.Commit.Commit.Tree.SHA == nil {
		return nil, nil
	}
	tree, resp, err := cli.Git.GetTree(ctx, owner, repo, *br.Commit.Commit.Tree.SHA, true)
	if err != nil {
		return nil, classifyAPIError("get tree", resp, err)
	}
	out := make([]RepoTreeEntry, 0, len(tree.Entries))
	for _, e := range tree.Entries {
		typ := "blob"
		if e.GetType() == "tree" {
			typ = "tree"
		}
		out = append(out, RepoTreeEntry{Path: e.GetPath(), Type: typ, Size: e.GetSize()})
	}
	if pathPrefix == "" {
		return out, nil
	}
	prefix := strings.Trim(pathPrefix, "/") + "/"
	filtered := make([]RepoTreeEntry, 0, len(out))
	for _, e := range out {
		if !strings.HasPrefix(e.Path, prefix) {
			continue
		}
		filtered = append(filtered, RepoTreeEntry{Path: e.Path[len(prefix):], Type: e.Type, Size: e.Size})
	}
	return filtered, nil
}

// ReadFile fetches a single file's contents at HEAD of branch. Empty
// string + nil error on 404 — matches the TS readFile so the runtime
// detector can peek at Dockerfile/EXPOSE without exploding.
func (c *Client) ReadFile(ctx context.Context, installationID int64, owner, repo, branch, path string) (string, error) {
	cli, err := c.Installation(installationID)
	if err != nil {
		return "", err
	}
	file, _, _, err := cli.Repositories.GetContents(ctx, owner, repo, path, &gogithub.RepositoryContentGetOptions{Ref: branch})
	if err != nil {
		// go-github returns *github.ErrorResponse with Response.StatusCode for 404.
		var er *gogithub.ErrorResponse
		if asErrorResponse(err, &er) && er.Response != nil && er.Response.StatusCode == 404 {
			return "", nil
		}
		return "", fmt.Errorf("get contents: %w", err)
	}
	if file == nil {
		return "", nil
	}
	content, err := file.GetContent()
	if err != nil {
		return "", fmt.Errorf("decode content: %w", err)
	}
	return content, nil
}

// ErrRateLimited is GitHub's primary or secondary API rate limit.
var ErrRateLimited = errors.New("github: api rate limit exceeded")

// classifyAPIError tags a go-github error with the sentinel for GitHub's
// answer (ErrRepoNotFound, ErrRepoForbidden, ErrRateLimited) so handlers
// can return the real status via errors.Is instead of a bare 500.
// GetBranch (redirect-following) reports a non-200 as a plain error, so
// the status comes from resp when there's no typed go-github error.
func classifyAPIError(op string, resp *gogithub.Response, err error) error {
	var rl *gogithub.RateLimitError
	var abuse *gogithub.AbuseRateLimitError
	if errors.As(err, &rl) || errors.As(err, &abuse) {
		return fmt.Errorf("%w: %s: %w", ErrRateLimited, op, err)
	}
	status, msg := 0, ""
	var er *gogithub.ErrorResponse
	if errors.As(err, &er) && er.Response != nil {
		status, msg = er.Response.StatusCode, er.Message
	} else if resp != nil && resp.Response != nil {
		status = resp.StatusCode
	}
	switch status {
	case http.StatusNotFound:
		return fmt.Errorf("%w: %s: %w", ErrRepoNotFound, op, err)
	case http.StatusTooManyRequests:
		return fmt.Errorf("%w: %s: %w", ErrRateLimited, op, err)
	case http.StatusForbidden:
		if strings.Contains(strings.ToLower(msg), "rate limit") || rateLimitHeaders(resp) {
			return fmt.Errorf("%w: %s: %w", ErrRateLimited, op, err)
		}
		return fmt.Errorf("%w: %s: %w", ErrRepoForbidden, op, err)
	}
	return fmt.Errorf("%s: %w", op, err)
}

// rateLimitHeaders: GitHub marks a rate-limit 403 with an exhausted
// X-RateLimit-Remaining (primary) or a Retry-After (secondary).
func rateLimitHeaders(resp *gogithub.Response) bool {
	if resp == nil || resp.Response == nil {
		return false
	}
	return resp.Header.Get("X-RateLimit-Remaining") == "0" || resp.Header.Get("Retry-After") != ""
}

// asErrorResponse is a small wrapper around errors.As to keep the
// imports tidy in the hot path.
func asErrorResponse(err error, target **gogithub.ErrorResponse) bool {
	for cur := err; cur != nil; cur = unwrap(cur) {
		if er, ok := cur.(*gogithub.ErrorResponse); ok {
			*target = er
			return true
		}
	}
	return false
}

func unwrap(err error) error {
	type wrapper interface{ Unwrap() error }
	if w, ok := err.(wrapper); ok {
		return w.Unwrap()
	}
	return nil
}

// DetectedRuntime is the wire shape returned by /api/github/detect-runtime.
type DetectedRuntime struct {
	Runtime string `json:"runtime"`
	Port    int    `json:"port"`
	Reason  string `json:"reason"`
	// Framework names the stack for the import preview ("Next.js",
	// "Django"); empty when the build is the repo's own Dockerfile.
	Framework string `json:"framework,omitempty"`
}

// DetectRuntime applies the auto-detect rules:
//
//  1. Dockerfile present → runtime=dockerfile, port=parseExpose() ?? 8080
//  2. index.html only (no package.json/go.mod/...) → runtime=static, port=80
//  3. *.csproj → runtime=dockerfile, port=8080, which needs a Dockerfile added
//  4. package.json → runtime=nixpacks, port=guessNodePort
//  5. go.mod / Cargo.toml / requirements.txt / pyproject.toml → nixpacks, port=8080
//  6. fallback → nixpacks, port=8080
func (c *Client) DetectRuntime(ctx context.Context, installationID int64, owner, repo, branch, pathPrefix string) (*DetectedRuntime, error) {
	entries, err := c.ListRepoTree(ctx, installationID, owner, repo, branch, pathPrefix)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Path)
	}
	prefixed := func(rel string) string {
		if pathPrefix == "" {
			return rel
		}
		return strings.TrimRight(pathPrefix, "/") + "/" + rel
	}
	return DetectFromFiles(names, func(rel string) string {
		content, _ := c.ReadFile(ctx, installationID, owner, repo, branch, prefixed(rel))
		return content
	}), nil
}

// DetectFromFiles applies the auto-detect rules to a directory listing.
// names are the entries of the service's directory; read returns a file's
// contents ("" when unreadable). Shared by the GitHub App path and the
// no-App path (internal/gitremote).
func DetectFromFiles(names []string, read func(rel string) string) *DetectedRuntime {
	has := func(name string) bool {
		for _, n := range names {
			if n == name {
				return true
			}
		}
		return false
	}
	if has("Dockerfile") {
		port := parseExposePort(read("Dockerfile"))
		if port == 0 {
			port = 8080
		}
		return &DetectedRuntime{Runtime: "dockerfile", Port: port, Reason: "Dockerfile detected"}
	}
	staticOnly := has("index.html") && !has("package.json") && !has("go.mod") && !has("Cargo.toml") &&
		!has("requirements.txt") && !has("pyproject.toml")
	if staticOnly {
		return &DetectedRuntime{Runtime: "static", Port: 80, Reason: "index.html only", Framework: "Static site"}
	}
	// Checked before package.json: ASP.NET templates often carry one for
	// front-end tooling. Not nixpacks: its C# provider defaults to the
	// .NET 6 SDK and hardcodes port 3000. A Dockerfile is the way to build
	// one, so that is what the answer says.
	var nestedCsproj string
	for _, n := range names {
		if !strings.HasSuffix(n, ".csproj") {
			continue
		}
		if !strings.Contains(n, "/") {
			return &DetectedRuntime{Runtime: "dockerfile", Port: 8080, Reason: ".NET project without a Dockerfile: add one, kuso can't build it otherwise", Framework: ".NET"}
		}
		if nestedCsproj == "" {
			nestedCsproj = n
		}
	}
	if has("package.json") {
		pkg := read("package.json")
		return &DetectedRuntime{Runtime: "nixpacks", Port: guessNodePort(pkg), Reason: "package.json detected", Framework: nodeFramework(pkg)}
	}
	if has("go.mod") {
		return &DetectedRuntime{Runtime: "nixpacks", Port: 8080, Reason: "go.mod detected", Framework: "Go"}
	}
	if has("Cargo.toml") {
		return &DetectedRuntime{Runtime: "nixpacks", Port: 8080, Reason: "Cargo.toml detected", Framework: "Rust"}
	}
	if has("requirements.txt") || has("pyproject.toml") {
		manifest := "requirements.txt"
		if !has(manifest) {
			manifest = "pyproject.toml"
		}
		return &DetectedRuntime{Runtime: "nixpacks", Port: 8080, Reason: "Python project detected", Framework: pythonFramework(read(manifest))}
	}
	if nestedCsproj != "" {
		dir := nestedCsproj[:strings.LastIndex(nestedCsproj, "/")]
		return &DetectedRuntime{Runtime: "nixpacks", Port: 8080, Reason: ".NET project found in " + dir + "/ — re-run with --path " + dir}
	}
	return &DetectedRuntime{Runtime: "nixpacks", Port: 8080, Reason: "fallback"}
}

// nodeFrameworks is checked in order: meta-frameworks before the bundler
// or server they're built on (Next.js ships with React, Nuxt with Vite).
var nodeFrameworks = []struct{ dep, name string }{
	{"next", "Next.js"},
	{"nuxt", "Nuxt"},
	{"@remix-run/node", "Remix"},
	{"@sveltejs/kit", "SvelteKit"},
	{"astro", "Astro"},
	{"@nestjs/core", "NestJS"},
	{"@angular/core", "Angular"},
	{"vite", "Vite"},
	{"express", "Express"},
	{"fastify", "Fastify"},
	{"hono", "Hono"},
	{"koa", "Koa"},
}

// nodeFramework names a Node app's framework from its package.json
// dependencies, falling back to "Node.js".
func nodeFramework(pkgJSON string) string {
	var pkg struct {
		Dependencies    map[string]string `json:"dependencies"`
		DevDependencies map[string]string `json:"devDependencies"`
	}
	if json.Unmarshal([]byte(pkgJSON), &pkg) == nil {
		for _, f := range nodeFrameworks {
			if _, ok := pkg.Dependencies[f.dep]; ok {
				return f.name
			}
			if _, ok := pkg.DevDependencies[f.dep]; ok {
				return f.name
			}
		}
	}
	return "Node.js"
}

var pythonFrameworkRE = regexp.MustCompile(`(?im)^\s*"?(django|fastapi|flask)\b`)

// pythonFramework names a Python app's framework from requirements.txt or
// pyproject.toml, falling back to "Python".
func pythonFramework(manifest string) string {
	m := pythonFrameworkRE.FindStringSubmatch(manifest)
	if m == nil {
		return "Python"
	}
	switch strings.ToLower(m[1]) {
	case "django":
		return "Django"
	case "fastapi":
		return "FastAPI"
	default:
		return "Flask"
	}
}

var exposeRE = regexp.MustCompile(`(?im)^\s*EXPOSE\s+(\d+)`)

// parseExposePort scans a Dockerfile for the first EXPOSE directive.
func parseExposePort(dockerfile string) int {
	m := exposeRE.FindStringSubmatch(dockerfile)
	if len(m) < 2 {
		return 0
	}
	var n int
	for _, c := range m[1] {
		if c < '0' || c > '9' {
			return 0
		}
		n = n*10 + int(c-'0')
		if n > 65535 {
			return 0
		}
	}
	return n
}

var startPortRE = regexp.MustCompile(`(?:^|\s)(?:-p[ =]?|--port[ =]|PORT=)["']?(\d{2,5})(?:["'\s]|$)`)

// guessNodePort returns the port the start script names as a number, else
// 3000: kuso sets PORT, which most frameworks follow.
func guessNodePort(pkgJSON string) int {
	var pkg struct {
		Scripts struct {
			Start string `json:"start"`
		} `json:"scripts"`
	}
	if json.Unmarshal([]byte(pkgJSON), &pkg) == nil {
		if m := startPortRE.FindStringSubmatch(pkg.Scripts.Start); m != nil {
			if n, err := strconv.Atoi(m[1]); err == nil && n <= 65535 {
				return n
			}
		}
	}
	return 3000
}
