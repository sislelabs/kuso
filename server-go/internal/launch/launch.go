// Package launch looks at a repo and proposes the one plan that runs it:
// a project, a service with its runtime, port, health check and release
// hook, the addons its dependencies point at, and the variables its
// .env.example lists. The plan is a kuso.yml, so applying it is an
// ordinary apply and every guess is visible before anything changes.
package launch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	apiv1 "github.com/sislelabs/kuso/api/apiv1"
	"github.com/sislelabs/kuso/compose"

	"kuso/server/internal/github"
	"kuso/server/internal/projects"
	"kuso/server/internal/spec"
)

// ErrInvalid is a request the planner can't plan for.
var ErrInvalid = errors.New("launch: invalid")

// addonRule maps code signals to an addon kind.
type addonRule struct {
	kind, name string
	// deps are package names (npm, PyPI, gems) and module path prefixes
	// (go.mod) that point at it.
	deps []string
	// prisma is the datasource provider in schema.prisma.
	prisma string
	// envKeys in .env.example that point at it.
	envKeys []string
	// provides are the variables its connection Secret brings, which a
	// service that mounts it gets without setting anything.
	provides []string
	// url is the provided key a differently named URL variable maps to.
	url string
	// words in a variable's name that mean it wants this addon's URL.
	words []string
}

var addonRules = []addonRule{
	{kind: "postgres", name: "db",
		deps:     []string{"pg", "postgres", "pg-promise", "@neondatabase/serverless", "@vercel/postgres", "psycopg2", "psycopg2-binary", "psycopg", "asyncpg", "github.com/lib/pq", "github.com/jackc/pgx", "gem:pg"},
		prisma:   "postgresql",
		envKeys:  []string{"POSTGRES_URL", "POSTGRES_HOST", "PGHOST"},
		provides: []string{"DATABASE_URL", "DIRECT_URL", "POSTGRES_HOST", "POSTGRES_PORT", "POSTGRES_USER", "POSTGRES_PASSWORD", "POSTGRES_DB"},
		url:      "DATABASE_URL", words: []string{"DATABASE", "POSTGRES", "PG", "DB"}},
	{kind: "mysql", name: "db",
		deps:     []string{"mysql2", "mysql", "pymysql", "mysqlclient", "github.com/go-sql-driver/mysql", "gem:mysql2"},
		prisma:   "mysql",
		envKeys:  []string{"MYSQL_URL", "MYSQL_HOST"},
		provides: []string{"MYSQL_URL", "DATABASE_URL", "MYSQL_HOST", "MYSQL_PORT", "MYSQL_USER", "MYSQL_PASSWORD", "MYSQL_DB"},
		url:      "MYSQL_URL", words: []string{"MYSQL", "DATABASE", "DB"}},
	{kind: "mongodb", name: "mongo",
		deps:     []string{"mongodb", "mongoose", "pymongo", "motor", "go.mongodb.org/mongo-driver", "gem:mongoid"},
		prisma:   "mongodb",
		envKeys:  []string{"MONGO_URL", "MONGODB_URI", "MONGO_URI", "MONGODB_URL"},
		provides: []string{"MONGO_URL", "MONGODB_URI", "MONGO_HOST", "MONGO_PORT", "MONGO_USER", "MONGO_PASSWORD", "MONGO_DB"},
		url:      "MONGO_URL", words: []string{"MONGO"}},
	{kind: "valkey", name: "cache",
		deps:     []string{"ioredis", "redis", "bullmq", "bull", "rq", "django-redis", "github.com/redis/go-redis", "github.com/go-redis/redis", "github.com/gomodule/redigo", "gem:redis", "gem:sidekiq"},
		envKeys:  []string{"REDIS_URL", "REDIS_HOST", "VALKEY_URL"},
		provides: []string{"VALKEY_URL", "REDIS_URL", "VALKEY_HOST", "VALKEY_PORT", "REDIS_PASSWORD"},
		url:      "REDIS_URL", words: []string{"REDIS", "VALKEY", "CACHE"}},
	{kind: "s3", name: "storage",
		deps:     []string{"@aws-sdk/client-s3", "aws-sdk", "minio", "boto3", "github.com/aws/aws-sdk-go-v2/service/s3", "github.com/aws/aws-sdk-go/service/s3", "github.com/minio/minio-go", "gem:aws-sdk-s3"},
		envKeys:  []string{"S3_BUCKET", "AWS_S3_BUCKET", "S3_ENDPOINT", "AWS_BUCKET"},
		provides: []string{"S3_ENDPOINT", "S3_BUCKET", "S3_REGION", "S3_ACCESS_KEY_ID", "S3_SECRET_ACCESS_KEY", "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_REGION", "AWS_DEFAULT_REGION"}},
	{kind: "rabbitmq", name: "queue",
		deps:     []string{"amqplib", "amqp-connection-manager", "pika", "aio-pika", "github.com/rabbitmq/amqp091-go", "github.com/streadway/amqp", "gem:bunny"},
		envKeys:  []string{"AMQP_URL", "RABBITMQ_URL"},
		provides: []string{"AMQP_URL", "RABBITMQ_URL", "RABBITMQ_HOST", "RABBITMQ_PORT", "RABBITMQ_USER", "RABBITMQ_PASSWORD"},
		url:      "AMQP_URL", words: []string{"AMQP", "RABBIT"}},
	{kind: "nats", name: "nats",
		deps:     []string{"nats", "nats-py", "github.com/nats-io/nats.go"},
		envKeys:  []string{"NATS_URL"},
		provides: []string{"NATS_URL", "NATS_HOST", "NATS_PORT", "NATS_TOKEN"},
		url:      "NATS_URL", words: []string{"NATS"}},
	{kind: "redpanda", name: "kafka",
		deps:     []string{"kafkajs", "@confluentinc/kafka-javascript", "kafka-python", "confluent-kafka", "github.com/segmentio/kafka-go", "github.com/IBM/sarama", "github.com/Shopify/sarama"},
		envKeys:  []string{"KAFKA_BROKERS", "KAFKA_URL"},
		provides: []string{"REDPANDA_URL", "KAFKA_HOST", "KAFKA_PORT", "KAFKA_BROKERS"},
		url:      "KAFKA_BROKERS", words: []string{"KAFKA"}},
}

