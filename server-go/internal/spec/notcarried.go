package spec

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"
	"unicode"

	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
)

// A CR field is either in the file or in one of these lists; anything else
// that is set on the live CR is reported by File.NotCarried, so a field added
// to a CRD later is never dropped silently. "a.b" covers one key of a block,
// "a" the whole of it. Under each list's blank line are the fields kuso fills
// in by itself.
var (
	projectCarried = []string{
		"description", "baseDomain", "dependencyUpdates", "alwaysOn", "incidentMonitoring", "placement", "quota",
		"uptime", "requestLimits",
		"previews.skipDrafts", "previews.requireLabel", "previews.branchEnvs", "previews.reclaimAfterDays",
		"environments",

		"namespace", "github",
	}
	serviceCarried = []string{
		"displayName", "internal", "privateEgress", "platformApiEgress",
		"repo.url", "repo.defaultBranch", "repo.path", "runtime", "dockerfile", "watchPaths", "command",
		"fromService", "port", "domains", "envVars", "sharedEnvKeys", "subscribedAddons", "scale", "requestLimits",
		"sleep.enabled", "sleep.afterMinutes", "sleep.nonProduction", "sleep.serveStale", "sleep.wakeOn",
		"previews.disabled", "previews.seed", "dependencyUpdates",
		"healthcheck", "resources", "securityContext", "static.buildCmd", "static.outputDir", "buildpacks.builderImage",
		"buildArgs", "publicEnv", "image.repository", "image.tag", "image.pullSecret", "placement", "files",
		"volumes.name", "volumes.mountPath", "volumes.sizeGi", "volumes.backup",
		"release", "snapshotBeforeDeploy", "waitForCI", "strictBuildSecrets", "uptime", "verify",

		"project", "repo.provider", "github", "tcpLiveness", "image.pullPolicy", "image.digest", "image.digestRef",
	}
	addonCarried = []string{
		"kind", "version", "size", "ha", "storageSize", "database", "variant", "useInstanceAddon", "tls",
		"pooler.enabled", "pooler.externalBackend", "pooler.host", "pooler.port", "pooler.poolSize",
		"backup.schedule", "backup.retentionDays", "backup.exempt", "placement", "external",
		"publicTCP.enabled", "publicTCP.sourceRanges", "publicTCP.maxConnections", "webUI", "resources", "singleNode",

		"project", "podHardening", "appRole", "envScope", "projectNetworkPolicy", "restoreFrom",
		"publicTCP.port",
	}
	projectCronCarried = []string{
		"kind", "service", "url", "schedule", "command", "suspend", "pinImage", "image.repository", "image.tag",
		"displayName", "concurrencyPolicy", "activeDeadlineSeconds", "startingDeadlineSeconds",
		"onFailure",

		"project", "image.pullPolicy", "image.digest", "image.digestRef", "envFromSecrets", "envScope",
	}
	// A service cron takes its image, variables and network rules from its
	// service.
	serviceCronCarried = []string{
		"schedule", "command", "suspend", "pinImage", "concurrencyPolicy", "activeDeadlineSeconds", "startingDeadlineSeconds",

		"project", "kind", "service", "image", "env", "envFromSecrets", "envScope", "placement", "resources",
		"privateEgress", "platformApiEgress", "securityContext",
	}
)

// NotCarriedComment is NotCarried as YAML comments for the top of the file.
func (f *File) NotCarriedComment() string {
	if len(f.NotCarried) == 0 {
		return ""
	}
	// A name with a line break would end the comment and become YAML.
	lines := make([]string, len(f.NotCarried))
	for i, l := range f.NotCarried {
		lines[i] = strings.Map(func(r rune) rune {
			if !unicode.IsPrint(r) {
				return '?'
			}
			return r
		}, l)
	}
	return "# Set on the live project but not carried by this file. Applying the file leaves\n" +
		"# them alone; a project recreated from it needs them set again:\n" +
		"#   " + strings.Join(lines, "\n#   ") + "\n"
}

func (f *File) notCarried(resource string, spec any, carried []string, also ...string) {
	b, err := json.Marshal(spec)
	if err != nil {
		return
	}
	var m map[string]any
	if json.Unmarshal(b, &m) != nil {
		return
	}
	paths := append(unlistedPaths("", m, carried), also...)
	if len(paths) == 0 {
		return
	}
	slices.Sort(paths)
	f.NotCarried = append(f.NotCarried, resource+": "+strings.Join(slices.Compact(paths), ", "))
}

