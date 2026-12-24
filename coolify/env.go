package coolify

import (
	"fmt"
	"net/url"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// placeholderRepo is what Coolify puts in git_repository for apps that have
// no repo: image apps and pasted Dockerfiles.
const placeholderRepo = "coollabsio/coolify"

// HasRepo reports whether the app is built from a git repo of its own.
func (a *Application) HasRepo() bool {
	if strings.EqualFold(strings.TrimSpace(a.BuildPack), "dockerimage") || strings.TrimSpace(a.GitRepository) == "" {
		return false
	}
	return !strings.EqualFold(strings.TrimPrefix(NormalizeRepoURL(a.GitRepository), "https://github.com/"), placeholderRepo)
}

// DefaultRepo picks the repo and branch of a kuso project from its first
// git-backed app; both are "" when it has none, and the project then has no
// default repo.
func DefaultRepo(items []Item) (repoURL, branch string) {
	for _, it := range items {
		if it.App != nil && it.App.HasRepo() {
			return NormalizeRepoURL(it.App.GitRepository), it.App.GitBranch
		}
	}
	return "", ""
}

// AssignServiceSlugs gives every app in one kuso project its own service
// name. ServiceSlugFromApp only looks at the repo or image name, so a
// monorepo's apps, or a prod and a staging app from one repo, all derive the
// same slug; later ones get -2, -3, …. Apps are numbered in Coolify UUID
// order so a re-run maps each app back onto the same service.
func AssignServiceSlugs(items []Item) map[*Application]string {
	var apps []*Application
	for _, it := range items {
		if it.App != nil {
			apps = append(apps, it.App)
		}
	}
	sort.SliceStable(apps, func(i, j int) bool { return apps[i].UUID < apps[j].UUID })
	out := make(map[*Application]string, len(apps))
	taken := map[string]bool{}
	for _, a := range apps {
		out[a] = UniqueSlug(ServiceSlugFromApp(a), taken)
	}
	return out
}

// SameSource reports whether two repo URL + path pairs name the same source.
// It ignores scheme, credentials, host case and ".git", and the repo root is
// "", "/" or the "." the cluster fills in.
func SameSource(urlA, pathA, urlB, pathB string) bool {
	return repoKey(urlA) == repoKey(urlB) && repoDir(pathA) == repoDir(pathB)
}

func repoKey(s string) string {
	s = strings.TrimSuffix(strings.TrimSpace(s), ".git")
	if u, err := url.Parse(s); err == nil && u.Host != "" {
		return strings.ToLower(u.Host) + strings.TrimSuffix(u.Path, "/")
	}
	return s
}

func repoDir(p string) string { return path.Clean("/" + strings.TrimSpace(p)) }

// EnvPlan is one variable an imported service gets.
type EnvPlan struct {
	Key, Value string
	// Note is what the user has to know about it, "" when nothing.
	Note string
	// Addon is the imported addon Value refers to, "" when it is no reference.
	Addon string
}

// Hosts knows the names Coolify's Docker network resolves. None of them
// resolve in kuso.
type Hosts struct {
	items []Item
	addon map[*Database]string
}

// NewHosts takes everything on the Coolify instance, and the addon names the
// databases imported into the variables' own project get.
func NewHosts(all []Item, addons map[*Database]string) Hosts {
	return Hosts{items: all, addon: addons}
}

// PlanEnv maps an app's Coolify variables onto kuso. A URL of an imported
// database becomes a reference to its addon when the addon's URL means the
// same; any other address on the Coolify host is kept and noted, because the
// service can't reach it, or would go on using the old database.
func PlanEnv(envs []EnvVar, hosts Hosts) []EnvPlan {
	var out []EnvPlan
	for _, v := range SelectEnvVars(envs) {
		p := EnvPlan{Key: v.Key, Value: v.Value}
		for _, it := range hosts.items {
			if hosts.apply(it, &p) {
				break
			}
		}
		out = append(out, p)
	}
	return out
}

func (h Hosts) apply(it Item, p *EnvPlan) bool {
	if it.Database == nil {
		uuid := ItemUUID(it)
		if uuid == "" || !addresses(p.Value, uuid) {
			return false
		}
		p.Note = fmt.Sprintf("points at the Coolify %s %q, whose name doesn't resolve in kuso; use `${{ <service>.URL }}` of the service that replaces it", ItemKind(it), it.Name)
		return true
	}
	d := it.Database
	internal := addresses(p.Value, d.UUID)
	if u, err := url.Parse(d.InternalDBURL); err == nil && u.Hostname() != "" {
		internal = internal || addresses(p.Value, u.Hostname())
	}
	external := false
	if u, err := url.Parse(d.ExternalDBURL); err == nil && u.Port() != "" {
		external = addresses(p.Value, u.Host)
	}
	if !internal && !external {
		return false
	}
	addon, imported := h.addon[d]
	kind := AddonKindFromCoolify(d.DatabaseType)
	switch {
	case !imported || kind == "":
		p.Note = fmt.Sprintf("points at the Coolify database %q, which is not imported into this project", d.Name)
	default:
		if key, ok := addonURLKey(kind, p.Value, d); ok {
			p.Value, p.Addon = "${{ "+addon+"."+key+" }}", addon
			p.Note = fmt.Sprintf("pointed at the Coolify database %q → %s, the new addon, which starts empty", d.Name, p.Value)
			return true
		}
		p.Note = fmt.Sprintf("points at the Coolify database %q, and the addon's own URL doesn't mean the same — kept as is; build it from the variables of addon `%s` (`${{ %s.<KEY> }}`), and change the user and password that go with it too", d.Name, addon, addon)
	}
	return true
}

// addresses reports whether value calls host: as the host of a URL, as
// host:port or bare. Coolify also names containers <uuid>-<number>.
func addresses(value, host string) bool {
	if host == "" {
		return false
	}
	return regexp.MustCompile(`(?i)(?:^|[@/,\s=])` + regexp.QuoteMeta(host) + `(?:-\d+)?(?:[:/,?#\s]|$)`).MatchString(value)
}

// addonURLKey returns the addon key whose URL means what value does: the same
// scheme and database as Coolify's own URL for it, and no further options.
func addonURLKey(kind, value string, d *Database) (string, bool) {
	got, err := url.Parse(value)
	if err != nil || got.Host == "" || got.Fragment != "" {
		return "", false
	}
	keys := map[string]struct {
		key     string
		schemes []string
	}{
		"postgres":   {"DATABASE_URL", []string{"postgres", "postgresql"}},
		"redis":      {"REDIS_URL", []string{"redis"}},
		"mongodb":    {"MONGO_URL", []string{"mongodb"}},
		"mysql":      {"MYSQL_URL", []string{"mysql"}},
		"clickhouse": {"CLICKHOUSE_NATIVE_URL", []string{"clickhouse"}},
	}
	k, ok := keys[kind]
	if !ok || !slices.Contains(k.schemes, strings.ToLower(got.Scheme)) {
		return "", false
	}
	for name, vals := range got.Query() {
		if name != "sslmode" && !(name == "authSource" && len(vals) == 1 && vals[0] == "admin") && !(name == "directConnection" && kind == "mongodb") {
			return "", false
		}
	}
	db := strings.Trim(got.Path, "/")
	if kind == "redis" {
		return k.key, db == "" || db == "0"
	}
	want := d.PostgresDB
	if u, err := url.Parse(d.InternalDBURL); err == nil && want == "" {
		want = strings.Trim(u.Path, "/")
	}
	return k.key, db == want
}