// source is what the planner reads: the request's files, or a remote's.
type source struct {
	names map[string]bool
	files map[string]string
}

func (s source) has(name string) bool { return s.names[name] || s.files[name] != "" }

func (s source) read(rel string) string { return s.files[rel] }

// Plan proposes the plan for req.
func Plan(ctx context.Context, req apiv1.LaunchPlanRequest) (*apiv1.LaunchPlan, error) {
	src := source{names: map[string]bool{}, files: map[string]string{}}
	for _, n := range req.Names {
		src.names[strings.TrimPrefix(path.Clean("/"+n), "/")+suffixSlash(n)] = true
	}
	for rel, content := range req.Files {
		rel = strings.TrimPrefix(path.Clean("/"+rel), "/")
		if apiv1.LaunchWantsFile(rel) && len(content) <= apiv1.LaunchMaxFile {
			src.files[rel] = content
			src.names[rel] = true
		}
	}
	if strings.TrimSpace(req.RepoURL) == "" {
		return nil, fmt.Errorf("%w: kuso builds from a git repo; push the code and pass its URL (or run 'kuso launch' in a checkout with an origin remote)", ErrInvalid)
	}
	project := projects.SlugifyServiceName(req.Project)
	if project == "" {
		project = projects.SlugifyServiceName(repoName(req.RepoURL))
	}
	if project == "" {
		return nil, fmt.Errorf("%w: name the project (--project)", ErrInvalid)
	}
	p := &apiv1.LaunchPlan{Project: project, RepoURL: req.RepoURL, Branch: req.Branch, Addons: []apiv1.LaunchAddon{}, Env: []apiv1.LaunchEnvVar{}, NeedValue: []string{}, Warnings: []string{}}

	var root []string
	for n := range src.names {
		if !strings.Contains(strings.TrimSuffix(n, "/"), "/") {
			root = append(root, strings.TrimSuffix(n, "/"))
		}
	}
	sort.Strings(root)
	det := github.DetectFromFiles(root, src.read)
	svc := apiv1.LaunchService{Name: "web", Runtime: det.Runtime, Port: det.Port, Framework: det.Framework,
		Why: []string{fmt.Sprintf("runtime %s, port %d: %s", det.Runtime, det.Port, det.Reason)}}

	deps := dependencies(src)
	prisma := prismaProvider(src.read("prisma/schema.prisma") + src.read("schema.prisma"))
	example := parseEnvExample(firstOf(src, ".env.example", ".env.sample", ".env.template", ".env.dist"))
	planned := map[string]addonRule{}
	add := func(r addonRule, why string) {
		if _, ok := planned[r.kind]; ok {
			return
		}
		// One SQL database: the name db is taken by whichever comes first.
		if (r.kind == "mysql" && planned["postgres"].kind != "") || (r.kind == "postgres" && planned["mysql"].kind != "") {
			return
		}
		planned[r.kind] = r
		p.Addons = append(p.Addons, apiv1.LaunchAddon{Name: r.name, Kind: r.kind, Why: why})
	}
	if svc.Runtime != "static" {
		// The schema's provider is the surest signal, so it picks first.
		for _, r := range addonRules {
			if r.prisma != "" && prisma == r.prisma {
				add(r, "prisma/schema.prisma uses the "+prisma+" provider")
			}
		}
		for _, r := range addonRules {
			if d := firstDep(deps, r.deps); d != "" {
				add(r, "the code depends on "+strings.TrimPrefix(d, "gem:"))
				continue
			}
			for _, k := range r.envKeys {
				if _, ok := example[k]; ok {
					add(r, ".env.example sets "+k)
					break
				}
			}
		}
		if v, ok := example["DATABASE_URL"]; ok && len(planned) == 0 && strings.HasPrefix(v, "postgres") {
			add(addonRules[0], ".env.example's DATABASE_URL is a postgres URL")
		}
		for _, a := range composeAddons(ctx, firstOf(src, "docker-compose.yml", "docker-compose.yaml", "compose.yml", "compose.yaml"), project) {
			for _, r := range addonRules {
				if r.kind == a {
					add(r, "the compose file runs "+a)
				}
			}
		}
	}
	if prisma == "sqlite" {
		p.Warnings = append(p.Warnings, "prisma uses SQLite: give the service a volume or switch to postgres, or its data goes with every deploy")
	}

	svc.Release = releaseCommand(src, deps)
	if len(svc.Release) > 0 {
		svc.Why = append(svc.Why, "release hook "+strings.Join(svc.Release, " ")+": runs the migrations before each deploy")
	}
	svc.HealthPath = healthPath(req.HealthPaths)
	if svc.HealthPath != "" {
		svc.Why = append(svc.Why, "health check "+svc.HealthPath+": a health route in the source")
	}

	providedBy := map[string]string{}
	for _, r := range planned {
		for _, k := range r.provides {
			providedBy[k] = r.name
		}
	}
	keys := make([]string, 0, len(example))
	for k := range example {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := example[k]
		switch {
		case k == "PORT" || k == "HOST" || k == "HOSTNAME":
		case providedBy[k] != "":
		case refFor(k, planned) != "":
			p.Env = append(p.Env, apiv1.LaunchEnvVar{Key: k, Ref: refFor(k, planned), Why: "points at an addon under another name"})
		case generatable(k):
			p.Env = append(p.Env, apiv1.LaunchEnvVar{Key: k, Generate: "hex32", Why: "a random secret, made on the server once"})
		case secretLike(k) || placeholder(v):
			p.NeedValue = append(p.NeedValue, k)
		default:
			p.Env = append(p.Env, apiv1.LaunchEnvVar{Key: k, Value: v, Why: "from .env.example"})
		}
	}
	if svc.Framework == "Next.js" && len(p.Addons) > 0 {
		p.Warnings = append(p.Warnings, "next build runs without access to the databases: keep queries out of build time (generateStaticParams, static pages) or the build fails")
	}
	if n := composeServices(ctx, firstOf(src, "docker-compose.yml", "docker-compose.yaml", "compose.yml", "compose.yaml"), project); n > 1 {
		p.Warnings = append(p.Warnings, fmt.Sprintf("the compose file builds %d services; this plan runs one. For all of them: kuso import compose", n))
	}
	if strings.Contains(det.Reason, "add one") || strings.Contains(det.Reason, "re-run with") {
		p.Warnings = append(p.Warnings, det.Reason)
	}
	p.Service = svc
	out, err := renderYAML(p, req.Path)
	if err != nil {
		return nil, err
	}
	p.YAML = out
	return p, nil
}