func (f *File) serviceNotCarried(name string, cr kube.KusoService) {
	var also []string
	for _, e := range cr.Spec.EnvVars {
		if _, ok := reverseAddonConnRef(cr.Spec.Project, e.ValueFrom); e.ValueFrom != nil && !ok || e.ValueFrom == nil && e.Value == "" {
			also = append(also, "env."+e.Name)
		}
	}
	if !cr.Spec.TCPLiveness && cr.Spec.Runtime != "worker" {
		also = append(also, "tcpLiveness off") // a new service gets it on
	}
	f.notCarried("service "+name, cr.Spec, serviceCarried, also...)
}

// environmentAccessNotCarried names each environment's own hosts and what
// stands in front of it, production included. Previews are made anew.
func (f *File) environmentAccessNotCarried(project string, envs []kube.KusoEnvironment, domains map[string][]kube.KusoDomain) {
	for i := range envs {
		e := &envs[i]
		if e.Spec.Project != project || kube.IsPreviewEnv(e) {
			continue
		}
		group, svc := cmp.Or(e.Labels[kube.LabelEnv], "production"), projects.EnvSourceService(project, e)
		var own []string
		hosts := slices.Clone(e.Spec.AdditionalHosts)
		for _, w := range e.Spec.WildcardDomains {
			hosts = append(hosts, w.Host)
		}
		for _, h := range hosts {
			inFile := group == "production" && slices.ContainsFunc(domains[svc], func(d kube.KusoDomain) bool { return strings.EqualFold(d.Host, h) })
			if !inFile {
				own = append(own, "domain "+h)
			}
		}
		if e.Spec.BasicAuthSecret != "" {
			own = append(own, "password")
		}
		if e.Spec.IPAllowList != nil {
			own = append(own, "ipAllowList")
		}
		if e.Spec.Maintenance != nil {
			own = append(own, "maintenance")
		}
		if len(own) > 0 {
			slices.Sort(own)
			f.NotCarried = append(f.NotCarried, "environment "+group+", service "+svc+": "+strings.Join(own, ", "))
		}
	}
}

// environmentsNotCarried names the settings environments keep as their own.
func (f *File) environmentsNotCarried(live map[string]*envView) {
	for name, v := range live {
		for svc, e := range v.services {
			o := e.Spec.Overrides
			if o == nil {
				continue
			}
			own := slices.Clone(o.Fields)
			for _, n := range o.VarsUnset {
				own = append(own, "varsUnset."+n)
			}
			for n := range o.BuildArgs {
				own = append(own, "buildArgs."+n)
			}
			if len(own) == 0 {
				continue
			}
			slices.Sort(own)
			f.NotCarried = append(f.NotCarried, "environment "+name+", service "+svc+": "+strings.Join(own, ", "))
		}
	}
}

func (f *File) cronNotCarried(resource string, spec kube.KusoCronSpec, carried []string) {
	// 3 is the CRD default for both.
	if spec.SuccessfulJobsHistoryLimit == 3 {
		spec.SuccessfulJobsHistoryLimit = 0
	}
	if spec.FailedJobsHistoryLimit == 3 {
		spec.FailedJobsHistoryLimit = 0
	}
	f.notCarried(resource, spec, carried)
}

// unlistedPaths returns the non-empty fields of m that listed doesn't name.
func unlistedPaths(prefix string, m map[string]any, listed []string) []string {
	var out []string
	for k, v := range m {
		path := prefix + k
		if emptyJSON(v) || slices.Contains(listed, path) {
			continue
		}
		partly := slices.ContainsFunc(listed, func(l string) bool { return strings.HasPrefix(l, path+".") })
		var children []map[string]any
		switch t := v.(type) {
		case map[string]any:
			children = []map[string]any{t}
		case []any:
			for _, e := range t {
				if c, ok := e.(map[string]any); ok {
					children = append(children, c)
				}
			}
		}
		if !partly || len(children) == 0 {
			out = append(out, path)
			continue
		}
		for _, c := range children {
			out = append(out, unlistedPaths(path+".", c, listed)...)
		}
	}
	return out
}

func emptyJSON(v any) bool {
	switch t := v.(type) {
	case nil:
		return true
	case bool:
		return !t
	case string:
		return t == ""
	case float64:
		return t == 0
	case []any:
		return len(t) == 0
	case map[string]any:
		for _, e := range t {
			if !emptyJSON(e) {
				return false
			}
		}
		return true
	}
	return false
}
