package compose

import (
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/compose-spec/compose-go/v2/types"
	"gopkg.in/yaml.v3"
)

// Doc is the kuso.yaml document the converter emits. It is a local
// mirror of server-go's internal spec.File (which can't be imported
// across modules); the field set and yaml tags match so the marshaled
// output round-trips through spec.Parse on apply.
type Doc struct {
	APIVersion string    `yaml:"apiVersion"`
	Project    string    `yaml:"project"`
	Services   []Service `yaml:"services,omitempty"`
	Addons     []Addon   `yaml:"addons,omitempty"`
}

// Service mirrors spec.ServiceSpec (the subset the converter produces).
type Service struct {
	Name    string `yaml:"name"`
	Runtime string `yaml:"runtime,omitempty"`
	Repo    string `yaml:"repo,omitempty"`
	Path    string `yaml:"path,omitempty"`
	// Dockerfile is relative to Path; empty means "Dockerfile".
	Dockerfile string `yaml:"dockerfile,omitempty"`
	Port       int32  `yaml:"port,omitempty"`
	Internal   bool   `yaml:"internal,omitempty"`
	// FromService is the service whose image a runtime=worker service runs.
	FromService string            `yaml:"fromService,omitempty"`
	Command     []string          `yaml:"command,omitempty"`
	Domains     []Domain          `yaml:"domains,omitempty"`
	Env         map[string]string `yaml:"env,omitempty"`
	Scale       *Scale            `yaml:"scale,omitempty"`
	Volumes     []Volume          `yaml:"volumes,omitempty"`
	Image       *Image            `yaml:"image,omitempty"`
	BuildArgs   map[string]string `yaml:"buildArgs,omitempty"`
	Files       []File            `yaml:"files,omitempty"`
	// SecurityContext mirrors spec.SecuritySpec; the server allowlists
	// the capabilities it accepts.
	SecurityContext *SecurityContext `yaml:"securityContext,omitempty"`
}

type SecurityContext struct {
	Capabilities *Capabilities `yaml:"capabilities,omitempty"`
}

type Capabilities struct {
	Add []string `yaml:"add,omitempty"`
}

type Domain struct {
	Host string `yaml:"host"`
	TLS  bool   `yaml:"tls,omitempty"`
}

type Scale struct {
	Min int `yaml:"min,omitempty"`
	Max int `yaml:"max,omitempty"`
}

type Volume struct {
	Name      string `yaml:"name"`
	MountPath string `yaml:"mountPath"`
	SizeGi    int    `yaml:"sizeGi,omitempty"`
}

type Image struct {
	Repository string `yaml:"repository,omitempty"`
	Tag        string `yaml:"tag,omitempty"`
}

// Addon mirrors spec.AddonSpec (the subset the converter produces).
type Addon struct {
	Name        string `yaml:"name"`
	Kind        string `yaml:"kind"`
	Version     string `yaml:"version,omitempty"`
	StorageSize string `yaml:"storageSize,omitempty"`
}

// defaultVolumeSizeGi is the PVC size assigned to a named volume when
// compose gives no size hint (compose has no size concept).
const defaultVolumeSizeGi = 5

// addonRef is what env rewriting needs to know about a classified
// addon: its kuso slug, kind (picks the conn-secret key table), compose
// service name (what app values point at) and the credentials its
// compose env declared (role → literal).
type addonRef struct {
	slug        string
	kind        string
	composeName string
	// aliases are the other names compose resolves it by.
	aliases []string
	creds   map[string]string
	// admin are the root credentials the image also declares. The addon has
	// one user, so an app that logs in as root gets that one.
	admin map[string]string
	// databases are the database names the app services use on it, and db the
	// one the addon's own database stands in for ("" when none can).
	databases []string
	db        string
}

// named reports whether host is this datastore under any of its names.
func (a addonRef) named(host string) bool {
	return strings.EqualFold(host, a.composeName) || slices.ContainsFunc(a.aliases, func(n string) bool { return strings.EqualFold(host, n) })
}

// Convert turns a parsed compose project into a kuso.yaml Doc and a
// Report. projectName is the kuso project slug to use (caller-supplied,
// e.g. the compose file's directory name). The conversion never fails:
// anything that can't be mapped is recorded in the Report as a flag or
// skip rather than dropped or errored.
func Convert(proj *types.Project, projectName string) (*Doc, *Report) {
	return ConvertWith(proj, projectName, Options{})
}