func suffixSlash(n string) string {
	if strings.HasSuffix(n, "/") {
		return "/"
	}
	return ""
}

func repoName(u string) string {
	u = strings.TrimSuffix(strings.TrimRight(strings.TrimSpace(u), "/"), ".git")
	if i := strings.LastIndexAny(u, "/:"); i >= 0 {
		return u[i+1:]
	}
	return u
}

func firstOf(s source, names ...string) string {
	for _, n := range names {
		if c := s.read(n); c != "" {
			return c
		}
	}
	return ""
}

func firstDep(have map[string]bool, want []string) string {
	for _, d := range want {
		if have[d] {
			return d
		}
		if strings.Contains(d, "/") && !strings.HasPrefix(d, "@") {
			for h := range have {
				if strings.HasPrefix(h, d) {
					return d
				}
			}
		}
	}
	return ""
}

var (
	reqLineRE  = regexp.MustCompile(`(?m)^\s*([A-Za-z0-9_.\-]+)`)
	pyQuotedRE = regexp.MustCompile(`["']([A-Za-z0-9_.\-]+)\s*(?:\[[^\]]*\])?\s*(?:[<>=~!;]|["'])`)
	goModRE    = regexp.MustCompile(`(?m)^\s*(?:require\s+)?([a-z0-9.\-]+\.[a-z]+/[^\s]+)\s+v`)
	gemRE      = regexp.MustCompile(`(?m)^\s*gem\s+["']([^"']+)["']`)
	prismaRE   = regexp.MustCompile(`(?s)datasource\s+\w+\s*\{[^}]*provider\s*=\s*"([a-z]+)"`)
)

