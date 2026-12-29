package spec

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/api/resource"

	"kuso/server/internal/addons"
	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
	"kuso/server/internal/redact"
	"kuso/server/internal/registrycreds"
	"kuso/server/internal/secrets"
)

// diffServiceSpec compares the declarative patch apply would send for
// desired (servicePatchReq) against the live CR, projecting each field
// the way projects.PatchService writes it. It returns the MINIMAL
// request — every field whose projected value already matches live is
// dropped, so apply neither churns unchanged fields nor turns an absent
// block into `{}` — plus the per-field diffs for the plan.
//
// CR-only sub-fields the YAML can't express (volume storageClass /
// accessMode, static builder/runtime images, buildpacks lifecycle image)
// are carried over from live into the request, so re-applying doesn't
// silently reset them.
func diffServiceSpec(live *kube.KusoService, desired ServiceSpec) (projects.PatchServiceRequest, []FieldChange) {
	req := servicePatchReq(desired)
	ls := live.Spec
	// branch: without repo: targets the repo the service already tracks.
	// servicePatchReq can't build that request (an empty URL clears the
	// repo), so a branch-only change was dropped and re-apply said
	// "unchanged".
	if req.Repo == nil && desired.Branch != "" && ls.Repo != nil && ls.Repo.URL != "" {
		path := desired.Path
		if path == "" {
			path = ls.Repo.Path
		}
		if path == "" {
			path = "."
		}
		req.Repo = &projects.PatchRepoRequest{URL: ls.Repo.URL, Branch: desired.Branch, Path: path}
	}
	var out []FieldChange
	add := func(field, from, to string, destructive bool) {
		out = append(out, FieldChange{Field: field, From: from, To: to, Destructive: destructive})
	}

	if req.Repo != nil {
		var liveRepo kube.KusoRepoRef
		if ls.Repo != nil {
			liveRepo = *ls.Repo
		}
		livePath := liveRepo.Path
		if livePath == "" {
			livePath = "."
		}
		// API reads redact credentials, so an exported file carries the
		// redacted URL; PatchService keeps the stored one in that case.
		sameURL := req.Repo.URL == liveRepo.URL ||
			(!kube.RepoURLHasCredentials(req.Repo.URL) && kube.RepoURLEchoesRedacted(liveRepo.URL, req.Repo.URL))
		n := len(out)
		if !sameURL {
			add("repo", orNone(kube.StripRepoURLCredentials(liveRepo.URL)), kube.StripRepoURLCredentials(req.Repo.URL), false)
		}
		if req.Repo.Branch != liveRepo.DefaultBranch {
			add("branch", orNone(liveRepo.DefaultBranch), orNone(req.Repo.Branch), false)
		}
		if req.Repo.Path != livePath {
			add("path", livePath, req.Repo.Path, false)
		}
		if len(out) == n {
			req.Repo = nil
		} else {
			req.Repo.Provider = liveRepo.Provider
		}
	}
	if *req.Port == ls.Port {
		req.Port = nil
	} else {
		add("port", fmt.Sprint(ls.Port), fmt.Sprint(*req.Port), false)
	}
	if *req.Runtime == ls.Runtime {
		req.Runtime = nil
	} else {
		add("runtime", orNone(ls.Runtime), orNone(*req.Runtime), false)
	}
	if *req.Internal == ls.Internal {
		req.Internal = nil
	} else {
		add("internal", fmt.Sprint(ls.Internal), fmt.Sprint(*req.Internal), false)
	}
	if *req.PrivateEgress == ls.PrivateEgress {
		req.PrivateEgress = nil
	} else {
		add("privateEgress", fmt.Sprint(ls.PrivateEgress), fmt.Sprint(*req.PrivateEgress), false)
	}
	if *req.PlatformAPIEgress == ls.PlatformAPIEgress {
		req.PlatformAPIEgress = nil
	} else {
		add("platformApiEgress", fmt.Sprint(ls.PlatformAPIEgress), fmt.Sprint(*req.PlatformAPIEgress), false)
	}
	if req.WaitForCI != nil {
		if *req.WaitForCI == ls.WaitForCI {
			req.WaitForCI = nil
		} else {
			add("waitForCI", fmt.Sprint(ls.WaitForCI), fmt.Sprint(*req.WaitForCI), false)
		}
	}

	if req.Uptime != nil {
		var liveUp kube.KusoServiceUptime
		if ls.Uptime != nil {
			liveUp = *ls.Uptime
		}
		want := kube.KusoServiceUptime{Disabled: *req.Uptime.Disabled, Path: strings.TrimSpace(*req.Uptime.Path)}
		if want == liveUp {
			req.Uptime = nil
		} else {
			add("uptime", renderUptime(liveUp), renderUptime(want), false)
		}
	}

	if req.Verify != nil {
		live, want := renderVerify(ls.Verify), renderVerifyPatch(req.Verify)
		// A bad window renders as the default, so it could read as no change.
		if projects.CheckVerify(req.Verify) != nil {
			want += " (refused)"
		}
		if live == want {
			req.Verify = nil
		} else {
			add("verify", live, want, false)
		}
	}

	if req.RequestLimits != nil {
		var liveRL kube.KusoRequestLimits
		if ls.RequestLimits != nil {
			liveRL = *ls.RequestLimits
		}
		want := kube.KusoRequestLimits{MaxConcurrent: *req.RequestLimits.MaxConcurrent, RatePerSecond: *req.RequestLimits.RatePerSecond, Burst: *req.RequestLimits.Burst}
		if want == liveRL {
			req.RequestLimits = nil
		} else {
			add("requestLimits", renderRequestLimits(liveRL), renderRequestLimits(want), false)
		}
	}

	// Domains: order matters (the first is the service's public host).
	from, to := renderDomains(ls.Domains), renderServiceDomains(*req.Domains)
	if from == to {
		req.Domains = nil
	} else {
		keep := map[string]bool{}
		for _, d := range *req.Domains {
			keep[d.Host] = true
		}
		removed := false
		for _, d := range ls.Domains {
			if !keep[d.Host] {
				removed = true
			}
		}
		add("domains", from, to, removed)
	}

	// With a single-writer volume the create default is one replica. A live
	// service that already pairs one with more keeps its ceiling.
	if desired.Scale == nil || desired.Scale.Max == 0 {
		vols := make([]kube.KusoVolume, 0, len(desired.Volumes))
		for _, v := range desired.Volumes {
			kv := kube.KusoVolume{Name: v.Name}
			for _, lv := range ls.Volumes {
				if lv.Name == v.Name {
					kv.AccessMode = lv.AccessMode
				}
			}
			vols = append(vols, kv)
		}
		if projects.SingleWriterVolume(vols) != "" {
			maxReplicas := *req.Scale.Min
			if ls.Scale != nil && ls.Scale.Max > maxReplicas && projects.SingleWriterVolume(ls.Volumes) != "" {
				maxReplicas = ls.Scale.Max
			}
			req.Scale.Max = &maxReplicas
		}
	}

	// Scale / Sleep: PatchService overwrites min/max/targetCPU and
	// enabled/afterMinutes/nonProduction on the live block (sleep.wakeOn
	// is never touched). No block in the file and none on the CR means
	// nothing to reset — the empty-vs-absent case.
	if desired.Scale == nil && ls.Scale == nil {
		req.Scale = nil
	} else {
		n := len(out)
		liveMin, liveMax, liveCPU := 1, 0, 0
		if ls.Scale != nil {
			liveMin, liveMax, liveCPU = ls.Scale.MinValue(), ls.Scale.Max, ls.Scale.TargetCPU
		}
		if m := *req.Scale.Min; m != liveMin {
			add("scale.min", fmt.Sprint(liveMin), fmt.Sprint(m), m == 0 && liveMin > 0)
		}
		if m := *req.Scale.Max; m != liveMax {
			add("scale.max", fmt.Sprint(liveMax), fmt.Sprint(m), false)
		}
		if c := *req.Scale.TargetCPU; c != liveCPU {
			add("scale.targetCPU", fmt.Sprint(liveCPU), fmt.Sprint(c), false)
		}
		// Speed overrides: -1 (windows) / 0 (pods, percent) = chart default.
		liveUp, liveDown, livePods, livePct := -1, -1, 0, 0
		if ls.Scale != nil {
			if v := ls.Scale.ScaleUpStabilizationSeconds; v != nil {
				liveUp = *v
			}
			if v := ls.Scale.ScaleDownStabilizationSeconds; v != nil {
				liveDown = *v
			}
			livePods, livePct = ls.Scale.ScaleUpPods, ls.Scale.ScaleUpPercent
		}
		for _, sp := range []struct {
			field         string
			live, desired int
			unset         int
		}{
			{"scale.scaleUpStabilizationSeconds", liveUp, *req.Scale.ScaleUpStabilizationSeconds, -1},
			{"scale.scaleUpPods", livePods, *req.Scale.ScaleUpPods, 0},
			{"scale.scaleUpPercent", livePct, *req.Scale.ScaleUpPercent, 0},
			{"scale.scaleDownStabilizationSeconds", liveDown, *req.Scale.ScaleDownStabilizationSeconds, -1},
		} {
			if sp.live != sp.desired {
				show := func(v int) string {
					if v == sp.unset {
						return "default"
					}
					return fmt.Sprint(v)
				}
				add(sp.field, show(sp.live), show(sp.desired), false)
			}
		}
		if len(out) == n {
			req.Scale = nil
		}
	}
	if desired.Sleep == nil && ls.Sleep == nil {
		req.Sleep = nil
	} else {
		n := len(out)
		var liveSleep kube.KusoServiceSleep
		if ls.Sleep != nil {
			liveSleep = *ls.Sleep
		}
		if v := *req.Sleep.Enabled; v != liveSleep.Enabled {
			add("sleep.enabled", fmt.Sprint(liveSleep.Enabled), fmt.Sprint(v), false)
		}
		if v := *req.Sleep.AfterMinutes; v != liveSleep.AfterMinutes {
			add("sleep.afterMinutes", fmt.Sprint(liveSleep.AfterMinutes), fmt.Sprint(v), false)
		}
		if v := *req.Sleep.NonProduction; v != liveSleep.NonProduction {
			add("sleep.nonProduction", orNone(liveSleep.NonProduction), orNone(v), false)
		}
		if v := req.Sleep.ServeStale; v != nil && *v != liveSleep.ServeStale {
			add("sleep.serveStale", fmt.Sprint(liveSleep.ServeStale), fmt.Sprint(*v), false)
		}
		if w := req.Sleep.WakeOn; w != nil {
			var livePaths []string
			if liveSleep.WakeOn != nil {
				livePaths = liveSleep.WakeOn.ExcludePaths
			}
			if from, to := renderList(livePaths), renderList(w.ExcludePaths); from != to {
				add("sleep.wakeOn.excludePaths", from, to, false)
			}
		}
		if len(out) == n {
			req.Sleep = nil
		}
	}

	// Placement: nil is the project default, an empty override any node.
	from = renderPlacement(ls.Placement)
	if req.Placement.Clear {
		to = renderPlacement(nil)
	} else {
		to = renderPlacement(&kube.KusoPlacement{Labels: req.Placement.Labels, Nodes: req.Placement.Nodes})
	}
	if from == to {
		req.Placement = nil
	} else {
		add("placement", from, to, false)
	}

	// Volumes: carry storageClass/accessMode over from the live volume of
	// the same name — the YAML has no field for them.
	liveVols := map[string]kube.KusoVolume{}
	for _, v := range ls.Volumes {
		liveVols[v.Name] = v
	}
	vols := *req.Volumes
	for i := range vols {
		if lv, ok := liveVols[vols[i].Name]; ok {
			vols[i].StorageClass = lv.StorageClass
			vols[i].AccessMode = lv.AccessMode
			if vols[i].Backup == nil {
				vols[i].Backup = projects.VolumeBackupPatchFrom(lv.Backup)
			}
		}
	}
	from, to = renderKubeVolumes(ls.Volumes), renderVolumePatches(vols)
	if from == to {
		req.Volumes = nil
	} else {
		keep := map[string]int{}
		for _, v := range vols {
			keep[v.Name] = v.SizeGi
		}
		destructive := false
		for _, v := range ls.Volumes {
			size, ok := keep[v.Name]
			if !ok || (size > 0 && size < v.SizeGi) {
				destructive = true
			}
		}
		add("volumes", from, to, destructive)
	}

	if kept, err := req.WithKeptCommands(&ls); err == nil {
		req = kept
	}

	// Static / Buildpacks: preserve the CR-only image fields; nil and an
	// all-empty block compare equal.
	if ls.Static != nil {
		req.Static.BuilderImage = ls.Static.BuilderImage
		req.Static.RuntimeImage = ls.Static.RuntimeImage
	}
	static := &kube.KusoStaticSpec{
		BuilderImage: req.Static.BuilderImage, RuntimeImage: req.Static.RuntimeImage,
		BuildCmd: req.Static.BuildCmd, OutputDir: req.Static.OutputDir,
	}
	if renderJSON(normStatic(ls.Static)) == renderJSON(normStatic(static)) {
		req.Static = nil
	} else {
		from, to = renderJSON(normStatic(projects.RedactStatic(ls.Static))), renderJSON(normStatic(projects.RedactStatic(static)))
		add("static", from, newValue(from, to), false)
	}
	if ls.Buildpacks != nil {
		req.Buildpacks.LifecycleImage = ls.Buildpacks.LifecycleImage
	}
	from, to = renderJSON(normBuildpacks(ls.Buildpacks)), renderJSON(normBuildpacks(&kube.KusoBuildpacksSpec{
		BuilderImage: req.Buildpacks.BuilderImage, LifecycleImage: req.Buildpacks.LifecycleImage,
	}))
	if from == to {
		req.Buildpacks = nil
	} else {
		add("buildpacks", from, to, false)
	}

	// Image: PatchService trims, drops an empty repository to nil and
	// defaults the tag to "latest".
	from, to = renderImage(ls.Image), "(none)"
	if repo := strings.TrimSpace(req.Image.Repository); repo != "" {
		tag := strings.TrimSpace(req.Image.Tag)
		// Without a tag the file leaves deploys to CI: keep the one that
		// was deployed, or every apply would go back to latest.
		if tag == "" && ls.Image != nil && ls.Image.Repository == repo {
			tag = ls.Image.Tag
			req.Image.Tag = tag
		}
		if tag == "" {
			tag = "latest"
		}
		to = repo + ":" + tag
		if ps := pullSecretName(ls.Project, *req.Image.PullSecret); ps != "" {
			to += " (pull secret " + ps + ")"
		}
	}
	if from == to {
		req.Image = nil
	} else {
		add("image", from, to, false)
	}

	if renderList(ls.Command) == renderList(*req.Command) {
		req.Command = nil
	} else {
		from, to = renderCommand(ls.Command), renderCommand(*req.Command)
		add("command", from, newValue(from, to), false)
	}

	// Release: PatchService treats Clear and an empty command alike and
	// defaults the timeout to 900s.
	was, want := ls.Release, (*kube.KusoReleaseSpec)(nil)
	if !req.Release.Clear && len(req.Release.Command) > 0 {
		timeout := req.Release.TimeoutSeconds
		if timeout <= 0 {
			timeout = 900
		}
		want = &kube.KusoReleaseSpec{Command: req.Release.Command, TimeoutSeconds: timeout, Rehearse: req.Release.Rehearse != nil && *req.Release.Rehearse}
	}
	if renderRelease(was) == renderRelease(want) {
		req.Release = nil
	} else {
		from, to = renderRelease(projects.RedactRelease(was)), renderRelease(projects.RedactRelease(want))
		dropped := ls.Release != nil && len(ls.Release.Command) > 0 && to == "(none)"
		unrehearsed := ls.Release != nil && ls.Release.Rehearse && (want == nil || !want.Rehearse)
		add("release", from, newValue(from, to), dropped || unrehearsed)
	}

	from, to = renderList(ls.WatchPaths), renderList(*req.WatchPaths)
	if from == to {
		req.WatchPaths = nil
	} else {
		add("watchPaths", from, to, false)
	}

	if !projects.BuildArgsChanged(ls.BuildArgs, *req.BuildArgs) {
		req.BuildArgs = nil
	} else {
		from, to = showBuildArgs(ls.BuildArgs, *req.BuildArgs)
		add("buildArgs", from, to, false)
	}
	from, to = renderList(ls.PublicEnv), renderList(*req.PublicEnv)
	if from == to {
		req.PublicEnv = nil
	} else {
		add("publicEnv", from, to, false)
	}

	// SecurityContext: an empty context is the reset for an omitted
	// block and equals an absent live one.
	if req.SecurityContext != nil {
		from, to = renderJSON(normSecurityContext(ls.SecurityContext)), renderJSON(normSecurityContext(req.SecurityContext))
		if from == to {
			req.SecurityContext = nil
		} else {
			add("securityContext", from, to, false)
		}
	}

	if req.Healthcheck != nil {
		want := *req.Healthcheck
		if ls.Healthcheck != nil && want.LivenessFailureThreshold == 0 {
			// Left out keeps the saved one.
			want.LivenessFailureThreshold = ls.Healthcheck.LivenessFailureThreshold
		}
		from, to := renderHealthcheck(ls.Healthcheck), renderHealthcheck(&want)
		if from == to {
			req.Healthcheck = nil
		} else {
			add("healthcheck", from, to, false)
		}
	}
	if req.Files != nil {
		changes := diffFiles(ls.Files, *req.Files)
		if len(changes) == 0 {
			req.Files = nil
		}
		out = append(out, changes...)
	}
	if req.StopGraceSeconds != nil {
		if *req.StopGraceSeconds == ls.StopGraceSeconds {
			req.StopGraceSeconds = nil
		} else {
			add("stopGraceSeconds", fmt.Sprint(ls.StopGraceSeconds), fmt.Sprint(*req.StopGraceSeconds), false)
		}
	}
	if req.SnapshotBeforeDeploy != nil {
		if *req.SnapshotBeforeDeploy == ls.SnapshotBeforeDeploy {
			req.SnapshotBeforeDeploy = nil
		} else {
			add("snapshotBeforeDeploy", fmt.Sprint(ls.SnapshotBeforeDeploy), fmt.Sprint(*req.SnapshotBeforeDeploy), ls.SnapshotBeforeDeploy)
		}
	}
	if req.DisplayName != nil {
		if want := strings.TrimSpace(*req.DisplayName); want == ls.DisplayName {
			req.DisplayName = nil
		} else {
			add("displayName", orNone(ls.DisplayName), want, false)
		}
	}
	if req.Dockerfile != nil {
		if want := strings.TrimSpace(*req.Dockerfile); want == ls.Dockerfile {
			req.Dockerfile = nil
		} else {
			add("dockerfile", orNone(ls.Dockerfile), want, false)
		}
	}
	if req.Resources != nil {
		from, to := renderJSON(exportResources(ls.Resources)), renderJSON(exportResources(*req.Resources))
		if from == to {
			req.Resources = nil
		} else {
			add("resources", from, to, false)
		}
	}
	if req.StrictBuildSecrets != nil {
		if *req.StrictBuildSecrets == ls.StrictBuildSecrets {
			req.StrictBuildSecrets = nil
		} else {
			add("strictBuildSecrets", fmt.Sprint(ls.StrictBuildSecrets), fmt.Sprint(*req.StrictBuildSecrets), false)
		}
	}
	if req.Previews != nil {
		var cur, want kube.KusoServicePreviews
		if ls.Previews != nil {
			cur = kube.KusoServicePreviews{Disabled: ls.Previews.Disabled, Seed: ls.Previews.Seed}
		}
		want = kube.KusoServicePreviews{Disabled: req.Previews.Disabled, Seed: strings.TrimSpace(*req.Previews.Seed)}
		if from, to := renderJSON(cur), renderJSON(want); from == to {
			req.Previews = nil
		} else {
			shownFrom, shownTo := renderJSON(projects.RedactPreviews(&cur)), renderJSON(projects.RedactPreviews(&want))
			add("previews", shownFrom, newValue(shownFrom, shownTo), false)
		}
	}
	if req.DependencyUpdates != nil {
		if from, to := renderJSON(ls.DependencyUpdates), renderJSON(desired.DependencyUpdates.kube()); from == to {
			req.DependencyUpdates = nil
		} else {
			add("dependencyUpdates", from, to, false)
		}
	}
	return req, out
}

