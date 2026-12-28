// Coolify v4 resource shapes. Only the fields kuso actually consumes
// are typed — the rest stay as raw json.RawMessage / interface{} so
// upstream Coolify can add fields without breaking our decode.

package coolify

import (
	"encoding/json"
	"strings"
)

// Project is a Coolify project — the top-level grouping that holds
// environments, applications, services, databases.
type Project struct {
	ID          int    `json:"id"`
	UUID        string `json:"uuid"`
	Name        string `json:"name"`
	Description string `json:"description"`
	// Environments comes from the per-project endpoint only: the list
	// answer is large enough for thousands of projects with thousands each.
	Environments capped[Environment] `json:"environments,omitempty"`
}

// listedProject is a Project in the list answer.
type listedProject struct {
	Project
	Environments json.RawMessage `json:"environments"`
}

type Environment struct {
	ID          int    `json:"id"`
	UUID        string `json:"uuid"`
	Name        string `json:"name"`
	ProjectID   int    `json:"project_id"`
	Description string `json:"description,omitempty"`
}

// Application covers Coolify's "Application" resource — git-backed
// builds in nixpacks / dockerfile / dockercompose modes. Many
// Coolify-specific fields elided; we only need the bits that map
// onto a kuso service.
type Application struct {
	ID            int    `json:"id"`
	UUID          string `json:"uuid"`
	Name          string `json:"name"`
	Description   string `json:"description"`
	BuildPack     string `json:"build_pack"` // nixpacks | dockerfile | dockerimage | dockercompose | static
	GitRepository string `json:"git_repository"`
	GitBranch     string `json:"git_branch"`
	GitFullURL    string `json:"git_full_url"`
	GitCommitSHA  string `json:"git_commit_sha,omitempty"`
	BaseDirectory string `json:"base_directory,omitempty"`
	// Comma-separated list of "https://host[,…]" — Coolify packs
	// multiple domains into one string, we split.
	FQDN string `json:"fqdn"`
	// Build/runtime knobs.
	BuildCommand   string `json:"build_command,omitempty"`
	InstallCommand string `json:"install_command,omitempty"`
	StartCommand   string `json:"start_command,omitempty"`
	// Dockerfile is the text of an app made from a pasted Dockerfile.
	Dockerfile         string `json:"dockerfile,omitempty"`
	DockerfileLocation string `json:"dockerfile_location,omitempty"`
	DockerfileTarget   string `json:"dockerfile_target_build,omitempty"`
	PortsExposes       string `json:"ports_exposes,omitempty"` // comma-separated
	PortsMappings      string `json:"ports_mappings,omitempty"`
	HealthCheckEnabled bool   `json:"health_check_enabled,omitempty"`
	HealthCheckPath    string `json:"health_check_path,omitempty"`
	HealthCheckPort    string `json:"health_check_port,omitempty"`
	PublishDirectory   string `json:"publish_directory,omitempty"`
	// build_pack=dockerimage: a prebuilt registry image, no git repo.
	DockerRegistryImageName string `json:"docker_registry_image_name,omitempty"`
	DockerRegistryImageTag  string `json:"docker_registry_image_tag,omitempty"`
	EnvironmentID           int    `json:"environment_id"`
	CreatedAt               string `json:"created_at"`
	UpdatedAt               string `json:"updated_at"`

	// Only reported, never carried over.
	PreDeploymentCommand   text `json:"pre_deployment_command,omitempty"`
	PostDeploymentCommand  text `json:"post_deployment_command,omitempty"`
	LimitsMemory           text `json:"limits_memory,omitempty"`
	LimitsCPUs             text `json:"limits_cpus,omitempty"`
	CustomDockerRunOptions text `json:"custom_docker_run_options,omitempty"`
	CustomNetworkAliases   text `json:"custom_network_aliases,omitempty"`
	CustomNginxConfig      text `json:"custom_nginx_configuration,omitempty"`
	HTTPBasicAuthEnabled   text `json:"is_http_basic_auth_enabled,omitempty"`
	HTTPBasicAuthUsername  text `json:"http_basic_auth_username,omitempty"`
	SwarmReplicas          text `json:"swarm_replicas,omitempty"`

	// Coolify serves these on their own endpoints; Snapshot fills them in.
	Storages       []string `json:"-"` // one description per volume or file mount
	ScheduledTasks []string `json:"-"`
	// Unchecked names what Snapshot could not read about the app, or left
	// out because there was too much of it.
	Unchecked []string `json:"-"`
}

// text decodes any JSON scalar. Coolify has changed the type of columns
// between releases, and a setting we only report must not fail the import.
type text string

func (t *text) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		*t = text(s)
		return nil
	}
	*t = text(b)
	return nil
}

func (t text) on() bool { return t == "true" || t == "1" }