// dependencies collects package names from every manifest present.
func dependencies(s source) map[string]bool {
	out := map[string]bool{}
	var pkg struct {
		Dependencies    map[string]string `json:"dependencies"`
		DevDependencies map[string]string `json:"devDependencies"`
	}
	if json.Unmarshal([]byte(s.read("package.json")), &pkg) == nil {
		for k := range pkg.Dependencies {
			out[k] = true
		}
		for k := range pkg.DevDependencies {
			out[k] = true
		}
	}
	for _, m := range reqLineRE.FindAllStringSubmatch(s.read("requirements.txt"), -1) {
		out[strings.ToLower(m[1])] = true
	}
	for _, f := range []string{"pyproject.toml", "Pipfile"} {
		for _, m := range pyQuotedRE.FindAllStringSubmatch(s.read(f), -1) {
			out[strings.ToLower(m[1])] = true
		}
		for _, m := range regexp.MustCompile(`(?m)^([A-Za-z0-9_.\-]+)\s*=`).FindAllStringSubmatch(s.read(f), -1) {
			out[strings.ToLower(m[1])] = true
		}
	}
	for _, m := range goModRE.FindAllStringSubmatch(s.read("go.mod"), -1) {
		out[m[1]] = true
	}
	for _, m := range gemRE.FindAllStringSubmatch(s.read("Gemfile"), -1) {
		out["gem:"+m[1]] = true
	}
	return out
}