// renderHealthcheck: no path is the TCP check, whatever else is set.
func renderHealthcheck(h *kube.KusoHealthcheck) string {
	if h == nil || strings.TrimSpace(h.Path) == "" {
		return "(tcp)"
	}
	n := *h
	n.Path = strings.TrimSpace(n.Path)
	// What the CRD fills in on a saved service.
	n.InitialDelaySeconds = cmp.Or(n.InitialDelaySeconds, 5)
	n.PeriodSeconds = cmp.Or(n.PeriodSeconds, 10)
	n.TimeoutSeconds = cmp.Or(n.TimeoutSeconds, 2)
	n.FailureThreshold = cmp.Or(n.FailureThreshold, 3)
	return renderJSON(n)
}

// diffFiles compares mounted files by path. Contents are never echoed.
func diffFiles(live, want []kube.KusoFile) []FieldChange {
	norm, err := projects.NormalizeFiles(want)
	if err != nil {
		norm = want
	}
	show := func(f kube.KusoFile) string {
		s := "(content)"
		if f.SecretKey != "" {
			s = "(secret " + f.SecretKey + ")"
		}
		if f.Mode != "" {
			s += " " + f.Mode
		}
		return s
	}
	byPath := func(in []kube.KusoFile) map[string]kube.KusoFile {
		m := map[string]kube.KusoFile{}
		for _, f := range in {
			m[f.Path] = f
		}
		return m
	}
	l, w := byPath(live), byPath(norm)
	paths := map[string]bool{}
	for p := range l {
		paths[p] = true
	}
	for p := range w {
		paths[p] = true
	}
	var out []FieldChange
	for _, p := range sortedKeys(paths) {
		a, had := l[p]
		b, has := w[p]
		// The masked content of an export keeps what is stored.
		if had && b.Content == projects.EnvMaskSentinel && a.SecretKey == "" {
			b.Content = a.Content
		}
		if had == has && a == b {
			continue
		}
		c := FieldChange{Field: "files." + p, From: "(none)", To: "(removed)", Destructive: !has}
		if had {
			c.From = show(a)
		}
		if has {
			if c.To = show(b); c.To == c.From {
				c.To = "(new content)"
			}
		}
		out = append(out, c)
	}
	return out
}

