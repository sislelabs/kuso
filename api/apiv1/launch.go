package v1

import (
	"path"
	"strings"
)

// Wire shapes for POST /api/launch/plan: look at a repo and propose one
// plan to run it (project, service, addons, release hook, variables), as
// a kuso.yml the caller applies.

// LaunchPlanRequest names the code to plan for. Either Files (a checkout
// the caller read itself: `kuso launch` in a repo) or RepoURL alone (the
// server reads a public github.com repo).
type LaunchPlanRequest struct {
	Project string `json:"project,omitempty"`
	RepoURL string `json:"repoUrl,omitempty"`
	Branch  string `json:"branch,omitempty"`
	Path    string `json:"path,omitempty"`
	// Names are the entries of the service's directory, a directory with
	// a trailing "/", plus the nested ones LaunchWantsFile asks for.
	Names []string `json:"names,omitempty"`
	// Files maps a path relative to the service directory to its
	// contents, for the paths LaunchWantsFile accepts.
	Files map[string]string `json:"files,omitempty"`
	// HealthPaths are health routes found in the source ("/healthz").
	HealthPaths []string `json:"healthPaths,omitempty"`
}

// LaunchPlan is the proposal. YAML is the kuso.yml that applies it.
type LaunchPlan struct {
	Project   string         `json:"project"`
	RepoURL   string         `json:"repoUrl,omitempty"`
	Branch    string         `json:"branch,omitempty"`
	Service   LaunchService  `json:"service"`
	Addons    []LaunchAddon  `json:"addons"`
	Env       []LaunchEnvVar `json:"env"`
	NeedValue []string       `json:"needValue"`
	Warnings  []string       `json:"warnings"`
	YAML      string         `json:"yaml"`
	// Refused says why the plan can't be applied as it is: a confirm
	// would fail, so there is nothing to confirm.
	Refused string `json:"refused,omitempty"`
}

// LaunchService is the one service the plan runs.
type LaunchService struct {
	Name       string   `json:"name"`
	Runtime    string   `json:"runtime"`
	Port       int      `json:"port"`
	Framework  string   `json:"framework,omitempty"`
	HealthPath string   `json:"healthPath,omitempty"`
	Release    []string `json:"release,omitempty"`
	// Why says what each choice was made from.
	Why []string `json:"why"`
}

// LaunchAddon is a datastore the code looks like it needs.
type LaunchAddon struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
	Why  string `json:"why"`
}

// LaunchEnvVar is a variable the plan sets: a reference to an addon, a
// value generated on the server, or a literal from .env.example.
type LaunchEnvVar struct {
	Key      string `json:"key"`
	Ref      string `json:"ref,omitempty"`
	Generate string `json:"generate,omitempty"`
	Value    string `json:"value,omitempty"`
	Why      string `json:"why"`
}

// launchFiles are the files the planner reads, relative to the service
// directory. Anything else in a request is ignored.
var launchFiles = []string{
	"Dockerfile", "package.json", "requirements.txt", "pyproject.toml", "Pipfile", "go.mod", "Cargo.toml",
	"Gemfile", "composer.json", "manage.py", "Procfile", "index.html",
	".env.example", ".env.sample", ".env.template", ".env.dist",
	"docker-compose.yml", "docker-compose.yaml", "compose.yml", "compose.yaml",
	"prisma/schema.prisma", "schema.prisma", "alembic.ini",
	"drizzle.config.ts", "drizzle.config.js", "drizzle.config.mjs",
	"pnpm-lock.yaml", "yarn.lock", "bun.lockb", "package-lock.json",
}

// launchDirs are the nested directories whose entries count: their
// presence decides the release hook.
var launchDirs = []string{"prisma", "db", "migrations", "drizzle", "alembic", "bin"}

// LaunchMaxFile caps one file the caller sends.
const LaunchMaxFile = 256 << 10

// LaunchWantsFile reports whether the planner reads the file at rel.
func LaunchWantsFile(rel string) bool {
	for _, f := range launchFiles {
		if rel == f {
			return true
		}
	}
	return false
}

// LaunchWantsDir reports whether the entries of the directory at rel
// matter to the planner.
func LaunchWantsDir(rel string) bool {
	rel = strings.Trim(path.Clean(rel), "/")
	for _, d := range launchDirs {
		if rel == d {
			return true
		}
	}
	return false
}
