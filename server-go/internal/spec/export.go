package spec

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
	"kuso/server/internal/secrets"
)

// Export reconstructs a kuso.yaml File from the live CRs of a project.
// The result, re-planned against the same cluster, is a no-op — it is
// the faithful declarative form of current state.
//
// Export lists KusoProject / KusoService / KusoAddon / KusoCron CRs
// exactly the way PlanFor does (project-scoped via .spec.project, CR
// names short-name'd against the project prefix) and maps each CR back
// into the spec.File shape. It sets APIVersion to "kuso/v1" but never
// sets Prune — pruning is a destructive opt-in the human makes, not
// something an export should bake in.
//
// namespace is the HOME namespace, where KusoProject CRs live. A project
// with its own execution namespace (spec.namespace) keeps its service,
// addon and cron CRs there, so everything below lists from that one.
func Export(ctx context.Context, k *kube.Client, namespace, project string) (*File, error) {
	f := &File{APIVersion: "kuso/v1", Project: project}

	projectCRs, err := k.ListKusoProjects(ctx, namespace)
	if err != nil {
		return nil, fmt.Errorf("list projects: %w", err)
	}
	for _, p := range projectCRs {
		if p.Name == project {
			f.exportProject(p.Spec)
			f.notCarried("project", p.Spec, projectCarried)
			namespace = projectExecNamespace(&p, namespace)
			break
		}
	}

	// Services.
	liveSvcs, err := k.ListProjectServices(ctx, namespace, project)
	if err != nil {
		return nil, fmt.Errorf("list services: %w", err)
	}
	// Secrets service to recover which env keys were kuso-generated, so
	// Export re-emits `{generate: KIND}` rather than dropping them (their
	// values live only in the per-service Secret, never on the CR).
	secSvc := secrets.New(k, namespace)
	svcRefs := serviceRefValues(project, newEnvDiffer(ctx, k, namespace, project, liveSvcs).svcRefs, liveSvcs)
	liveCrons, err := k.ListProjectCrons(ctx, namespace, project)
	if err != nil {
		return nil, fmt.Errorf("list crons: %w", err)
	}
	for _, ls := range liveSvcs {
		if ls.Spec.Project != project || envScoped(ls.Labels) {
			continue
		}
		svc := exportService(project, ls)
		svc.Crons = exportServiceCrons(project, svc.Name, liveCrons)
		shortName := svc.Name
		for key, v := range svc.Env {
			if ref := svcRefs[v.Value]; ref != "" {
				svc.Env[key] = EnvValue{Value: ref}
			}
		}
		if gk, gerr := secSvc.GeneratedKinds(ctx, project, shortName); gerr == nil {
			for key, kind := range gk {
				if svc.Env == nil {
					svc.Env = map[string]EnvValue{}
				}
				svc.Env[key] = EnvValue{Generate: kind}
			}
		}
		// Every other key in the managed Secret (the unified env write's
		// default storage) exports as {secret: true}: named so it isn't
		// silently lost, never with its value. A key the CR also carries
		// is skipped — the inline CR value shadows the Secret's.
		if k.Clientset != nil {
			if keys, kerr := secSvc.ListKeys(ctx, project, shortName, ""); kerr == nil {
				for _, key := range keys {
					if _, onCR := svc.Env[key]; onCR {
						continue
					}
					if svc.Env == nil {
						svc.Env = map[string]EnvValue{}
					}
					svc.Env[key] = EnvValue{Secret: true}
				}
			}
		}
		f.Services = append(f.Services, svc)
		f.serviceNotCarried(svc.Name, ls)
	}
	sort.Slice(f.Services, func(i, j int) bool { return f.Services[i].Name < f.Services[j].Name })

	// Addons.
	liveAddons, err := k.ListProjectAddons(ctx, namespace, project)
	if err != nil {
		return nil, fmt.Errorf("list addons: %w", err)
	}
	for _, la := range liveAddons {
		if la.Spec.Project != project || envScoped(la.Labels) {
			continue
		}
		f.Addons = append(f.Addons, exportAddon(project, la))
		f.notCarried("addon "+shortName(project, la.Name), la.Spec, addonCarried)
	}
	sort.Slice(f.Addons, func(i, j int) bool { return f.Addons[i].Name < f.Addons[j].Name })

	liveEnvs, err := liveEnvironments(ctx, k, namespace, project)
	if err != nil {
		return nil, err
	}
	f.Environments = exportEnvironments(project, liveEnvs, liveAddons)
	f.environmentsNotCarried(liveEnvs)
	envs, err := k.ListProjectEnvironments(ctx, namespace, project)
	if err != nil {
		return nil, fmt.Errorf("list environments: %w", err)
	}
	domains := map[string][]kube.KusoDomain{}
	for _, ls := range liveSvcs {
		domains[shortName(project, ls.Name)] = ls.Spec.Domains
	}
	f.environmentAccessNotCarried(project, envs, domains)

	// Crons.
	for _, lc := range liveCrons {
		if lc.Spec.Project != project || !projectCron(lc) {
			continue
		}
		f.Crons = append(f.Crons, exportCron(project, lc))
		f.cronNotCarried("cron "+shortName(project, lc.Name), lc.Spec, projectCronCarried)
	}
	for _, lc := range liveCrons {
		if lc.Spec.Project == project && isServiceCron(&lc) && !envScoped(lc.Labels) {
			f.cronNotCarried("cron "+serviceCronKey(shortName(project, lc.Spec.Service), serviceCronShort(&lc)), lc.Spec, serviceCronCarried)
		}
	}
	sort.Strings(f.NotCarried)
	sort.Slice(f.Crons, func(i, j int) bool { return f.Crons[i].Name < f.Crons[j].Name })

	return f, nil
}

