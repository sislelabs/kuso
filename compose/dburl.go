package compose

import (
	"maps"
	"net/url"
	"slices"
	"sort"
	"strings"

	"github.com/compose-spec/compose-go/v2/types"
)

// addonSchemes are the URL schemes the addon's connection URL has, or that
// every client reads the same way. Another one (jdbc:postgresql,
// postgresql+asyncpg, rediss) names a driver the addon's URL would lose.
var addonSchemes = map[string][]string{
	"postgres":   {"postgres", "postgresql"},
	"redis":      {"redis"},
	"valkey":     {"redis"},
	"mongodb":    {"mongodb"},
	"mysql":      {"mysql"},
	"clickhouse": {"http", "clickhouse"},
	"rabbitmq":   {"amqp"},
}

// neutralOptions are URL options the addon's own URL already settles, or that
// spell out a default.
var neutralOptions = map[string][]string{
	"sslmode": nil, "ssl": nil, "authSource": {"admin"}, "schema": {"public"},
}

type dbURL struct {
	scheme, port, database string
	options                url.Values
}

func parseDBURL(v string) dbURL {
	scheme, rest, _ := strings.Cut(v, "://")
	u := dbURL{scheme: strings.ToLower(scheme)}
	rest, _, _ = strings.Cut(rest, "#")
	rest, query, _ := strings.Cut(rest, "?")
	u.options, _ = url.ParseQuery(query)
	host, db, _ := strings.Cut(rest, "/")
	if i := strings.LastIndex(host, ":"); i > strings.LastIndex(host, "@") {
		u.port = host[i+1:]
	}
	if d, err := url.PathUnescape(db); err == nil {
		db = d
	}
	u.database = db
	return u
}

// indexed reports a kind whose "database" is a numbered keyspace of one
// server (Redis) or a virtual host (RabbitMQ), where the addon's URL always
// means the first.
func indexed(kind string) bool {
	return kind == "redis" || kind == "valkey" || kind == "rabbitmq"
}

// urlMismatch lists what the app's URL says that the addon's would not.
func urlMismatch(a addonRef, v string) []string {
	u := parseDBURL(v)
	var out []string
	if !slices.Contains(addonSchemes[a.kind], u.scheme) {
		out = append(out, "its scheme is "+u.scheme+"://, which the addon's URL doesn't have")
	} else if p := addonPorts[a.kind]; u.port != "" && parsePort(u.port) != p && !(a.kind == "clickhouse" && u.scheme == "clickhouse" && u.port == "9000") {
		out = append(out, "it uses port "+u.port+", and the addon listens on "+itoa(int(p)))
	}
	if why := databaseMismatch(a, u.database); why != "" {
		out = append(out, why)
	}
	var lost []string
	for k, vs := range u.options {
		allowed, neutral := neutralOptions[k]
		if neutral && (allowed == nil || slices.Equal(allowed, vs)) {
			continue
		}
		lost = append(lost, k)
	}
	if len(lost) > 0 {
		sort.Strings(lost)
		out = append(out, "the addon's URL doesn't carry its options ("+strings.Join(lost, ", ")+")")
	}
	return out
}

// databaseMismatch says why the addon's one database can't stand in for name.
func databaseMismatch(a addonRef, name string) string {
	switch {
	case indexed(a.kind):
		if name == "" || name == "0" && a.kind != "rabbitmq" || name == "/" {
			return ""
		}
		if a.kind == "rabbitmq" {
			return "it uses the virtual host " + name + ", and the addon has only the default one"
		}
		return "it uses database index " + name + ", and the addon's URL means index 0, so it would share keys with everything else there"
	case name == "" || name == a.db || len(a.databases) == 0:
		return ""
	}
	return "it uses the database " + name + ", the services here use several on this server (" + strings.Join(a.databases, ", ") + "), and an addon has one: add an addon for each database and point each service at its own"
}