// ConvertWith is Convert with access to the files next to the compose file.
func ConvertWith(proj *types.Project, projectName string, opts Options) (*Doc, *Report) {
	rep := &Report{}
	doc := &Doc{APIVersion: "kuso/v1", Project: projectSlug(projectName)}

	if len(proj.Jobs) > 0 {
		rep.skip("", "jobs not imported — add them as kuso crons or runs")
	}

	// Deterministic order: compose stores services in a map.
	names := make([]string, 0, len(proj.Services))
	for name := range proj.Services {
		names = append(names, name)
	}
	sort.Strings(names)

	// Parse resolved defaults but kept $$ and unresolved ${VAR}; unescape
	// and flag those before anything classifies on the values.
	services := make(map[string]types.ServiceConfig, len(names))
	for _, name := range names {
		services[name] = resolveService(proj.Services[name], rep)
	}

	// First pass: classify each compose service as addon or app, and
	// record the addon set so depends_on rewriting can reference it.
	slugFor := dedupeSlugs(names, doc.Project)
	for _, name := range names {
		if strings.HasPrefix(slugify(name, maxServiceSlug), doc.Project+"-") {
			rep.service(name, "imported as `%s`: a kuso service name can't start with the project's name", slugFor[name])
		}
	}
	if serviceSlugLimit(doc.Project) < minServiceSlug {
		rep.flag("", "project name `%s` leaves too little room for service names (%d characters together) — pass a shorter --project", doc.Project, maxReleaseName-len("-production")-1)
	}
	aliases := aliasesOf(names, services)
	addonByCompose := map[string]addonRef{} // compose service name → addon slug+kind
	for _, name := range names {
		svc := services[name]
		if kind, _ := addonKind(svc); kind != "" {
			addonByCompose[name] = addonRef{slug: slugFor[name], kind: kind, composeName: name, aliases: aliases[name],
				creds: datastoreCreds(kind, svc.Environment), admin: adminCreds(kind, svc.Environment)}
		}
	}

	apps := map[string]*appRef{}
	for _, name := range names {
		if _, isAddon := addonByCompose[name]; isAddon {
			continue
		}
		a := &appRef{slug: slugFor[name], svc: services[name]}
		if a.port, _ = convertPorts(services[name], a.slug, &Report{}); a.port == 0 {
			if a.port = exposedPort(services[name]); a.port != 0 {
				a.portFrom = "from expose"
			}
		}
		apps[name] = a
		for _, alias := range aliases[name] {
			apps[alias] = a
		}
	}
	disabled := make([]string, 0, len(proj.DisabledServices))
	for name := range proj.DisabledServices {
		disabled = append(disabled, name)
	}
	sort.Strings(disabled)
	for _, name := range disabled {
		rep.flag(name, "NOT imported: compose starts it only with --profile %s. A job that runs now and then fits a kuso cron or `kuso run`; to import it as a service, remove `profiles:` and convert again", strings.Join(proj.DisabledServices[name].Profiles, " or --profile "))
		apps[name] = &appRef{}
	}
	findPorts(names, services, apps, proj, opts)
	findDatabases(names, services, addonByCompose)
	addons := indexDatastores(addonByCompose)

	for _, name := range names {
		svc := services[name]
		slug := slugFor[name]
		if kind, version := addonKind(svc); kind != "" {
			doc.Addons = append(doc.Addons, convertAddon(svc, slug, kind, version, rep))
			continue
		}
		doc.Services = append(doc.Services, convertService(svc, slug, names, addons, apps, proj, opts, rep))
	}
	flagSharedVolumes(proj, names, addonByCompose, rep)

	return doc, rep
}

// flagSharedVolumes reports named volumes mounted by more than one app
// service. kuso volumes are per-environment PVCs, so each service gets
// its own empty copy — files one writes are never seen by the other.
func flagSharedVolumes(proj *types.Project, names []string, addons map[string]addonRef, rep *Report) {
	users := map[string][]string{}
	var order []string
	for _, name := range names {
		if _, isAddon := addons[name]; isAddon {
			continue
		}
		seen := map[string]bool{}
		for _, v := range proj.Services[name].Volumes {
			if v.Type != "volume" || v.Source == "" || seen[v.Source] {
				continue
			}
			seen[v.Source] = true
			if len(users[v.Source]) == 0 {
				order = append(order, v.Source)
			}
			users[v.Source] = append(users[v.Source], name)
		}
	}
	for _, vol := range order {
		if len(users[vol]) > 1 {
			rep.flag("", "named volume %q is shared by %s, but kuso volumes are per-service — each gets its own EMPTY volume and they will NOT see each other's files; move shared files to object storage (s3 addon) or merge the services", vol, strings.Join(users[vol], ", "))
		}
	}
}

// addonKind classifies a compose service as a managed addon. A service
// that builds its own image stays a service even when its image name is
// a datastore: the managed addon would run the stock image and silently
// drop the custom build.
func addonKind(svc types.ServiceConfig) (kind, version string) {
	if svc.Build != nil {
		return "", ""
	}
	return classifyDatastore(svc.Image)
}

// datastoreVariants are datastore images that add something the stock
// managed addon doesn't ship.
var datastoreVariants = map[string]string{
	"postgis/postgis": "the postgis extension",
}

// Marshal renders the Doc as kuso.yaml bytes.
func (d *Doc) Marshal() ([]byte, error) {
	return yaml.Marshal(d)
}