func prismaProvider(schema string) string {
	if m := prismaRE.FindStringSubmatch(schema); m != nil {
		return m[1]
	}
	return ""
}

// parseEnvExample reads KEY=VALUE lines, unquoting values.
func parseEnvExample(raw string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "export "))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		k = strings.TrimSpace(k)
		if !ok || !envKeyRE.MatchString(k) {
			continue
		}
		v = strings.TrimSpace(v)
		if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
			v = v[1 : len(v)-1]
		} else if i := strings.Index(v, " #"); i >= 0 {
			v = strings.TrimSpace(v[:i])
		}
		out[k] = v
	}
	return out
}

var envKeyRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// refFor is the addon reference for a URL variable named differently
// from what the addon provides ("POSTGRES_URL" → db.DATABASE_URL).
func refFor(key string, planned map[string]addonRule) string {
	if !strings.HasSuffix(key, "_URL") && !strings.HasSuffix(key, "_URI") && !strings.HasSuffix(key, "_DSN") && !strings.HasSuffix(key, "_CONNECTION_STRING") {
		return ""
	}
	kinds := make([]string, 0, len(planned))
	for k := range planned {
		kinds = append(kinds, k)
	}
	sort.Strings(kinds)
	for _, kind := range kinds {
		r := planned[kind]
		if r.url == "" {
			continue
		}
		for _, w := range r.words {
			for _, part := range strings.Split(key, "_") {
				if part == w {
					return "${{ " + r.name + "." + r.url + " }}"
				}
			}
		}
	}
	return ""
}

var generatableNames = []string{"SECRET", "SECRET_KEY", "SECRET_KEY_BASE", "APP_KEY", "APP_SECRET", "AUTH_SECRET",
	"NEXTAUTH_SECRET", "BETTER_AUTH_SECRET", "PAYLOAD_SECRET", "DJANGO_SECRET_KEY", "FLASK_SECRET_KEY", "ENCRYPTION_KEY"}

// generatable: a secret the app makes up for itself, so any random value
// works. A third party's key (STRIPE_SECRET_KEY) is not.
func generatable(k string) bool {
	if slices.Contains(generatableNames, k) {
		return true
	}
	if strings.Contains(k, "PUBLIC") || strings.Contains(k, "PRIVATE_KEY") {
		return false
	}
	for _, w := range []string{"JWT", "SESSION", "COOKIE", "CSRF", "SIGNING"} {
		if strings.Contains(k, w) && (strings.HasSuffix(k, "SECRET") || strings.HasSuffix(k, "KEY")) {
			return true
		}
	}
	return false
}

func secretLike(k string) bool {
	for _, w := range []string{"SECRET", "TOKEN", "PASSWORD", "PASS", "_KEY", "APIKEY", "CREDENTIAL", "DSN", "WEBHOOK"} {
		if strings.Contains(k, w) {
			return true
		}
	}
	return false
}

func placeholder(v string) bool {
	l := strings.ToLower(v)
	if l == "" {
		return true
	}
	for _, w := range []string{"localhost", "127.0.0.1", "0.0.0.0", "example", "changeme", "change-me", "your", "xxx", "<", "todo", "replace"} {
		if strings.Contains(l, w) {
			return true
		}
	}
	return false
}

var migrateScripts = []string{"migrate:deploy", "db:migrate:deploy", "migrate:prod", "db:migrate", "migrate", "migration:run", "migrations:run", "db:push"}