// ExecNamespace returns the namespace holding project's service, addon
// and cron CRs: the KusoProject's spec.namespace when set, else homeNS
// (where the KusoProject itself lives). PlanFor and Export take this,
// not the home namespace, or a custom-namespace project looks empty.
func ExecNamespace(ctx context.Context, k *kube.Client, homeNS, project string) string {
	p, err := k.GetKusoProject(ctx, homeNS, project)
	if err != nil {
		return homeNS
	}
	return projectExecNamespace(p, homeNS)
}

func projectExecNamespace(p *kube.KusoProject, homeNS string) string {
	if p != nil && p.Spec.Namespace != "" {
		return p.Spec.Namespace
	}
	return homeNS
}

// exportService maps a live KusoService CR back into a ServiceSpec.
func exportService(project string, cr kube.KusoService) ServiceSpec {
	s := ServiceSpec{
		Name:              shortName(project, cr.Name),
		Runtime:           cr.Spec.Runtime,
		Port:              cr.Spec.Port,
		Internal:          cr.Spec.Internal,
		PrivateEgress:     cr.Spec.PrivateEgress,
		PlatformAPIEgress: cr.Spec.PlatformAPIEgress,
		WaitForCI:         cr.Spec.WaitForCI,
		Command:           cr.Spec.Command,
	}
	if cr.Spec.Repo != nil {
		s.Repo = cr.Spec.Repo.URL
		s.Branch = cr.Spec.Repo.DefaultBranch
		s.Path = cr.Spec.Repo.Path
	}
	s.WatchPaths = cr.Spec.WatchPaths
	for _, d := range cr.Spec.Domains {
		s.Domains = append(s.Domains, DomainSpec(d))
	}
	if cr.Spec.Scale != nil {
		s.Scale = &ScaleSpec{
			Min:       intPtrAlways(cr.Spec.Scale.MinValue()),
			Max:       cr.Spec.Scale.Max,
			TargetCPU: cr.Spec.Scale.TargetCPU,

			ScaleUpStabilizationSeconds:   cr.Spec.Scale.ScaleUpStabilizationSeconds,
			ScaleUpPods:                   cr.Spec.Scale.ScaleUpPods,
			ScaleUpPercent:                cr.Spec.Scale.ScaleUpPercent,
			ScaleDownStabilizationSeconds: cr.Spec.Scale.ScaleDownStabilizationSeconds,
		}
	}
	if cr.Spec.Uptime != nil {
		s.Uptime = &UptimeSpec{Disabled: cr.Spec.Uptime.Disabled, Path: cr.Spec.Uptime.Path}
	}
	if v := cr.Spec.Verify; v != nil {
		s.Verify = &VerifySpec{Window: v.Window, Guard: v.Guard}
		for _, c := range v.Checks {
			s.Verify.Checks = append(s.Verify.Checks, VerifyCheckSpec(c))
		}
	}
	s.RequestLimits = requestLimitsSpec(cr.Spec.RequestLimits)
	if cr.Spec.Sleep != nil {
		s.Sleep = &SleepSpec{
			Enabled:       cr.Spec.Sleep.Enabled,
			AfterMinutes:  cr.Spec.Sleep.AfterMinutes,
			NonProduction: cr.Spec.Sleep.NonProduction,
		}
		if cr.Spec.Sleep.ServeStale {
			s.Sleep.ServeStale = new(true)
		}
		if w := cr.Spec.Sleep.WakeOn; w != nil && len(w.ExcludePaths) > 0 {
			s.Sleep.WakeOn = &WakeOnSpec{ExcludePaths: w.ExcludePaths}
		}
	}
	if cr.Spec.Placement != nil {
		s.Placement = exportPlacement(cr.Spec.Placement)
	}
	for _, v := range cr.Spec.Volumes {
		s.Volumes = append(s.Volumes, VolumeSpec{
			Name:      v.Name,
			MountPath: v.MountPath,
			SizeGi:    v.SizeGi,
			Backup:    exportVolumeBackup(v.Backup),
		})
	}
	if cr.Spec.Static != nil {
		s.Static = &StaticSpec{
			BuildCmd:  cr.Spec.Static.BuildCmd,
			OutputDir: cr.Spec.Static.OutputDir,
		}
	}
	if cr.Spec.Buildpacks != nil {
		s.Buildpacks = &BuildpacksSpec{Builder: cr.Spec.Buildpacks.BuilderImage}
	}
	if cr.Spec.Image != nil {
		s.Image = &ImageSpec{Repository: cr.Spec.Image.Repository, Tag: cr.Spec.Image.Tag, PullSecret: cr.Spec.Image.PullSecret}
	}
	if cr.Spec.Release != nil && len(cr.Spec.Release.Command) > 0 {
		s.Release = &ReleaseSpec{
			Command:        cr.Spec.Release.Command,
			TimeoutSeconds: cr.Spec.Release.TimeoutSeconds,
			Rehearse:       cr.Spec.Release.Rehearse,
		}
	}
	if len(cr.Spec.BuildArgs) > 0 {
		s.BuildArgs = cr.Spec.BuildArgs
	}
	if len(cr.Spec.PublicEnv) > 0 {
		s.PublicEnv = cr.Spec.PublicEnv
	}
	// Exported because apply now resets an omitted block: an export ->
	// apply round-trip must not strip a service's capabilities.
	if sc := cr.Spec.SecurityContext; sc != nil {
		s.SecurityContext = &SecuritySpec{AllowPrivilegeEscalation: sc.AllowPrivilegeEscalation, HostUsers: sc.HostUsers}
		if sc.Capabilities != nil {
			s.SecurityContext.Capabilities = &CapabilitiesSpec{Add: sc.Capabilities.Add}
		}
	}
	s.FromService = cr.Spec.FromService
	s.Files = exportFiles(cr.Spec.Files)
	if cr.Spec.Healthcheck != nil {
		hc := HealthcheckSpec(*cr.Spec.Healthcheck)
		s.Healthcheck = &hc
	}
	if cr.Spec.SnapshotBeforeDeploy {
		on := true
		s.SnapshotBeforeDeploy = &on
	}
	if cr.Spec.SubscribedAddons != nil {
		list := append([]string{}, cr.Spec.SubscribedAddons...)
		s.Addons = &list
	}
	if cr.Spec.SharedEnvKeys != nil {
		list := append([]string{}, cr.Spec.SharedEnvKeys...)
		s.SharedEnvKeys = &list
	}
	s.DisplayName = cr.Spec.DisplayName
	s.Dockerfile = cr.Spec.Dockerfile
	s.Resources = exportResources(cr.Spec.Resources)
	s.StrictBuildSecrets = new(cr.Spec.StrictBuildSecrets)
	s.Previews = exportServicePreviews(cr.Spec.Previews)
	s.DependencyUpdates = exportDependencyUpdates(cr.Spec.DependencyUpdates)
	s.Env = exportEnv(project, cr.Spec.EnvVars)
	return s
}