// diffSubscription compares the addons a service mounts. nil live means
// every addon; nil desired leaves it alone.
func diffSubscription(live []string, desired *[]string) *FieldChange {
	return diffNames("addons", "(every addon)", live, desired)
}

func diffSharedKeys(live []string, desired *[]string) *FieldChange {
	return diffNames("sharedEnvKeys", "(every shared key)", live, desired)
}

// diffNames compares two unordered lists. A nil live list means all of them.
func diffNames(field, all string, live []string, desired *[]string) *FieldChange {
	if desired == nil {
		return nil
	}
	norm := func(in []string) []string {
		out := slices.Clone(in)
		slices.Sort(out)
		return slices.Compact(out)
	}
	want := norm(*desired)
	if live != nil && slices.Equal(norm(live), want) {
		return nil
	}
	from, dropped := all, live == nil
	if live != nil {
		from = renderList(norm(live))
		for _, a := range live {
			dropped = dropped || !slices.Contains(want, a)
		}
	}
	return &FieldChange{Field: field, From: from, To: renderList(want), Destructive: dropped}
}

// patchIsEmpty reports whether req would change nothing.
func patchIsEmpty(req projects.PatchServiceRequest) bool {
	v := reflect.ValueOf(req)
	for i := 0; i < v.NumField(); i++ {
		if !v.Field(i).IsZero() {
			return false
		}
	}
	return true
}