func convertAddon(svc types.ServiceConfig, slug, kind, version string, rep *Report) Addon {
	a := Addon{Name: slug, Kind: kind, Version: version}
	// The managed addon provisions FRESH, EMPTY storage — nothing from
	// the compose side is attached or copied. Flag every trace of
	// existing state (data volumes, credentials, init-script mounts) so
	// the user knows a manual migration stands between them and cutover.
	if len(svc.Secrets)+len(svc.Configs) > 0 {
		rep.flag(svc.Name, "configs and secrets of a datastore are NOT imported — the managed addon has its own configuration and credentials")
	}
	for _, v := range svc.Volumes {
		switch {
		case v.Type == "volume" && v.Source != "":
			rep.flag(svc.Name, "data volume %q is NOT attached or copied — the managed addon starts with fresh, empty storage; migrate existing data by hand (dump & restore) before switching traffic", v.Source)
		case v.Type == "bind":
			rep.flag(svc.Name, "bind mount %q→%q is NOT imported — init scripts / seed data mounted there do not run against the managed addon", v.Source, v.Target)
		}
	}
	if len(svc.Environment) > 0 {
		rep.flag(svc.Name, "datastore environment (%d vars — users, passwords, database names) is NOT carried over — kuso mints its own credentials in the addon's conn-secret", len(svc.Environment))
	}
	if len(svc.EnvFiles) > 0 {
		rep.flag(svc.Name, "datastore env_file(s) NOT read — any users/passwords/db names in them are NOT carried over; kuso mints its own credentials in the addon's conn-secret")
	}
	if len(svc.Command) > 0 || len(svc.Entrypoint) > 0 {
		rep.flag(svc.Name, "command/entrypoint %q NOT imported — the managed addon runs the stock %s server with kuso's settings; flags such as passwords, persistence or connection limits are dropped", strings.Join(append(append([]string{}, svc.Entrypoint...), svc.Command...), " "), kind)
	}
	repo, _ := imageParts(svc.Image)
	if what, ok := datastoreVariants[baseImageName(repo)]; ok {
		rep.flag(svc.Name, "image %q includes %s, but the managed %s addon runs the stock image — anything relying on it (e.g. CREATE EXTENSION postgis) will fail", svc.Image, what, kind)
	}
	if len(svc.Ports) > 0 {
		ports := make([]string, 0, len(svc.Ports))
		for _, p := range svc.Ports {
			ports = append(ports, portString(p))
		}
		rep.skip(svc.Name, "ports %s not imported — project services reach the addon through its conn vars; for outside access use `kuso project addon public-tcp enable`", strings.Join(ports, ", "))
	}
	if n, ok := composeReplicas(svc); ok && n != 1 {
		rep.skip(svc.Name, "replicas=%d not imported — the managed addon runs one instance; set `ha` on the addon for a replicated setup", n)
	}
	verNote := version
	if verNote == "" {
		verNote = "(chart default)"
	}
	rep.addon(svc.Name, "→ addon `%s` (kind=%s, version=%s); project services get its conn vars automatically. The addon starts EMPTY — no data is migrated from the compose deployment", slug, kind, verNote)
	noteUnmapped(svc, rep)
	return a
}