// findDatabases records which databases the app services use on each
// datastore. One name maps onto the addon's own database whatever it was
// called; of several, only the one the datastore was created with does.
func findDatabases(names []string, services map[string]types.ServiceConfig, addons map[string]addonRef) {
	used := map[string]map[string]bool{}
	base := indexDatastores(addons)
	for _, name := range names {
		if _, isAddon := addons[name]; isAddon {
			continue
		}
		svc := services[name]
		d, _ := withLinks(svc, base, nil)
		use := func(i int, db string) {
			composeName := d.ordered[i].composeName
			if used[composeName] == nil {
				used[composeName] = map[string]bool{}
			}
			used[composeName][db] = true
		}
		about := map[string][]int{} // variable prefix → the datastores it is about
		for k, vp := range svc.Environment {
			if vp == nil || *vp == "" {
				continue
			}
			role, prefix := nameRole(k)
			if role == roleHost || role == roleURL || role == roleHostPort {
				for _, i := range d.addressed(*vp) {
					if !slices.Contains(about[prefix], i) {
						about[prefix] = append(about[prefix], i)
					}
				}
			}
			for _, h := range urlHosts(*vp) {
				for _, i := range d.byHost[strings.ToLower(h)] {
					if db := parseDBURL(*vp).database; db != "" {
						use(i, db)
					}
				}
			}
		}
		for k, vp := range svc.Environment {
			if vp == nil || *vp == "" {
				continue
			}
			if role, prefix := nameRole(k); role == roleDB {
				for _, i := range about[prefix] {
					use(i, *vp)
				}
			}
		}
	}
	for composeName, a := range addons {
		if indexed(a.kind) {
			continue
		}
		a.databases = slices.Sorted(maps.Keys(used[composeName]))
		switch declared := a.creds[roleDB]; {
		case len(a.databases) == 1:
			a.db = a.databases[0]
		case used[composeName][declared]:
			a.db = declared
		}
		addons[composeName] = a
	}
}

// addonGroups maps the prefix of a service's variables to the addon they are
// about: DB_HOST=db makes DB_USER, DB_PASSWORD and DB_NAME that addon's too.
func addonGroups(env types.MappingWithEquals, d *datastores) map[string]addonRef {
	out := map[string]addonRef{}
	for _, k := range sortedKeys(env) {
		if env[k] == nil {
			continue
		}
		role, prefix := nameRole(k)
		if role != roleHost && role != roleURL && role != roleHostPort {
			continue
		}
		if _, taken := out[prefix]; taken {
			continue
		}
		if at := d.addressed(*env[k]); len(at) > 0 {
			out[prefix] = d.ordered[at[0]]
		}
	}
	return out
}

// chooseGrouped handles a variable whose siblings point at addon a. The addon
// has one user, password and database, so those are the ones to use whatever
// compose had; a literal left behind would fail to log in.
func chooseGrouped(name, val string, a addonRef) (envChoice, bool) {
	role, _ := nameRole(name)
	keys := addonKeyTable[a.kind]
	keep := func(why string) (envChoice, bool) {
		return envChoice{addon: a, flag: true, why: why + " — literal kept; change it by hand"}, true
	}
	ref := func(key, why string, flag bool) (envChoice, bool) {
		return envChoice{addon: a, key: key, ref: "${{ " + a.slug + "." + key + " }}", why: why, flag: flag}, true
	}
	key := keys.forRole(role)
	switch role {
	case roleUser:
		if key == "" {
			if val == "default" && indexed(a.kind) {
				return envChoice{}, false
			}
			return keep("addon kind " + a.kind + " has no user key")
		}
	case rolePassword:
		if key == "" {
			return keep("addon kind " + a.kind + " has no password key")
		}
	case roleDB:
		if indexed(a.kind) {
			return envChoice{}, false // REDIS_DB picks an index, which works as it is
		}
		if key == "" {
			return keep("addon kind " + a.kind + " has no database key")
		}
		if why := databaseMismatch(a, val); why != "" {
			return keep(why)
		}
		return ref(key, "the addon's database", false)
	case rolePort:
		want := addonPorts[a.kind]
		if a.kind == "clickhouse" || parsePort(val) == want {
			return envChoice{}, false
		}
		if key == "" {
			return keep("the addon listens on port " + itoa(int(want)))
		}
		return ref(key, "the addon listens on "+itoa(int(want))+", not "+val, false)
	default:
		return envChoice{}, false
	}
	if known := a.creds[role]; known != "" && known != val {
		if a.admin[role] == val {
			return ref(key, "the app logs in as the server's administrator; the addon has one user, which owns only its own database", true)
		}
		return ref(key, "compose used another login than the datastore's own; the addon has one user", true)
	}
	return ref(key, "the addon's "+role, false)
}

// adminCreds are the root login a MySQL image declares next to its app user.
func adminCreds(kind string, env map[string]*string) map[string]string {
	if kind != "mysql" {
		return nil
	}
	out := map[string]string{roleUser: "root"}
	for _, k := range []string{"MYSQL_ROOT_PASSWORD", "MARIADB_ROOT_PASSWORD"} {
		if v := env[k]; v != nil && *v != "" {
			out[rolePassword] = *v
		}
	}
	return out
}