// envDiffer compares a service's desired env against the live CR env
// the same way apply's SetEnvPending would rewrite it, plus the
// generated / secret-held keys that live in the managed Secret.
type envDiffer struct {
	ctx     context.Context
	project string
	svcRefs map[string]projects.ServiceRef
	secrets *secrets.Service
	canRead bool // a clientset is wired, so managed-Secret keys are readable
}

func newEnvDiffer(ctx context.Context, k *kube.Client, ns, project string, svcs []kube.KusoService) *envDiffer {
	d := &envDiffer{ctx: ctx, project: project, svcRefs: map[string]projects.ServiceRef{}}
	// Mirror projects.buildServiceResolver: production env host backs
	// PUBLIC_*, a custom domain takes precedence.
	prodEnv := map[string]*kube.KusoEnvironment{}
	if envs, err := k.ListProjectEnvironments(ctx, ns, project); err == nil {
		for i := range envs {
			if envs[i].Labels[kube.LabelEnv] == "production" {
				prodEnv[envs[i].Spec.Service] = &envs[i]
			}
		}
	}
	for _, s := range svcs {
		port := s.Spec.Port
		if port == 0 {
			port = 8080
		}
		ref := projects.ServiceRef{FQN: s.Name, Port: port, NS: ns}
		if dom, ok := kube.PublicDomain(s.Spec.Domains); ok {
			ref.PublicHost, ref.PublicTLS = dom.Host, projects.DomainServesTLS(dom)
		} else if e := prodEnv[s.Name]; e != nil && e.Spec.Host != "" {
			ref.PublicHost, ref.PublicTLS = e.Spec.Host, e.Spec.TLSEnabled
		}
		d.svcRefs[s.Name] = ref
		d.svcRefs[shortName(project, s.Name)] = ref
	}
	if k.Clientset != nil {
		d.secrets = secrets.New(k, ns)
		d.canRead = true
	}
	return d
}

// canonical env forms: "lit:<value>" or "ref:<addon>.<KEY>" or
// "from:<secret>/<key>" for a non-addon secretKeyRef.
func (d *envDiffer) canonLive(e kube.KusoEnvVar) (string, bool) {
	if e.ValueFrom != nil {
		if ref, ok := reverseAddonConnRef(d.project, e.ValueFrom); ok {
			return "ref:" + strings.TrimSuffix(strings.TrimPrefix(ref, "${{ "), " }}"), true
		}
		b, _ := json.Marshal(e.ValueFrom)
		return "from:" + string(b), true
	}
	if e.Value == "" {
		return "", false
	}
	return "lit:" + e.Value, true
}