func convertService(svc types.ServiceConfig, slug string, names []string, addons *datastores, apps map[string]*appRef, proj *types.Project, opts Options, rep *Report) Service {
	out := Service{Name: slug}
	addons, apps = withLinks(svc, addons, apps)
	app := apps[svc.Name]
	var sibling *appRef
	if app.portless() {
		sibling = builtBy(app, names, apps)
	}

	// Runtime: build context → dockerfile; else pre-built image → image.
	switch {
	case sibling != nil:
		out.Runtime, out.FromService = "worker", sibling.slug
		rep.service(svc.Name, "nothing publishes, exposes or calls a port of it, and `%s` builds the same image → runtime=worker running that image (fromService=%s, no port, no domain)", sibling.svc.Name, sibling.slug)
	case svc.Build != nil:
		out.Runtime = "dockerfile"
		rep.service(svc.Name, "build context %q → runtime=dockerfile; set `repo:` to the service's git URL before deploying", svc.Build.Context)
		if kind, _ := classifyDatastore(svc.Image); kind != "" {
			rep.flag(svc.Name, "image %q is a %s datastore but the service has its own build — kept as a service (NOT a managed %s addon) so the custom build isn't lost; it gets no conn-secret or backups", svc.Image, kind, kind)
		}
		rep.flag(svc.Name, "no repo set — kuso builds from a git repo; fill in `repo:` for service `%s`", slug)
		if p := repoSubPath(svc.Build.Context); p != "" {
			out.Path = p
			rep.service(svc.Name, "build context %q → path: %q (assumes the compose file sits at the repo root — adjust if not)", svc.Build.Context, p)
		}
		switch df := path.Clean(svc.Build.Dockerfile); {
		case svc.Build.DockerfileInline != "":
			rep.flag(svc.Name, "build.dockerfile_inline NOT imported — kuso builds a Dockerfile from the repo; save it there as `Dockerfile`")
		case df == "." || df == "Dockerfile":
		case dockerfileRE.MatchString(df) && !strings.Contains(df, ".."):
			out.Dockerfile = df
			rep.service(svc.Name, "build.dockerfile %q → dockerfile: %q", svc.Build.Dockerfile, df)
		default:
			rep.flag(svc.Name, "build.dockerfile=%q NOT imported — kuso takes a path below the build context, of letters, digits and . _ / -; move it in the repo and set `dockerfile:`", svc.Build.Dockerfile)
		}
		if svc.Build.Target != "" {
			rep.flag(svc.Name, "build.target=%q has no kuso field — kuso builds the Dockerfile's final stage", svc.Build.Target)
		}
		out.BuildArgs = convertBuildArgs(svc, rep)
	case svc.Image != "":
		repo, tag := imageParts(svc.Image)
		digest := imageDigest(svc.Image)
		if tag == "" {
			tag = "latest"
		}
		out.Runtime = "image"
		out.Image = &Image{Repository: repo, Tag: tag}
		if app.portless() {
			out.Runtime = "worker"
			rep.service(svc.Name, "image %q, and nothing publishes, exposes or calls a port of it → runtime=worker (%s:%s, no port, no domain)", svc.Image, repo, tag)
		} else {
			rep.service(svc.Name, "image %q → runtime=image (%s:%s)", svc.Image, repo, tag)
		}
		// kuso image services are repository:tag only (the env chart
		// renders exactly that), so a digest pin can't be preserved.
		// Flag it loudly — the reproducible artifact just became a
		// mutable tag — rather than silently defaulting.
		if digest != "" {
			rep.flag(svc.Name, "digest pin %s dropped — kuso image services take repository:tag only, so the deploy tracks the MUTABLE %s:%s; push or pick an immutable tag if you need reproducibility", digest, repo, tag)
		}
		// A datastore image kuso doesn't have a managed addon for yet:
		// it deploys fine as a raw image service, but the user loses the
		// managed-addon goodies (conn-secret, backups). Flag so they
		// know it wasn't turned into an addon on purpose.
		if reserved := maybeReservedDatastore(svc.Image); reserved != "" {
			rep.flag(svc.Name, "%q looks like a %s datastore, but kuso has no managed %s addon yet — kept as a plain image service (no conn-secret / backups)", svc.Image, reserved, reserved)
		}
		if l, ok := datastoreLookalikes[baseImageName(repo)]; ok {
			rep.flag(svc.Name, "%q is a %s build with %s, which the managed %s addon doesn't ship — kept as a plain image service (no conn-secret / backups)", svc.Image, l.kind, l.what, l.kind)
		}
		applyImageCapabilities(svc, &out, rep)
		if b := builtBy(app, names, apps); b != nil {
			rep.flag(svc.Name, "image %q is the one `%s` builds, and kuso does not push builds under that name — push it to a registry yourself, or give this service the same `repo:` and runtime as `%s`", svc.Image, b.svc.Name, b.slug)
		}
	default:
		out.Runtime = "dockerfile"
		rep.flag(svc.Name, "no image and no build — set `repo:` + runtime for service `%s`", slug)
	}

	// Ports: first published port → service port + a domain entry.
	out.Port, out.Domains = convertPorts(svc, slug, rep)
	if out.Port == 0 {
		convertInternal(&out, app, rep)
	}

	// Environment + env_file → env map, with depends_on-driven addon
	// rewrite where a value names a datastore service.
	out.Env = convertEnv(svc, addons, apps, rep)

	// Volumes: named → KusoVolume; anonymous → flagged. Single-file binds,
	// configs and secrets → files.
	out.Volumes = convertVolumes(svc, rep)
	out.Files = convertFiles(svc, proj, opts, rep)

	// scale / deploy.replicas → scale.
	if n, ok := composeReplicas(svc); ok {
		if n > 1 && len(out.Volumes) > 0 {
			rep.flag(svc.Name, "replicas=%d NOT imported — only one pod can use volume `%s`, so the service runs one replica; move the files to object storage (s3 addon) to scale it", n, out.Volumes[0].Name)
		} else if n > 0 {
			out.Scale = &Scale{Min: n, Max: n}
			rep.service(svc.Name, "replicas=%d → scale.min/max=%d", n, n)
		} else {
			rep.flag(svc.Name, "replicas=0 means compose never starts this service, but kuso will run it — remove it from the import or stop it in kuso after deploy")
		}
	}

	// kuso's `command` renders as the k8s container command, which
	// replaces the image ENTRYPOINT — there is no args (CMD) field. So
	// compose entrypoint+command maps faithfully as one argv, and an
	// entrypoint alone matches compose (it also resets the image CMD).
	// A command alone, though, would replace the entrypoint instead of
	// the CMD; that breaks wrapper-entrypoint images, so flag it.
	switch {
	case len(svc.Entrypoint) > 0:
		out.Command = append(append([]string{}, svc.Entrypoint...), svc.Command...)
		rep.service(svc.Name, "entrypoint + command → command %q", strings.Join(out.Command, " "))
	case len(svc.Command) > 0:
		out.Command = []string(svc.Command)
		rep.flag(svc.Name, "command %q will REPLACE the image ENTRYPOINT on kuso (kuso has no CMD/args override) — images with a wrapper entrypoint (minio, traefik, nginx/postgres docker-entrypoint.sh) will fail to start; prepend the image's entrypoint to `command:` or set `entrypoint:` in compose", strings.Join(svc.Command, " "))
	}

	flagCommandAddresses(svc, out.Command, addons, apps, rep)
	flagFileAddresses(svc, out.Files, addons, apps, rep)
	flagOneShot(svc, app, rep)

	noteUnmapped(svc, rep)
	return out
}