// releaseCommand is the migration step to run before each deploy.
func releaseCommand(s source, deps map[string]bool) []string {
	if s.has("prisma/migrations/") {
		return []string{"npx", "prisma", "migrate", "deploy"}
	}
	var pkg struct {
		Scripts map[string]string `json:"scripts"`
	}
	if json.Unmarshal([]byte(s.read("package.json")), &pkg) == nil {
		for _, name := range migrateScripts {
			if _, ok := pkg.Scripts[name]; ok && name != "db:push" {
				return []string{packageManager(s), "run", name}
			}
		}
	}
	switch {
	case s.has("manage.py"):
		return []string{"python", "manage.py", "migrate", "--noinput"}
	case s.has("bin/rails") && s.has("db/migrate/"):
		return []string{"bin/rails", "db:migrate"}
	case s.has("alembic.ini"):
		return []string{"alembic", "upgrade", "head"}
	}
	return nil
}

func packageManager(s source) string {
	switch {
	case s.has("pnpm-lock.yaml"):
		return "pnpm"
	case s.has("yarn.lock"):
		return "yarn"
	case s.has("bun.lockb"):
		return "bun"
	}
	return "npm"
}

var healthPreference = []string{"/healthz", "/health", "/api/health", "/api/healthz", "/livez", "/up", "/ping"}

func healthPath(found []string) string {
	for _, p := range healthPreference {
		if slices.Contains(found, p) {
			return p
		}
	}
	return ""
}

// composeAddons are the addon kinds a compose file runs.
func composeAddons(ctx context.Context, raw, project string) []string {
	doc := convertCompose(ctx, raw, project)
	if doc == nil {
		return nil
	}
	var out []string
	for _, a := range doc.Addons {
		out = append(out, a.Kind)
	}
	return out
}

// composeServices counts the compose services kuso would build or run.
func composeServices(ctx context.Context, raw, project string) int {
	if doc := convertCompose(ctx, raw, project); doc != nil {
		return len(doc.Services)
	}
	return 0
}

func convertCompose(ctx context.Context, raw, project string) *compose.Doc {
	if raw == "" {
		return nil
	}
	proj, err := compose.ParseUploaded(ctx, []byte(raw))
	if err != nil {
		return nil
	}
	doc, _ := compose.Convert(proj, project)
	return doc
}

// renderYAML writes the plan as a kuso.yml and parses it back, so what
// the caller applies is exactly what was planned and is valid.
func renderYAML(p *apiv1.LaunchPlan, subdir string) (string, error) {
	svc := spec.ServiceSpec{Name: p.Service.Name, Repo: p.RepoURL, Branch: p.Branch, Path: strings.Trim(subdir, "/"),
		Runtime: p.Service.Runtime, Port: int32(p.Service.Port)}
	if len(p.Service.Release) > 0 {
		svc.Release = &spec.ReleaseSpec{Command: p.Service.Release}
	}
	if p.Service.HealthPath != "" {
		svc.Healthcheck = &spec.HealthcheckSpec{Path: p.Service.HealthPath}
	}
	names := []string{}
	f := &spec.File{APIVersion: "kuso/v1", Project: p.Project}
	for _, a := range p.Addons {
		f.Addons = append(f.Addons, spec.AddonSpec{Name: a.Name, Kind: a.Kind})
		names = append(names, a.Name)
	}
	svc.Addons = &names
	if len(p.Env) > 0 {
		svc.Env = map[string]spec.EnvValue{}
		for _, e := range p.Env {
			switch {
			case e.Ref != "":
				svc.Env[e.Key] = spec.EnvValue{Value: e.Ref}
			case e.Generate != "":
				svc.Env[e.Key] = spec.EnvValue{Generate: e.Generate}
			default:
				svc.Env[e.Key] = spec.EnvValue{Value: e.Value}
			}
		}
	}
	f.Services = []spec.ServiceSpec{svc}
	b, err := yaml.Marshal(f)
	if err != nil {
		return "", fmt.Errorf("render kuso.yml: %w", err)
	}
	if _, err := spec.Parse(b); err != nil {
		return "", fmt.Errorf("%w: the planned kuso.yml doesn't parse: %s", ErrInvalid, err.Error())
	}
	return "# kuso.yml written by kuso launch. Reference: docs/KUSO_YML.md\n" + string(b), nil
}