func (d *envDiffer) canonDesired(v string) string {
	ref, ok, err := projects.ParseVarRef(v)
	if err != nil || !ok {
		return "lit:" + v
	}
	if projects.IsServiceKey(ref.Key) {
		if sref, found := d.svcRefs[ref.Name]; found {
			return "lit:" + projects.ExpandServiceKey(sref, ref.Key)
		}
	}
	return "ref:" + shortName(d.project, ref.Name) + "." + ref.Key
}

func displayEnv(canon string) string {
	switch {
	case strings.HasPrefix(canon, "ref:"):
		return "${{ " + strings.TrimPrefix(canon, "ref:") + " }}"
	case strings.HasPrefix(canon, "from:"):
		return "(secret ref)"
	case canon == "":
		return "(unset)"
	}
	return "(value)"
}

// diff returns the env field changes, whether the CR env (the list
// SetEnvPending replaces) differs, and warnings for {secret: true}
// keys the managed Secret doesn't hold.
func (d *envDiffer) diff(live *kube.KusoService, service string, desired ServiceSpec) ([]FieldChange, bool, []string) {
	liveEnv := map[string]string{}
	for _, e := range live.Spec.EnvVars {
		if c, ok := d.canonLive(e); ok && e.Name != "" {
			liveEnv[e.Name] = c
		}
	}
	want := map[string]string{}
	for k, v := range desired.Env {
		if v.managedElsewhere() || v.Value == "" {
			continue
		}
		if v.Value == projects.EnvMaskSentinel {
			// Apply resolves the mask to the stored literal ("keep").
			if c := liveEnv[k]; strings.HasPrefix(c, "lit:") {
				want[k] = c
				continue
			}
			want[k] = "lit:" + v.Value
			continue
		}
		want[k] = d.canonDesired(v.Value)
	}

	var out []FieldChange
	keys := map[string]bool{}
	for k := range liveEnv {
		keys[k] = true
	}
	for k := range want {
		keys[k] = true
	}
	for _, k := range sortedKeys(keys) {
		from, to := liveEnv[k], want[k]
		if from == to {
			continue
		}
		toDisp := displayEnv(to)
		if from != "" && to != "" && toDisp == "(value)" && displayEnv(from) == "(value)" {
			toDisp = "(new value)"
		}
		if to == "" {
			toDisp = "(removed)"
			if desired.Env[k].Secret {
				toDisp = "(removed; the Secret-held value takes effect)"
			}
		}
		out = append(out, FieldChange{Field: "env." + k, From: displayEnv(from), To: toDisp})
	}
	crEnvChanged := len(out) > 0

	var warnings []string
	var marked, gen []string
	for k, v := range desired.Env {
		if v.Secret {
			marked = append(marked, k)
		}
		if v.IsGenerated() {
			gen = append(gen, k)
		}
	}
	if (len(marked) > 0 || len(gen) > 0) && d.canRead {
		held := map[string]bool{}
		if keysList, err := d.secrets.ListKeys(d.ctx, d.project, service, ""); err == nil {
			for _, k := range keysList {
				held[k] = true
			}
			sort.Strings(gen)
			for _, k := range gen {
				if !held[k] {
					out = append(out, FieldChange{Field: "env." + k, From: "(unset)", To: "{generate: " + desired.Env[k].Generate + "}"})
				}
			}
			sort.Strings(marked)
			for _, k := range marked {
				if !held[k] {
					warnings = append(warnings, missingSecretWarning(d.project, service, k))
				}
			}
		}
	}
	return out, crEnvChanged, warnings
}

// execEnvChanges returns the exec-field labels of planned env changes
// that set or change a name projects.IsExecEnvName covers, or to a value
// projects.ExecEnvValueField refuses. Removing one isn't gated: without
// the variable nothing extra loads.
func execEnvChanges(envFields []FieldChange, desired ServiceSpec, isService projects.IsServiceFunc) []string {
	var names, values []string
	for _, c := range envFields {
		name, ok := strings.CutPrefix(c.Field, "env.")
		if !ok || strings.HasPrefix(c.To, "(removed") {
			continue
		}
		names = append(names, name)
		if f := projects.ExecEnvValueField(name, desired.Env[name].Value, nil, desired.PublicEnv, isService); f != "" {
			values = append(values, f)
		}
	}
	return append(projects.ExecEnvNameFields(names...), values...)
}

func missingSecretWarning(project, service, key string) string {
	return fmt.Sprintf("service %s: env %s is {secret: true} but the service's Secret doesn't hold it — apply won't set it; run `kuso env set %s %s %s=…`", service, key, project, service, key)
}