// composeReplicas returns the replica count from `scale:` or
// `deploy.replicas:`, and whether either was set.
func composeReplicas(svc types.ServiceConfig) (int, bool) {
	switch {
	case svc.Scale != nil:
		return *svc.Scale, true
	case svc.Deploy != nil && svc.Deploy.Replicas != nil:
		return *svc.Deploy.Replicas, true
	}
	return 0, false
}

func convertPorts(svc types.ServiceConfig, slug string, rep *Report) (int32, []Domain) {
	if len(svc.Ports) == 0 {
		return 0, nil
	}
	// kuso exposes one HTTP port, so UDP ports can't be carried at all.
	var tcp []types.ServicePortConfig
	for _, p := range svc.Ports {
		if strings.EqualFold(p.Protocol, "udp") {
			rep.flag(svc.Name, "UDP port %s/udp NOT imported — kuso exposes HTTP(S) only; UDP traffic will not reach this service", portString(p))
			continue
		}
		tcp = append(tcp, p)
	}
	if len(tcp) == 0 {
		return 0, nil
	}
	first := tcp[0]
	port := int32(first.Target)
	domains := []Domain{}
	if first.Published != "" || first.Target != 0 {
		rep.service(svc.Name, "ports %q → port=%d + public domain (auto `%s.<project>.<kuso-domain>`)", portString(first), port, slug)
	}
	if first.HostIP != "" {
		rep.flag(svc.Name, "port %s was bound to host IP %s only in compose, but kuso publishes the service on a PUBLIC domain — the local-only restriction is dropped; put auth in front or remove the domain", portString(first), first.HostIP)
	}
	if len(tcp) > 1 {
		extra := make([]string, 0, len(tcp)-1)
		for _, p := range tcp[1:] {
			extra = append(extra, portString(p))
		}
		rep.skip(svc.Name, "extra ports %s not imported — kuso exposes one port per service", strings.Join(extra, ", "))
	}
	return port, domains
}

// exposedPort is the first port the service exposes, 0 when there is none.
func exposedPort(svc types.ServiceConfig) int32 {
	for _, e := range svc.Expose {
		if p := parsePort(strings.TrimSuffix(e, "/tcp")); p > 0 {
			return p
		}
	}
	return 0
}

// convertInternal handles a service that publishes no port: compose keeps it
// off the host, so kuso must not give it a public domain. kuso restarts a
// service that doesn't answer on its port, so one whose port isn't known is
// flagged, never reported as fine.
func convertInternal(out *Service, a *appRef, rep *Report) {
	svc := a.svc
	if out.Runtime == "worker" {
		if len(a.neededBy) > 0 {
			rep.flag(svc.Name, "%s depends on it, and nothing in the compose file says on which port, so it became a worker that nothing can call. If it does listen, set `port:` and `internal: true`, and its runtime to `image` (or `dockerfile` with a `repo:`)", strings.Join(a.neededBy, ", "))
		}
		return
	}
	out.Internal, out.Port = true, a.port
	if a.port != 0 {
		rep.service(svc.Name, "no published ports → internal service `%s` (no public domain), port=%d, %s", out.Name, a.port, a.portFrom)
		return
	}
	rep.service(svc.Name, "no published ports → internal service `%s` (no public domain)", out.Name)
	const probe = "kuso assumes 8080 and keeps restarting a service that doesn't answer on its port"
	switch {
	case len(a.callers) > 0:
		rep.flag(svc.Name, "%s calls it, but the compose file doesn't say on which port it listens — set `port:`; %s", strings.Join(a.callers, ", "), probe)
	case proxyHint(svc) != "":
		rep.flag(svc.Name, "%s send it traffic from a proxy that kuso replaces — set `port:` to the port it listens on, and remove `internal: true` to give it a domain; %s", proxyHint(svc), probe)
	default:
		rep.flag(svc.Name, "nothing says it listens on a port, and a kuso worker can't build its own image; %s. If it serves a port, set `port:`. If it is a background process, set `runtime: worker` with `fromService:` (a service built from the same Dockerfile) or `image:` (an image you push to a registry)", probe)
	}
}

