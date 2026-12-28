package compose

import (
	"maps"
	"path"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/compose-spec/compose-go/v2/types"
)

// datastorePorts are the ports datastore images that stay plain services
// listen on, so one without `ports` isn't given the default port.
var datastorePorts = map[string]int32{
	"mariadb": 3306, "bitnami/mariadb": 3306,
	"memcached": 11211, "bitnami/memcached": 11211,
	"confluentinc/cp-kafka": 9092, "bitnami/kafka": 9092, "apache/kafka": 9092,
	"pgvector/pgvector": 5432, "timescale/timescaledb": 5432, "timescale/timescaledb-ha": 5432,
	"redis/redis-stack": 6379, "redis/redis-stack-server": 6379,
	"elasticsearch": 9200, "opensearchproject/opensearch": 9200, "cassandra": 9042,
	"nats": 4222, "minio/minio": 9000, "getmeili/meilisearch": 7700, "qdrant/qdrant": 6333, "influxdb": 8086,
}

// addonPorts are the ports the managed addon of a kind listens on.
var addonPorts = map[string]int32{
	"postgres": 5432, "redis": 6379, "valkey": 6379, "mongodb": 27017, "mysql": 3306,
	"clickhouse": 8123, "redpanda": 9092, "rabbitmq": 5672,
}

func datastorePort(image string) int32 {
	repo, _ := imageParts(image)
	base := strings.TrimPrefix(baseImageName(repo), "elasticsearch/")
	if p, ok := datastorePorts[base]; ok {
		return p
	}
	kind, _ := classifyDatastore(image)
	return addonPorts[kind]
}

// findPorts fills in what is known about the port of each app service that
// publishes and exposes none: its image's well-known port, or the port other
// services call it on. It also records whether anything calls it.
func findPorts(names []string, services map[string]types.ServiceConfig, apps map[string]*appRef, proj *types.Project, opts Options) {
	for _, a := range apps {
		if a.slug != "" && a.port == 0 {
			if a.port = datastorePort(a.svc.Image); a.port != 0 {
				a.portFrom = "the port " + a.svc.Image + " listens on"
			}
		}
	}

	calledOn := func(a *appRef, caller string, port int32) {
		if a.slug == "" {
			return
		}
		if caller != a.svc.Name && !slices.Contains(a.callers, caller) {
			a.callers = append(a.callers, caller)
		}
		if a.port == 0 && port != 0 {
			a.port, a.portFrom = port, "the port other services call it on"
		}
	}
	for _, caller := range names {
		self := apps[caller]
		if self == nil {
			continue // a datastore: its config isn't imported
		}
		svc := services[caller]
		_, apps := withLinks(svc, &datastores{}, apps)
		aliases := slices.Sorted(maps.Keys(apps))
		texts := []string{strings.Join(append(append([]string{}, svc.Entrypoint...), svc.Command...), " ")}
		for _, k := range sortedKeys(svc.Environment) {
			if v := svc.Environment[k]; v != nil {
				texts = append(texts, *v)
				for _, name := range aliases {
					if !strings.EqualFold(*v, name) || apps[name] == self {
						continue
					}
					var port int32
					if pv := svc.Environment[hostSuffixRE.ReplaceAllString(k, "_PORT")]; pv != nil {
						port = parsePort(*pv)
					}
					calledOn(apps[name], caller, port)
				}
			}
		}
		for _, f := range convertFiles(svc, proj, opts, &Report{}) {
			texts = append(texts, f.Content)
		}
		for _, text := range texts {
			for _, name := range addressedNames(text, apps) {
				port := addressedPort(text, name)
				if apps[name] == self && port == 0 {
					continue
				}
				calledOn(apps[name], caller, port)
			}
		}
		for name, dep := range svc.DependsOn {
			if a := apps[name]; a != nil && a != self {
				a.oneShot = a.oneShot || dep.Condition == types.ServiceConditionCompletedSuccessfully
				a.neededBy = append(a.neededBy, caller)
			}
		}
		for _, l := range svc.Links {
			name, _, _ := strings.Cut(l, ":")
			if a := apps[name]; a != nil && a != self && !slices.Contains(a.neededBy, caller) {
				a.neededBy = append(a.neededBy, caller)
			}
		}
	}
	// PORT alone doesn't make a server: a worker often shares its app's env.
	for _, a := range apps {
		if v := a.svc.Environment["PORT"]; a.port == 0 && len(a.callers) > 0 && v != nil {
			if a.port = parsePort(*v); a.port != 0 {
				a.portFrom = "from env PORT"
			}
		}
	}
}