// secretMarkedKeys returns the sorted {secret: true} keys of an env map.
func secretMarkedKeys(env map[string]EnvValue) []string {
	var out []string
	for k, v := range env {
		if v.Secret {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// diffAddon compares an exported live addon against the desired spec.
// Fields the file leaves empty are "unspecified" (the server filled a
// default on create), not a difference.
//
// notApplied are the differences apply won't make: the ones a live addon
// can't change, and the ones that restart its database (size, tls,
// placement).
func diffAddon(live, desired AddonSpec) (req addons.UpdateAddonRequest, fields, out []FieldChange) {
	cmp := func(field, from, to string) {
		if from != to {
			out = append(out, FieldChange{Field: field, From: orNone(from), To: orNone(to)})
		}
	}
	apply := func(field, from, to string, destructive bool) {
		fields = append(fields, FieldChange{Field: field, From: orNone(from), To: orNone(to), Destructive: destructive})
	}
	cmp("kind", live.Kind, desired.Kind)
	for _, p := range []struct{ field, from, to string }{
		{"version", live.Version, desired.Version},
		{"size", live.Size, desired.Size},
		{"database", live.Database, desired.Database},
		{"variant", live.Variant, addons.NormVariant(desired.Variant)},
		{"tls", live.TLS, desired.TLS},
	} {
		if p.to != "" {
			cmp(p.field, p.from, p.to)
		}
	}
	cmp("ha", fmt.Sprint(live.HA), fmt.Sprint(desired.HA))
	cmp("useInstanceAddon", live.UseInstanceAddon, desired.UseInstanceAddon)
	if to := desired.SyncReplication; to != "" && to != live.SyncReplication && (to != "off" || live.SyncReplication != "") {
		apply("syncReplication", live.SyncReplication, to, false)
		req.SyncReplication = &to
	}
	if to := desired.StorageSize; to != "" && to != live.StorageSize {
		if storageGrows(live.StorageSize, to) {
			apply("storageSize", live.StorageSize, to, false)
			req.StorageSize = &to
		} else {
			cmp("storageSize", live.StorageSize, to)
		}
	}
	if desired.Pooler != nil {
		var cur AddonPoolerSpec
		if live.Pooler != nil {
			cur = *live.Pooler
		}
		want := desired.Pooler
		n := len(fields)
		if cur.Enabled != want.Enabled {
			apply("pooler", fmt.Sprint(cur.Enabled), fmt.Sprint(want.Enabled), cur.Enabled)
		}
		if was := cur.ExternalBackend != nil && *cur.ExternalBackend; want.ExternalBackend != nil && was != *want.ExternalBackend {
			apply("pooler.externalBackend", fmt.Sprint(was), fmt.Sprint(*want.ExternalBackend), false)
		}
		if h := strings.TrimSpace(want.Host); h != "" && h != cur.Host {
			apply("pooler.host", cur.Host, h, false)
		}
		if want.Port != 0 && want.Port != cur.Port {
			apply("pooler.port", secondsText(int(cur.Port)), fmt.Sprint(want.Port), false)
		}
		if want.PoolSize != 0 && want.PoolSize != cur.PoolSize {
			apply("pooler.poolSize", secondsText(int(cur.PoolSize)), fmt.Sprint(want.PoolSize), false)
		}
		if len(fields) > n {
			req.Pooler = want.patch()
		}
	}
	desiredBackup := desired.Backup
	if desiredBackup != nil {
		// What is left out keeps its live value on apply.
		b := *desiredBackup
		if live.Backup != nil && b.RetentionDays == nil {
			b.RetentionDays = live.Backup.RetentionDays
		}
		if live.Backup != nil && b.Exempt == nil {
			b.Exempt = live.Backup.Exempt
		}
		if b.Exempt != nil && !*b.Exempt {
			b.Exempt = nil
		}
		desiredBackup = &b
	}
	// No backup block leaves the live schedule alone: new database addons
	// get a default one at create, which must not read as drift.
	if desiredBackup != nil {
		if from, to := renderJSON(normBackup(live.Backup)), renderJSON(normBackup(desiredBackup)); from != to {
			apply("backup", from, to, losesBackups(live.Backup, desiredBackup))
			req.Backup = addonBackupUpdateReq(desired).Backup
		}
	}
	cmp("placement", renderPlacementSpec(live.Placement), renderPlacementSpec(desired.Placement))
	if want := desired.External; want != nil && want.SecretKeys == nil && live.External != nil {
		desired.External = &AddonExternalSpec{SecretName: want.SecretName, SecretKeys: live.External.SecretKeys}
	}
	cmp("external", renderJSON(live.External), renderJSON(desired.External))
	if desired.Resources != nil {
		cmp("resources", renderJSON(live.Resources), renderJSON(exportResources(*desired.Resources.patch())))
	}
	on := func(b *bool) bool { return b != nil && *b }
	if desired.SingleNode != nil {
		cmp("singleNode", fmt.Sprint(on(live.SingleNode)), fmt.Sprint(*desired.SingleNode))
	}
	if desired.WebUI != nil && on(live.WebUI) != *desired.WebUI {
		apply("webUI", fmt.Sprint(on(live.WebUI)), fmt.Sprint(*desired.WebUI), false)
		req.WebUI = desired.WebUI
	}
	return req, fields, out
}

// diffPublicTCP compares who can reach the addon from outside the cluster.
func diffPublicTCP(live, desired *AddonPublicTCPSpec) *FieldChange {
	if desired == nil {
		return nil
	}
	show := func(p *AddonPublicTCPSpec) string {
		if p == nil || !p.Enabled {
			return "off"
		}
		ranges := p.SourceRanges
		if o, err := p.options().Normalize(); err == nil {
			ranges = *o.SourceRanges
		}
		s := "open to everyone"
		if len(ranges) > 0 {
			s = "open to " + strings.Join(ranges, ", ")
		}
		if p.MaxConnections > 0 {
			s += fmt.Sprintf(", %d connections per client", p.MaxConnections)
		}
		return s
	}
	from, to := show(live), show(desired)
	if from == to {
		return nil
	}
	return &FieldChange{Field: "publicTCP", From: from, To: to, Destructive: !desired.Enabled}
}

// storageGrows reports whether to is a larger volume than from.
func storageGrows(from, to string) bool {
	if from == "" {
		return false
	}
	f, ferr := resource.ParseQuantity(from)
	t, terr := resource.ParseQuantity(to)
	return ferr == nil && terr == nil && t.Cmp(f) > 0
}

// losesBackups reports whether a backup change stops backups or lets older
// ones be deleted.
func losesBackups(live, want *AddonBackupSpec) bool {
	if live == nil || live.Schedule == "" {
		return false
	}
	if want.Schedule == "" {
		return true
	}
	was, now := 0, 0
	if live.RetentionDays != nil {
		was = *live.RetentionDays
	}
	if want.RetentionDays != nil {
		now = *want.RetentionDays
	}
	return now != 0 && (was == 0 || now < was)
}

// diffCron compares an exported live cron against the desired spec,
// honouring cronUpdateReq's semantics (a nil command / empty image
// leaves the live value alone). notApplied holds differences
// UpdateProject can't make (kind).
func diffCron(live, desired CronSpec) (fields, notApplied []FieldChange) {
	cmp := func(field, from, to string) {
		if from != to {
			fields = append(fields, FieldChange{Field: field, From: orNone(from), To: orNone(to)})
		}
	}
	desired.Command = keepCronCommand(desired.Command, live.Command)
	if url, err := redact.KeepURL(strings.TrimSpace(desired.URL), live.URL); err == nil {
		desired.URL = url
	}
	cmp("schedule", live.Schedule, desired.Schedule)
	cmp("suspend", fmt.Sprint(live.Suspend), fmt.Sprint(desired.Suspend))
	cmp("pinImage", fmt.Sprint(live.PinImage), fmt.Sprint(desired.PinImage))
	if desired.Command != nil && !slices.Equal(live.Command, desired.Command) {
		cmp("command", renderCommand(live.Command), newValue(renderCommand(live.Command), renderCommand(desired.Command)))
	}
	if from, to := strings.TrimSpace(live.URL), strings.TrimSpace(desired.URL); desired.Kind == "http" && from != to {
		cmp("url", redact.URL(from), newValue(redact.URL(from), redact.URL(to)))
	}
	if desired.Kind == "command" && desired.Image != "" {
		cmp("image", live.Image, joinImage(splitImage(desired.Image)))
	}
	for _, p := range []struct{ field, from, to string }{
		{"displayName", live.DisplayName, strings.TrimSpace(desired.DisplayName)},
		{"concurrencyPolicy", live.ConcurrencyPolicy, desired.ConcurrencyPolicy},
		{"activeDeadlineSeconds", secondsText(live.ActiveDeadlineSeconds), secondsText(desired.ActiveDeadlineSeconds)},
		{"startingDeadlineSeconds", secondsText(live.StartingDeadlineSeconds), secondsText(desired.StartingDeadlineSeconds)},
	} {
		if p.to != "" {
			cmp(p.field, p.from, p.to)
		}
	}
	if o := desired.OnFailure; o != nil {
		// The URL is a credential, so only whether it changes is said.
		show := func(o *CronOnFailureSpec) string {
			if o == nil || o.WebhookURL == "" {
				return "(none)"
			}
			if o.SecretRef == nil {
				return "(webhook)"
			}
			return "(webhook) signed with " + o.SecretRef.Name + "/" + o.SecretRef.Key
		}
		from, to := show(live.OnFailure), show(o)
		if live.OnFailure != nil && o.WebhookURL != "" && o.WebhookURL != redact.Mask && o.WebhookURL != live.OnFailure.WebhookURL {
			to = strings.Replace(to, "(webhook)", "(new webhook)", 1)
		}
		cmp("onFailure", from, to)
	}
	if live.Kind != desired.Kind {
		notApplied = append(notApplied, FieldChange{Field: "kind", From: live.Kind, To: desired.Kind + " (not applied: recreate the cron to change its kind)"})
	}
	return fields, notApplied
}

// --- rendering / normalization ---

// keepCronCommand resolves a command an export redacted to the live one.
// Apply refuses one that holds the mask and matches nothing.
func keepCronCommand(desired, live []string) []string {
	if cmd, err := redact.KeepArgv(desired, live); err == nil {
		return cmd
	}
	return desired
}

// renderCommand is a command without credentials: plans are read by
// callers who may not see secret values.
func renderCommand(argv []string) string { return renderList(redact.Argv(argv)) }

// newValue is to, or says the value changed when the shown parts are alike.
func newValue(from, to string) string {
	if from == to {
		return "(new value)"
	}
	return to
}

// showBuildArgs renders a build args change by name only.
func showBuildArgs(live, want map[string]string) (from, to string) {
	show := func(m map[string]string, changed func(k, v string) bool) string {
		if len(m) == 0 {
			return "(none)"
		}
		parts := make([]string, 0, len(m))
		for _, k := range sortedMapKeys(m) {
			if changed(k, m[k]) {
				parts = append(parts, k+"=(new value)")
			} else {
				parts = append(parts, k+"=(value)")
			}
		}
		return "{" + strings.Join(parts, ", ") + "}"
	}
	return show(live, func(string, string) bool { return false }), show(want, func(k, v string) bool {
		old, had := live[k]
		return had && v != projects.EnvMaskSentinel && v != old
	})
}

func secondsText(n int) string {
	if n == 0 {
		return ""
	}
	return fmt.Sprint(n)
}

func orNone(s string) string {
	if s == "" {
		return "(none)"
	}
	return s
}

// renderList quotes the elements a space-joined list would make ambiguous:
// the diff compares lists by this text.
func renderList(in []string) string {
	if len(in) == 0 {
		return "(none)"
	}
	parts := make([]string, len(in))
	for i, s := range in {
		parts[i] = s
		if q := strconv.Quote(s); s == "" || strings.Contains(s, " ") || q != `"`+s+`"` {
			parts[i] = q
		}
	}
	return "[" + strings.Join(parts, " ") + "]"
}

func renderMap(in map[string]string) string {
	if len(in) == 0 {
		return "(none)"
	}
	parts := make([]string, 0, len(in))
	for _, k := range sortedMapKeys(in) {
		parts = append(parts, k+"="+in[k])
	}
	return "{" + strings.Join(parts, ", ") + "}"
}

func renderDomain(host string, tls bool, secret string) string {
	s := host
	if tls {
		s += "(tls)"
	}
	if secret != "" {
		s += "(secret " + secret + ")"
	}
	return s
}

// renderDomains leaves out the tls bit: the CRD defaults it to true, so a
// file's tls:false (the YAML default) never matches live and would show as
// drift on every plan. Whether a host gets a cert is decided by
// computeTLSHosts, not by the bit.
func renderDomains(in []kube.KusoDomain) string {
	if len(in) == 0 {
		return "(none)"
	}
	parts := make([]string, 0, len(in))
	for _, d := range in {
		parts = append(parts, renderDomain(d.Host, false, d.TLSSecret)+renderDomainRules(d.KusoDomainRules))
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

func renderDomainRules(r kube.KusoDomainRules) string {
	var out string
	if r.Path != "" {
		out += "(path " + r.Path + ")"
	}
	if r.StripPath {
		out += "(stripPath)"
	}
	if r.RedirectTo != "" {
		out += "(redirect to " + r.RedirectTo + ")"
	}
	for _, name := range slices.Sorted(maps.Keys(r.Headers)) {
		out += "(" + name + ": " + r.Headers[name] + ")"
	}
	return out
}

func renderServiceDomains(in []projects.ServiceDomain) string {
	kd := make([]kube.KusoDomain, 0, len(in))
	for _, d := range in {
		d.Path = strings.TrimSuffix(d.Path, "/")
		d.RedirectTo = strings.ToLower(d.RedirectTo)
		kd = append(kd, kube.KusoDomain(d))
	}
	return renderDomains(kd)
}

func renderVolume(name, mount string, size int, class, mode string, bk *kube.KusoVolumeBackup) string {
	s := fmt.Sprintf("%s:%s(%dGi", name, mount, size)
	if class != "" {
		s += " " + class
	}
	if mode != "" {
		s += " " + mode
	}
	if bk != nil {
		s += " backup=" + renderVolumeBackup(bk)
	}
	return s + ")"
}

func renderKubeVolumes(in []kube.KusoVolume) string {
	if len(in) == 0 {
		return "(none)"
	}
	parts := make([]string, 0, len(in))
	for _, v := range in {
		parts = append(parts, renderVolume(v.Name, v.MountPath, v.SizeGi, v.StorageClass, v.AccessMode, v.Backup))
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

func renderVolumeBackup(b *kube.KusoVolumeBackup) string {
	if !b.Enabled {
		return "off"
	}
	s := b.Schedule
	if b.RetentionDays != nil {
		s += fmt.Sprintf(" keep %dd", *b.RetentionDays)
	}
	if b.StopDuring {
		s += " stopDuring"
	}
	return s
}

func renderVolumePatches(in []projects.VolumePatch) string {
	if len(in) == 0 {
		return "(none)"
	}
	parts := make([]string, 0, len(in))
	for _, v := range in {
		parts = append(parts, renderVolume(v.Name, v.MountPath, v.SizeGi, v.StorageClass, v.AccessMode, v.Backup.Normalized()))
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

func renderPlacement(p *kube.KusoPlacement) string {
	if p == nil {
		return "(project default)"
	}
	if len(p.Labels) == 0 && len(p.Nodes) == 0 {
		return "(any node)"
	}
	var parts []string
	if len(p.Labels) > 0 {
		parts = append(parts, "labels "+renderMap(p.Labels))
	}
	if len(p.Nodes) > 0 {
		parts = append(parts, "nodes "+renderList(p.Nodes))
	}
	return strings.Join(parts, " ")
}

// renderPlacementSpec renders an addon's placement; empty and none are the
// same there.
func renderPlacementSpec(p *PlacementSpec) string {
	if p == nil || len(p.Labels)+len(p.Nodes) == 0 {
		return renderPlacement(nil)
	}
	return renderPlacement(&kube.KusoPlacement{Labels: p.Labels, Nodes: p.Nodes})
}

func renderImage(img *kube.KusoImage) string {
	if img == nil || img.Repository == "" {
		return "(none)"
	}
	tag := img.Tag
	if tag == "" {
		tag = "latest"
	}
	out := img.Repository + ":" + tag
	if img.PullSecret != "" {
		out += " (pull secret " + img.PullSecret + ")"
	}
	return out
}

// pullSecretName maps a kuso.yaml pullSecret reference (registry host or
// Secret name) to the Secret name PatchService stores, so a file saying
// "ghcr.io" compares equal to a live "<project>-regcred-ghcr-io".
func pullSecretName(project, ref string) string {
	ref = strings.TrimSpace(ref)
	if ref == "" || strings.HasPrefix(ref, project+"-regcred-") {
		return ref
	}
	host, err := registrycreds.NormalizeRegistry(ref)
	if err != nil {
		return ref
	}
	return registrycreds.SecretName(project, host)
}

func renderRelease(r *kube.KusoReleaseSpec) string {
	if r == nil || len(r.Command) == 0 {
		return "(none)"
	}
	if r.Rehearse {
		return fmt.Sprintf("%s (timeout %ds, rehearsed)", renderList(r.Command), r.TimeoutSeconds)
	}
	return fmt.Sprintf("%s (timeout %ds)", renderList(r.Command), r.TimeoutSeconds)
}

// renderJSON renders a normalized value; nil renders as "(none)".
func renderJSON(v any) string {
	rv := reflect.ValueOf(v)
	if v == nil || (rv.Kind() == reflect.Pointer && rv.IsNil()) {
		return "(none)"
	}
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}

func normSecurityContext(s *kube.KusoSecurityContext) *kube.KusoSecurityContext {
	if s.IsDefault() {
		return nil
	}
	return s
}

func normStatic(s *kube.KusoStaticSpec) *kube.KusoStaticSpec {
	if s == nil || *s == (kube.KusoStaticSpec{}) {
		return nil
	}
	return s
}

func normBuildpacks(s *kube.KusoBuildpacksSpec) *kube.KusoBuildpacksSpec {
	if s == nil || *s == (kube.KusoBuildpacksSpec{}) {
		return nil
	}
	return s
}

func normBackup(b *AddonBackupSpec) *AddonBackupSpec {
	if b == nil || *b == (AddonBackupSpec{}) {
		return nil
	}
	return b
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func sortedMapKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func renderRequestLimits(l kube.KusoRequestLimits) string {
	var parts []string
	for _, f := range []struct {
		name string
		v    int
	}{{"maxConcurrent", l.MaxConcurrent}, {"ratePerSecond", l.RatePerSecond}, {"burst", l.Burst}} {
		switch {
		case f.v < 0:
			parts = append(parts, f.name+" unlimited")
		case f.v > 0:
			parts = append(parts, fmt.Sprintf("%s %d", f.name, f.v))
		}
	}
	if len(parts) == 0 {
		return "(inherited)"
	}
	return strings.Join(parts, ", ")
}

func renderVerify(v *kube.KusoServiceVerify) string {
	if v == nil {
		return "(none)"
	}
	parts := []string{"window=" + v.WatchWindow().String()}
	if v.Guard {
		parts = append(parts, "guard=on")
	}
	for _, c := range v.Checks {
		status := c.Status
		if status == 0 {
			status = 200
		}
		check := fmt.Sprintf("GET %s→%d", c.Path, status)
		if c.Contains != "" {
			check += fmt.Sprintf(" contains %q", c.Contains)
		}
		if c.TimeoutSeconds > 0 {
			check += fmt.Sprintf(" within %ds", c.TimeoutSeconds)
		}
		parts = append(parts, check)
	}
	return strings.Join(parts, ", ")
}

func renderVerifyPatch(p *projects.UpdateVerifySpec) string {
	v := kube.KusoServiceVerify{Window: strings.TrimSpace(*p.Window), Guard: *p.Guard}
	for _, c := range *p.Checks {
		c.Path = strings.TrimSpace(c.Path)
		v.Checks = append(v.Checks, kube.KusoVerifyCheck(c))
	}
	if v.Window == "" && !v.Guard && len(v.Checks) == 0 {
		return "(none)"
	}
	return renderVerify(&v)
}

func renderUptime(u kube.KusoServiceUptime) string {
	state := "on"
	if u.Disabled {
		state = "off"
	}
	if u.Path != "" {
		state += " path=" + u.Path
	}
	return state
}

// validatePlannedScale refuses what PatchService would: a replica range
// that is upside down, or one that newly puts several pods on a
// single-writer volume.
func validatePlannedScale(live *kube.KusoService, req projects.PatchServiceRequest) error {
	vols, scale := live.Spec.Volumes, live.Spec.Scale
	if req.Volumes != nil {
		vols = nil
		for _, v := range *req.Volumes {
			vols = append(vols, kube.KusoVolume{Name: v.Name, AccessMode: v.AccessMode})
		}
	}
	if req.Scale != nil {
		scale = &kube.KusoScaleSpec{Max: *req.Scale.Max}
		scale.SetMin(*req.Scale.Min)
		if err := checkScaleRange(scale); err != nil {
			return err
		}
	}
	if projects.ValidateVolumeScale(live.Spec.Volumes, live.Spec.Scale) != nil {
		return nil
	}
	return projects.ValidateVolumeScale(vols, scale)
}

func validateCreateScale(s ServiceSpec) error {
	if s.Scale == nil || s.Scale.Max == 0 {
		return nil // the create default fits the volumes
	}
	scale := &kube.KusoScaleSpec{Max: s.Scale.Max}
	scale.SetMin(1)
	if s.Scale.Min != nil && *s.Scale.Min > 0 {
		scale.SetMin(*s.Scale.Min)
	}
	if err := checkScaleRange(scale); err != nil {
		return err
	}
	vols := make([]kube.KusoVolume, 0, len(s.Volumes))
	for _, v := range s.Volumes {
		vols = append(vols, kube.KusoVolume{Name: v.Name})
	}
	return projects.ValidateVolumeScale(vols, scale)
}

func checkScaleRange(scale *kube.KusoScaleSpec) error {
	if scale.Max > 0 && scale.MinValue() > scale.Max {
		return fmt.Errorf("%w: scale.min (%d) must not exceed scale.max (%d)", ErrInvalid, scale.MinValue(), scale.Max)
	}
	return nil
}