func portString(p types.ServicePortConfig) string {
	if p.Published != "" {
		return p.Published + ":" + strconv.FormatUint(uint64(p.Target), 10)
	}
	return strconv.FormatUint(uint64(p.Target), 10)
}

func convertEnv(svc types.ServiceConfig, addons *datastores, apps map[string]*appRef, rep *Report) map[string]string {
	noteEnvFiles(svc, rep)
	if len(svc.Environment) == 0 {
		return nil
	}
	env := map[string]string{}
	groups := addonGroups(svc.Environment, addons)
	keys := make([]string, 0, len(svc.Environment))
	for k := range svc.Environment {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		vp := svc.Environment[k]
		if k == "PORT" { // the server refuses it: it sets PORT to the service's port
			switch port := apps[svc.Name].port; {
			case vp != nil && port == 0 && parsePort(*vp) != 0:
				rep.flag(svc.Name, "env PORT=%s NOT imported — kuso sets PORT itself; if the service answers on %s, set `port: %s`", *vp, *vp, *vp)
			case vp != nil && port != 0 && parsePort(*vp) != port:
				rep.flag(svc.Name, "env PORT=%s NOT imported — kuso sets PORT to the service's port, %d", *vp, port)
			default:
				rep.service(svc.Name, "env PORT is the service's port, which kuso sets by itself")
			}
			continue
		}
		if why := envNameRefused(k); why != "" {
			rep.flag(svc.Name, "env %s NOT imported — %s; put it in a config file under `files:` or in the image", k, why)
			continue
		}
		if vp == nil {
			// `- KEY` passes the value through from the compose host's
			// shell; the import can't see it.
			rep.flag(svc.Name, "env %s has no value in compose (host-env pass-through) — NOT imported; set the real value in kuso", k)
			rep.unresolvedVar(svc.Name, "env "+k+" (no value)")
			continue
		}
		val := *vp
		if val == "" {
			rep.flag(svc.Name, "env %s is empty in compose — NOT imported, because kuso has no empty variables; the app sees it as unset, or as the image's own default", k)
			continue
		}
		var ch envChoice
		_, prefix := nameRole(k)
		if a, ok := groups[prefix]; ok {
			ch, ok = chooseGrouped(k, val, a)
			if !ok {
				ch = chooseAddonEnv(k, val, addons)
			}
		} else {
			ch = chooseAddonEnv(k, val, addons)
		}
		switch {
		case ch.ref != "" && ch.flag:
			env[k] = ch.ref
			rep.flag(svc.Name, "env %s references addon `%s` → %s (key %s): %s", k, ch.addon.slug, ch.ref, ch.key, ch.why)
		case ch.ref != "":
			env[k] = ch.ref
			rep.service(svc.Name, "env %s references addon `%s` → %s (key %s: %s)", k, ch.addon.slug, ch.ref, ch.key, ch.why)
		case ch.flag:
			env[k] = val
			rep.flag(svc.Name, "env %s looks like it points at addon `%s`: %s", k, ch.addon.slug, ch.why)
		default:
			env[k] = val
			for _, name := range addressedNames(val, addons.names) {
				rep.flag(svc.Name, "env %s names datastore `%s`, which doesn't resolve in kuso — kept as is; point it at the right `${{ %s.<KEY> }}` by hand", k, name, addons.names[name].slug)
			}
		}
	}
	rewriteAppRefs(svc, keys, env, apps, rep)
	return env
}

// noteEnvFiles flags env_file entries as BLOCKING: the parser never
// reads env-file contents (see Parse), so the converted services would
// deploy without whatever configuration or credentials those files
// carry. The CLI refuses --apply while Report.UnresolvedEnvFiles is
// non-empty unless the user explicitly overrides.
func noteEnvFiles(svc types.ServiceConfig, rep *Report) {
	if len(svc.EnvFiles) == 0 {
		return
	}
	names := make([]string, 0, len(svc.EnvFiles))
	for _, e := range svc.EnvFiles {
		names = append(names, e.Path)
		rep.unresolvedEnvFile(e.Path)
	}
	rep.flag(svc.Name, "env_file %s NOT read — its values are missing from the import; copy them into kuso env vars before deploying", strings.Join(names, ", "))
}

// convertBuildArgs maps compose build.args onto kuso's buildArgs.
// Args with no value (host-env pass-through) can't be resolved — the
// import mustn't depend on the importer's shell — so they're flagged
// for the user to fill in by hand.
func convertBuildArgs(svc types.ServiceConfig, rep *Report) map[string]string {
	if svc.Build == nil || len(svc.Build.Args) == 0 {
		return nil
	}
	out := map[string]string{}
	for k, v := range svc.Build.Args {
		if v == nil {
			rep.flag(svc.Name, "build arg %s has no value in compose (host-env pass-through) — set it under `buildArgs:` by hand", k)
			continue
		}
		if !envNameRE.MatchString(k) {
			rep.flag(svc.Name, "build arg %s NOT imported — kuso takes names of letters, digits and _ that don't start with a digit", k)
			continue
		}
		out[k] = *v
	}
	if len(out) == 0 {
		return nil
	}
	rep.service(svc.Name, "build.args → buildArgs (%d value(s))", len(out))
	return out
}