// addressedPort is the port text calls name on, 0 when it doesn't say.
func addressedPort(text, name string) int32 {
	at := `(?i)(?:^|[^A-Za-z0-9_.-])` + regexp.QuoteMeta(name)
	if m := regexp.MustCompile(at + `:(\d{1,5})\b`).FindStringSubmatch(text); m != nil {
		return parsePort(m[1])
	}
	if m := regexp.MustCompile(`(?i)\b(https?|wss?)://(?:[^/@\s]*@)?` + regexp.QuoteMeta(name) + `(?:[/?#\s"';]|$)`).FindStringSubmatch(text); m != nil {
		if s := strings.ToLower(m[1]); s == "https" || s == "wss" {
			return 443
		}
		return 80
	}
	return 0
}

func parsePort(s string) int32 {
	n, err := strconv.ParseUint(s, 10, 16)
	if err != nil {
		return 0
	}
	return int32(n)
}

func sortedKeys(m types.MappingWithEquals) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// portless reports a service that, as far as the compose file tells, listens
// on nothing: no port is known and nothing calls it.
func (a *appRef) portless() bool {
	return a.port == 0 && len(a.callers) == 0 && proxyHint(a.svc) == ""
}

// proxyHint names what in the service tells a reverse proxy to send it
// traffic, "" when nothing does.
func proxyHint(svc types.ServiceConfig) string {
	for k := range svc.Labels {
		if k = strings.ToLower(k); strings.HasPrefix(k, "traefik.http.") || strings.HasPrefix(k, "traefik.tcp.") || k == "caddy" || strings.HasPrefix(k, "caddy.") {
			return "its proxy labels"
		}
	}
	for _, k := range []string{"VIRTUAL_HOST", "VIRTUAL_PORT"} {
		if _, ok := svc.Environment[k]; ok {
			return "env " + k
		}
	}
	return ""
}

// builtBy returns the service whose build produces the image a runs, when
// that is another one: the same build, or the image name that build is given.
func builtBy(a *appRef, names []string, apps map[string]*appRef) *appRef {
	for _, name := range names {
		b := apps[name]
		if b == nil || b == a || b.slug == "" || b.svc.Build == nil || b.portless() {
			continue
		}
		if a.svc.Build == nil && a.svc.Image != "" && a.svc.Image == b.svc.Image {
			return b
		}
		if a.svc.Build != nil && sameBuild(a.svc.Build, b.svc.Build) {
			return b
		}
	}
	return nil
}

func sameBuild(a, b *types.BuildConfig) bool {
	key := func(c *types.BuildConfig) types.BuildConfig {
		out := *c
		if out.Context = strings.TrimSpace(c.Context); !strings.Contains(out.Context, "://") {
			out.Context = path.Clean(out.Context)
		}
		if out.Dockerfile = path.Clean(c.Dockerfile); out.Dockerfile == "." {
			out.Dockerfile = "Dockerfile"
		}
		if len(out.Args) == 0 {
			out.Args = nil
		}
		out.Tags, out.CacheFrom, out.CacheTo, out.Labels = nil, nil, nil, nil
		return out
	}
	return reflect.DeepEqual(key(a), key(b))
}

// flagOneShot reports a job compose runs once: kuso would start it again every
// time it ends.
func flagOneShot(svc types.ServiceConfig, a *appRef, rep *Report) {
	if a.oneShot || svc.Restart == "no" && len(svc.Ports) == 0 {
		rep.flag(svc.Name, "compose runs it once, but a kuso service is started again every time it ends — remove it from kuso.yaml and run it as a service's release command (`release:`, for migrations before each deploy), a cron, or `kuso run`")
	}
}