// Service is Coolify's pre-baked one-click stack (a docker-compose
// under the hood). We classify these as compose and skip — the user
// asked for compose to be skipped entirely.
type Service struct {
	UUID          string `json:"uuid"`
	Name          string `json:"name"`
	ServiceType   string `json:"service_type,omitempty"`
	EnvironmentID int    `json:"environment_id"`
	Description   string `json:"description"`
}

// Database covers Coolify's standalone database resources (postgres,
// redis, mongodb, mysql, mariadb, clickhouse, dragonfly, keydb).
// The redis variant returns "standalone-redis" — we strip the prefix
// when mapping onto kuso addon kinds.
type Database struct {
	UUID          string `json:"uuid"`
	Name          string `json:"name"`
	DatabaseType  string `json:"database_type"`
	Image         string `json:"image,omitempty"`
	EnvironmentID int    `json:"environment_id"`
	IsPublic      bool   `json:"is_public,omitempty"`
	PublicPort    int    `json:"public_port,omitempty"`
	InternalDBURL string `json:"internal_db_url,omitempty"`
	ExternalDBURL string `json:"external_db_url,omitempty"`
	IsLogDrain    bool   `json:"is_log_drain_enabled,omitempty"`
	CreatedAt     string `json:"created_at"`
	UpdatedAt     string `json:"updated_at"`
	// Postgres-specific (omitempty silently noop on other kinds):
	PostgresUser     string `json:"postgres_user,omitempty"`
	PostgresPassword string `json:"postgres_password,omitempty"`
	PostgresDB       string `json:"postgres_db,omitempty"`
}

// EnvVar is one application/service env var. With a write-scope token both
// value and real_value come back populated; see EffectiveValue.
type EnvVar struct {
	UUID        string `json:"uuid"`
	Key         string `json:"key"`
	Value       string `json:"value,omitempty"`
	RealValue   string `json:"real_value,omitempty"`
	IsBuildtime bool   `json:"is_buildtime,omitempty"`
	IsRuntime   bool   `json:"is_runtime,omitempty"`
	IsLiteral   bool   `json:"is_literal,omitempty"`
	IsMultiline bool   `json:"is_multiline,omitempty"`
	IsShared    bool   `json:"is_shared,omitempty"`
	IsPreview   bool   `json:"is_preview,omitempty"`
	IsCoolify   bool   `json:"is_coolify,omitempty"` // Coolify-managed, skip
	Order       int    `json:"order,omitempty"`
}

// EffectiveValue is the value the container sees. value can be a reference
// like "{{ team.SECRET }}", which only real_value resolves, but real_value is
// written for a .env file: single-quoted for a literal or multiline variable,
// backslash-escaped otherwise, with JSON objects and arrays left alone.
func (e EnvVar) EffectiveValue() string {
	resolved := e.RealValue
	if resolved == "" || resolved == e.Value || resolved == "'"+e.Value+"'" || resolved == envEscaper.Replace(e.Value) {
		return e.Value
	}
	if e.IsLiteral || e.IsMultiline {
		if n := len(resolved); n >= 2 && resolved[0] == '\'' && resolved[n-1] == '\'' {
			return resolved[1 : n-1]
		}
		return resolved
	}
	if raw := envUnescaper.Replace(resolved); envEscaper.Replace(raw) == resolved {
		return raw
	}
	return resolved // not escaped: JSON, or a Coolify that doesn't escape
}

// envEscaper is Coolify's escapeEnvVariables.
var (
	envEscaper   = strings.NewReplacer(`\`, `\\`, "\r", `\r`, "\t", `\t`, "\x00", `\0`, `"`, `\"`, `'`, `\'`)
	envUnescaper = strings.NewReplacer(`\\`, `\`, `\r`, "\r", `\t`, "\t", `\0`, "\x00", `\"`, `"`, `\'`, `'`)
)

// SelectEnvVars normalizes a Coolify app's raw env list into the set
// kuso should import: it drops Coolify-managed vars (is_coolify) and
// preview-scoped duplicates (is_preview — Coolify stores the same key
// once per environment, so a key set for both production and previews
// arrives twice; kuso previews inherit from production, so the preview
// copy is redundant), then dedupes by key (last non-preview wins).
// Without this, importing an app whose key exists in two Coolify
// environments fails kuso's "duplicate env var name" validation.
// Returns ordered (Key, Value) pairs, preserving first-seen order.
func SelectEnvVars(in []EnvVar) []struct{ Key, Value string } {
	seen := map[string]int{} // key → index in out
	var out []struct{ Key, Value string }
	for _, e := range in {
		if e.IsCoolify || e.IsPreview || e.Key == "" {
			continue
		}
		if idx, ok := seen[e.Key]; ok {
			out[idx].Value = e.EffectiveValue() // last-wins
			continue
		}
		seen[e.Key] = len(out)
		out = append(out, struct{ Key, Value string }{e.Key, e.EffectiveValue()})
	}
	return out
}