func convertVolumes(svc types.ServiceConfig, rep *Report) []Volume {
	var out []Volume
	taken := map[string]bool{}
	for _, v := range svc.Volumes {
		switch v.Type {
		case "volume":
			if v.Source == "" {
				rep.skip(svc.Name, "anonymous volume at %q not imported — name it in compose to get a kuso volume", v.Target)
				continue
			}
			name := uniqueSlug(slugify(v.Source, maxVolumeSlug), taken, maxVolumeSlug)
			out = append(out, Volume{Name: name, MountPath: v.Target, SizeGi: defaultVolumeSizeGi})
			rep.service(svc.Name, "volume %q → kuso volume `%s` at %s (%dGi default)", v.Source, name, v.Target, defaultVolumeSizeGi)
			// kuso volumes have no read-only mode — mounting :ro in
			// compose and rw in kuso silently inverts a safety guardrail.
			// kuso can't honor it, so flag the drop loudly rather than
			// mount read-write behind the user's back.
			if v.ReadOnly {
				rep.flag(svc.Name, "volume %q was mounted READ-ONLY (:ro) in compose, but kuso volumes are always read-write — the read-only guardrail is DROPPED; the mount at %s will be writable", v.Source, v.Target)
			}
		case "bind": // convertFiles
		case "tmpfs":
			rep.skip(svc.Name, "tmpfs mount at %q not imported", v.Target)
		default:
			rep.skip(svc.Name, "volume at %q (type=%s) not imported", v.Target, v.Type)
		}
	}
	return out
}