// serviceRefValues maps the addresses a ${{ svc.URL }}, ${{ svc.HOST }},
// ${{ svc.PUBLIC_URL }} or ${{ svc.PUBLIC_HOST }} ref is stored as back to
// the ref. A public address two services share names neither.
func serviceRefValues(project string, refs map[string]projects.ServiceRef, svcs []kube.KusoService) map[string]string {
	out := map[string]string{}
	for _, s := range svcs {
		if s.Spec.Project != project || envScoped(s.Labels) {
			continue
		}
		for _, key := range []string{"HOST", "URL", "PUBLIC_HOST", "PUBLIC_URL"} {
			v := projects.ExpandServiceKey(refs[s.Name], key)
			if v == "" {
				continue
			}
			if _, shared := out[v]; shared {
				out[v] = ""
				continue
			}
			out[v] = "${{ " + shortName(project, s.Name) + "." + key + " }}"
		}
	}
	return out
}

// exportEnv maps a service's env vars back into the flat
// map[string]string the YAML uses. Plain `value` entries are copied
// verbatim. `valueFrom.secretKeyRef` entries are reversed to the
// `${{ <addon>.<KEY> }}` form ONLY when the secret name matches an
// addon-conn pattern (`<project>-<addon>-conn` or the pending-mode
// `<addon>-conn`); any other secret ref (a hand-managed Secret) is
// omitted because there is no faithful YAML form for it. So is an empty
// literal, which kuso can't store; File.NotCarried names both.
func exportEnv(project string, envVars []kube.KusoEnvVar) map[string]EnvValue {
	out := map[string]EnvValue{}
	for _, e := range envVars {
		if e.Name == "" || e.ValueFrom == nil && e.Value == "" {
			continue
		}
		if e.ValueFrom != nil {
			if ref, ok := reverseAddonConnRef(project, e.ValueFrom); ok {
				out[e.Name] = EnvValue{Value: ref}
			}
			// Non-addon secret ref → no faithful YAML form; omit.
			// (Generated secrets live in the per-service Secret, not on
			// the CR's EnvVars, so they don't appear here — exporting
			// them as `{generate: …}` would need a marker we don't keep.)
			continue
		}
		out[e.Name] = EnvValue{Value: e.Value}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// reverseAddonConnRef turns a valueFrom.secretKeyRef map into a
// `${{ <addon>.<KEY> }}` ref string when the secret is an addon conn
// secret for this project. The conn secret is named "<addonCR>-conn"
// where the addon CR name is "<project>-<addon>" (see
// addons.ConnSecretName). The pending-mode rewrite path also emits a
// bare "<addon>-conn" for short refs, so both shapes are accepted.
func reverseAddonConnRef(project string, valueFrom map[string]any) (string, bool) {
	skrRaw, ok := valueFrom["secretKeyRef"]
	if !ok {
		return "", false
	}
	skr, ok := skrRaw.(map[string]any)
	if !ok {
		return "", false
	}
	name, _ := skr["name"].(string)
	key, _ := skr["key"].(string)
	if name == "" || key == "" {
		return "", false
	}
	connBase := strings.TrimSuffix(name, "-conn")
	if connBase == name {
		return "", false // not a "-conn" secret
	}
	// Strip the project prefix when present (FQN conn secret); a bare
	// "<addon>-conn" from the pending path leaves connBase as-is.
	addon := shortName(project, connBase)
	if addon == "" {
		return "", false
	}
	return "${{ " + addon + "." + key + " }}", true
}

// exportAddon maps a live KusoAddon CR back into an AddonSpec.
func exportAddon(project string, cr kube.KusoAddon) AddonSpec {
	a := AddonSpec{
		Name:             shortName(project, cr.Name),
		Kind:             cr.Spec.Kind,
		Version:          cr.Spec.Version,
		Size:             cr.Spec.Size,
		HA:               cr.Spec.HA,
		StorageSize:      cr.Spec.StorageSize,
		Database:         cr.Spec.Database,
		Variant:          cr.Spec.Variant,
		UseInstanceAddon: cr.Spec.UseInstanceAddon,
		TLS:              cr.Spec.TLS,
	}
	if p := cr.Spec.Pooler; p != nil {
		a.Pooler = &AddonPoolerSpec{Enabled: p.Enabled, Host: p.Host, Port: p.Port, PoolSize: p.PoolSize}
		if p.ExternalBackend {
			a.Pooler.ExternalBackend = new(true)
		}
	}
	if cr.Spec.Backup != nil {
		retention := cr.Spec.Backup.RetentionDays
		a.Backup = &AddonBackupSpec{
			Schedule:      cr.Spec.Backup.Schedule,
			RetentionDays: &retention,
		}
		if cr.Spec.Backup.Exempt {
			a.Backup.Exempt = new(true)
		}
	}
	if p := cr.Spec.PublicTCP; p != nil && p.Enabled {
		a.PublicTCP = &AddonPublicTCPSpec{Enabled: true, SourceRanges: p.SourceRanges, MaxConnections: p.MaxConnections}
	}
	if cr.Spec.WebUI != nil && cr.Spec.WebUI.Enabled {
		a.WebUI = new(true)
	}
	a.Resources = exportResources(cr.Spec.Resources)
	if cr.Spec.SingleNode {
		a.SingleNode = new(true)
	}
	if cr.Spec.Placement != nil {
		a.Placement = exportPlacement(cr.Spec.Placement)
	}
	if cr.Spec.External != nil {
		a.External = &AddonExternalSpec{SecretName: cr.Spec.External.SecretName, SecretKeys: cr.Spec.External.SecretKeys}
	}
	return a
}

// exportCron maps a live KusoCron CR back into a CronSpec.
func exportCron(project string, cr kube.KusoCron) CronSpec {
	c := CronSpec{
		Name:     shortName(project, cr.Name),
		Kind:     cr.Spec.Kind,
		Schedule: cr.Spec.Schedule,
		Service:  cr.Spec.Service,
		URL:      cr.Spec.URL,
		Command:  cr.Spec.Command,
		Suspend:  cr.Spec.Suspend,
		PinImage: cr.Spec.PinImage,

		DisplayName:             cr.Spec.DisplayName,
		ConcurrencyPolicy:       cr.Spec.ConcurrencyPolicy,
		ActiveDeadlineSeconds:   cr.Spec.ActiveDeadlineSeconds,
		StartingDeadlineSeconds: cr.Spec.StartingDeadlineSeconds,
	}
	if o := cr.Spec.OnFailure; o != nil && o.WebhookURL != "" {
		c.OnFailure = &CronOnFailureSpec{WebhookURL: o.WebhookURL}
		if o.SecretRef != nil {
			c.OnFailure.SecretRef = new(SecretKeySpec(*o.SecretRef))
		}
	}
	if c.Kind == "" {
		// Empty Kind defaults to "service" on the CR; spec.Parse
		// requires an explicit kind, so normalise it here.
		c.Kind = "service"
	}
	if cr.Spec.Image != nil {
		c.Image = joinImage(cr.Spec.Image.Repository, cr.Spec.Image.Tag)
	}
	return c
}

// joinImage rebuilds the flat "repo:tag" image string from a KusoImage.
// A "latest" tag is elided to keep the YAML clean (splitImage defaults
// a missing tag to "latest" on the way back in).
func joinImage(repo, tag string) string {
	if repo == "" {
		return ""
	}
	if tag == "" || tag == "latest" {
		return repo
	}
	return repo + ":" + tag
}

// exportPlacement maps a KusoPlacement CR block back into a
// PlacementSpec, copying the labels map so the export is decoupled
// from the CR's backing storage.
func exportPlacement(p *kube.KusoPlacement) *PlacementSpec {
	out := &PlacementSpec{}
	if len(p.Labels) > 0 {
		out.Labels = map[string]string{}
		for k, v := range p.Labels {
			out.Labels[k] = v
		}
	}
	if len(p.Nodes) > 0 {
		out.Nodes = append([]string(nil), p.Nodes...)
	}
	return out
}

func exportVolumeBackup(b *kube.KusoVolumeBackup) *VolumeBackupSpec {
	if b == nil {
		return nil
	}
	return &VolumeBackupSpec{Enabled: b.Enabled, Schedule: b.Schedule, RetentionDays: b.RetentionDays, StopDuring: b.StopDuring}
}