// noteUnmapped flags compose keys that kuso has no field for, so the
// user knows exactly what they must handle by hand.
func noteUnmapped(svc types.ServiceConfig, rep *Report) {
	if svc.HealthCheck != nil {
		rep.skip(svc.Name, "healthcheck not imported — kuso auto-detects readiness/liveness by runtime")
	}
	if svc.Restart != "" {
		rep.skip(svc.Name, "restart=%q not imported — kuso always restarts crashed pods", svc.Restart)
	}
	// Only flag networks the user explicitly set. compose normalizes a
	// lone implicit `default` network onto every service, which the
	// user never wrote — flagging it would be pure noise.
	if explicitNetworks(svc.Networks) {
		rep.skip(svc.Name, "networks not imported — kuso services reach each other via ${{ svc.URL }}")
	}
	if svc.Privileged {
		rep.skip(svc.Name, "privileged not imported — not supported on kuso")
	}
	if len(svc.CapAdd) > 0 {
		rep.skip(svc.Name, "cap_add %s not imported", strings.Join(svc.CapAdd, ", "))
	}
	if svc.WorkingDir != "" {
		rep.skip(svc.Name, "working_dir=%q not imported — set WORKDIR in the Dockerfile", svc.WorkingDir)
	}
	if svc.User != "" {
		rep.skip(svc.Name, "user=%q not imported — set USER in the Dockerfile", svc.User)
	}
	if len(svc.DependsOn) > 0 {
		rep.skip(svc.Name, "depends_on not imported — kuso has no start ordering (incl. condition: service_healthy); services must retry their dependencies")
	}

	if len(svc.Labels) > 0 {
		rep.skip(svc.Name, "labels not imported")
	}
	if svc.Deploy != nil && (svc.Deploy.Resources.Limits != nil || svc.Deploy.Resources.Reservations != nil) {
		rep.skip(svc.Name, "deploy.resources not imported — set the pod size in kuso after import")
	}
	if svc.MemLimit > 0 || svc.CPUS > 0 {
		rep.skip(svc.Name, "mem_limit/cpus not imported — set the pod size in kuso after import")
	}
	if len(svc.ExtraHosts) > 0 {
		rep.skip(svc.Name, "extra_hosts not imported")
	}
	if len(svc.Sysctls) > 0 {
		rep.skip(svc.Name, "sysctls not imported")
	}
	if len(svc.Ulimits) > 0 {
		rep.skip(svc.Name, "ulimits not imported")
	}
	if svc.Logging != nil {
		rep.skip(svc.Name, "logging not imported — kuso captures stdout/stderr")
	}
	if svc.StopGracePeriod != nil {
		rep.skip(svc.Name, "stop_grace_period not imported")
	}
	if svc.StopSignal != "" {
		rep.skip(svc.Name, "stop_signal=%q not imported — kuso stops containers with SIGTERM", svc.StopSignal)
	}
	if svc.Hostname != "" {
		rep.skip(svc.Name, "hostname=%q not imported — peers reach the service by its kuso name via ${{ svc.HOST }}", svc.Hostname)
	}
	if svc.ShmSize > 0 {
		rep.skip(svc.Name, "shm_size not imported — kuso pods get the default /dev/shm (64Mi)")
	}
	if len(svc.VolumesFrom) > 0 {
		rep.flag(svc.Name, "volumes_from %s NOT imported — kuso volumes are per-service, so this service will not see the other service's files", strings.Join(svc.VolumesFrom, ", "))
	}

	// platform is the most dangerous silent drop: importing an arm64
	// image onto an amd64 cluster (or vice versa) crashloops the pod with
	// "exec format error" AND a clean-looking report. Flag it loudly (not
	// a quiet skip) so the mismatch surfaces before deploy.
	if svc.Platform != "" {
		rep.flag(svc.Name, "platform=%q NOT imported — kuso schedules on the cluster's node architecture; a cross-arch image (e.g. arm64 on an amd64 cluster) will crashloop with \"exec format error\". Push a multi-arch image or one matching the cluster", svc.Platform)
	}

	// cap_drop is a hardening step (dropping caps); silently ignoring it
	// keeps the container MORE privileged than the author intended.
	if len(svc.CapDrop) > 0 {
		rep.flag(svc.Name, "cap_drop %s NOT imported — kuso already drops all capabilities by default, but verify no dropped cap is one you re-added; the hardening intent is not carried over", strings.Join(svc.CapDrop, ", "))
	}
	// security_opt (seccomp/apparmor/no-new-privileges) is a security
	// posture the import can't preserve — flag rather than skip.
	if len(svc.SecurityOpt) > 0 {
		rep.flag(svc.Name, "security_opt %s NOT imported — seccomp/apparmor/no-new-privileges profiles are not carried over", strings.Join(svc.SecurityOpt, ", "))
	}
	// read_only root filesystem is another dropped safety guardrail.
	if svc.ReadOnly {
		rep.flag(svc.Name, "read_only root filesystem NOT imported — the container filesystem will be WRITABLE on kuso; the guardrail is dropped")
	}
	if len(svc.Devices) > 0 {
		rep.skip(svc.Name, "devices (%d) not imported — host device passthrough is not supported on kuso", len(svc.Devices))
	}
	if len(svc.Tmpfs) > 0 {
		rep.skip(svc.Name, "tmpfs %s not imported", strings.Join(svc.Tmpfs, ", "))
	}
	if svc.NetworkMode != "" {
		rep.skip(svc.Name, "network_mode=%q not imported — kuso services share the cluster network; reach peers via ${{ svc.URL }}", svc.NetworkMode)
	}
	if svc.Pid != "" {
		rep.skip(svc.Name, "pid=%q not imported — shared PID namespaces are not supported on kuso", svc.Pid)
	}
	if len(svc.DNS) > 0 {
		rep.skip(svc.Name, "dns %s not imported — kuso uses the cluster DNS", strings.Join(svc.DNS, ", "))
	}
	if svc.Init != nil && *svc.Init {
		rep.skip(svc.Name, "init not imported — kuso does not inject an init process; ensure your entrypoint reaps zombies if needed")
	}
	if len(svc.Expose) > 0 {
		rep.skip(svc.Name, "expose %s not imported as extra ports — kuso has one service port (the first expose port when nothing is published); cluster peers reach any port via ${{ svc.URL }}", strings.Join(svc.Expose, ", "))
	}
	if svc.ContainerName != "" {
		rep.skip(svc.Name, "container_name=%q not imported — kuso names pods from the service", svc.ContainerName)
	}
	if svc.Provider != nil {
		rep.skip(svc.Name, "provider %q not imported — kuso does not run compose provider plugins; use an addon or an external service", svc.Provider.Type)
	}
	if len(svc.Models) > 0 {
		rep.skip(svc.Name, "models not imported — kuso does not run AI models for you; set the model endpoint as an env var")
	}
	if len(svc.PreStart) > 0 {
		rep.skip(svc.Name, "pre_start hook(s) not imported — use a release hook, or fold the logic into the entrypoint")
	}
	if svc.UseAPISocket {
		rep.skip(svc.Name, "use_api_socket not imported — there is no Docker socket on kuso")
	}
	if len(svc.PostStart) > 0 {
		rep.skip(svc.Name, "post_start hook(s) not imported — kuso has no lifecycle post-start hook; fold the logic into the entrypoint or a run")
	}
	if len(svc.PreStop) > 0 {
		rep.skip(svc.Name, "pre_stop hook(s) not imported — kuso has no lifecycle pre-stop hook; handle graceful shutdown via SIGTERM in the app")
	}
}

// explicitNetworks reports whether the user attached this service to a
// network beyond compose's implicit `default`. A map containing only
// "default" (or nothing) means the user wrote no `networks:` key.
func explicitNetworks(nets map[string]*types.ServiceNetworkConfig) bool {
	for name := range nets {
		if name != "default" {
			return true
		}
	}
	return false
}
