package secretflow

import (
	"context"
	"maps"
	"path"
	"reflect"
	"slices"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/addons"
	"kuso/server/internal/imagerelease"
	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
)

// state is the project as stored, read as needed while one write is judged.
type state struct {
	ctx         context.Context
	g           *guard
	c           *Caller
	ns, project string
	// over replaces a Secret's data: the write being judged.
	over     map[string]map[string]string
	addons   map[string]*kube.KusoAddon
	envs     []kube.KusoEnvironment
	services []kube.KusoService
	crons    []kube.KusoCron
	proj     *kube.KusoProject
	loaded   bool
}

func newState(ctx context.Context, g *guard, c *Caller, ns, project string) *state {
	return &state{ctx: ctx, g: g, c: c, ns: ns, project: project, over: map[string]map[string]string{}}
}

func (s *state) load() error {
	if s.loaded {
		return nil
	}
	as, err := s.listAddons()
	if err != nil {
		return err
	}
	s.addons = map[string]*kube.KusoAddon{}
	for i := range as {
		s.addons[as[i].Name] = &as[i]
	}
	envs, err := s.g.kc.ListProjectEnvironments(s.ctx, s.ns, s.project)
	if err != nil {
		return err
	}
	for i := range envs {
		if envs[i].Spec.Project == s.project {
			s.envs = append(s.envs, envs[i])
		}
	}
	svcs, err := s.g.kc.ListProjectServices(s.ctx, s.ns, s.project)
	if err != nil {
		return err
	}
	for i := range svcs {
		if svcs[i].Spec.Project == s.project {
			s.services = append(s.services, svcs[i])
		}
	}
	crons, err := s.g.kc.ListProjectCrons(s.ctx, s.ns, s.project)
	if err != nil {
		return err
	}
	for i := range crons {
		if crons[i].Spec.Project == s.project {
			s.crons = append(s.crons, crons[i])
		}
	}
	projs, err := s.g.kc.ListKusoProjects(s.ctx, "")
	if err != nil {
		return err
	}
	for i := range projs {
		if projs[i].Name == s.project {
			s.proj = &projs[i]
		}
	}
	s.loaded = true
	return nil
}

func (s *state) listAddons() ([]kube.KusoAddon, error) {
	key := s.ns + "/" + s.project
	s.c.mu.Lock()
	as, ok := s.c.addons[key]
	s.c.mu.Unlock()
	if ok {
		return as, nil
	}
	as, err := s.g.kc.ListKusoAddonsLive(s.ctx, s.ns, map[string]string{kube.LabelProject: s.project})
	if err != nil {
		return nil, err
	}
	s.c.mu.Lock()
	defer s.c.mu.Unlock()
	if s.c.addons == nil {
		s.c.addons = map[string][]kube.KusoAddon{}
	}
	s.c.addons[key] = as
	return as, nil
}

func (s *state) secretObj(name string) (*corev1.Secret, error) {
	if sec, ok := s.c.cachedSecret(s.ns, name); ok {
		return sec, nil
	}
	sec, err := s.g.cs.CoreV1().Secrets(s.ns).Get(s.ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		sec, err = nil, nil
	}
	if err != nil {
		return nil, err
	}
	s.c.keepSecret(s.ns, name, sec)
	return sec, nil
}

func (s *state) data(name string) (map[string]string, error) {
	if d, ok := s.over[name]; ok {
		return d, nil
	}
	sec, err := s.secretObj(name)
	if err != nil || sec == nil {
		return nil, err
	}
	return secretData(sec), nil
}

func (s *state) mount(name string) ([]Layer, error) {
	data, err := s.data(name)
	if err != nil {
		return nil, err
	}
	var out []Layer
	for _, k := range slices.Sorted(maps.Keys(data)) {
		out = append(out, Layer{Name: k, Value: data[k], Secret: name, Key: k, Mount: true})
	}
	return out, nil
}

func (s *state) vars(vars []kube.KusoEnvVar) ([]Layer, error) {
	var out []Layer
	for _, e := range vars {
		l := Layer{Name: e.Name, Value: e.Value}
		if l.Secret, l.Key = projects.SecretKeyRef(e.ValueFrom); l.Secret != "" {
			data, err := s.data(l.Secret)
			if err != nil {
				return nil, err
			}
			l.Value = data[l.Key]
		}
		out = append(out, l)
	}
	return out, nil
}

// trusted: an address within the project, or anything from the conn Secret
// of a database kuso provisioned. A conn Secret that doesn't exist yet is
// judged when it is written.
func (s *state) trusted(l Layer) bool {
	if cr, ok := strings.CutSuffix(l.Secret, suffixConn); ok {
		if a := s.addons[cr]; a != nil && !external(a) {
			return true
		}
	}
	h := host(l.Value)
	if h == "" {
		return false
	}
	name, rest, dotted := strings.Cut(h, ".")
	if dotted && rest != s.ns && rest != s.ns+".svc" && rest != s.ns+".svc.cluster.local" {
		return false
	}
	for i := range s.envs {
		if s.envs[i].Name == name {
			return true
		}
	}
	for cr, a := range s.addons {
		if rest, ok := strings.CutPrefix(name, cr); ok && (rest == "-pooler" || !external(a) && (rest == "" || slices.Contains(addonHosts, rest))) {
			return true
		}
	}
	for i := range s.services {
		if strings.TrimSuffix(name, "-production") == s.services[i].Name {
			return true
		}
	}
	return false
}

// addonHosts are the Services a chart names after the addon.
var addonHosts = []string{"-rw", "-ro", "-r", "-primary", "-master", "-sentinel", "-haproxy", "-headless", "-pooler"}

func external(a *kube.KusoAddon) bool {
	return a.Spec.External != nil && a.Spec.External.SecretName != ""
}

func envFiles(files []kube.KusoEnvFile) []File {
	var out []File
	for _, f := range files {
		out = append(out, File{Path: f.Path, Content: f.Content, Secret: f.Secret, Key: f.SecretKey})
	}
	return out
}

func specFiles(files []kube.KusoFile) []File {
	var out []File
	for _, f := range files {
		out = append(out, File{Path: f.Path, Content: f.Content, Key: f.SecretKey})
	}
	return out
}

func volumes(vs []kube.KusoVolume) map[string]string {
	out := map[string]string{}
	for _, v := range vs {
		out[v.Name] = v.MountPath
	}
	return out
}

func argv(cmd []string) string {
	if len(cmd) == 0 {
		return ""
	}
	return strings.Join(cmd, "\x00")
}

const fieldPreviewSeed = "previews.seed"

func releaseCmd(r *kube.KusoReleaseSpec) string {
	if r == nil {
		return ""
	}
	return argv(r.Command)
}

// envWorkload is what e runs, with the managed Secrets it may be about to
// mount.
func (s *state) envWorkload(e *kube.KusoEnvironment) (Workload, error) {
	w := Workload{Name: e.Name, Public: e.Spec.PublicEnv, Files: envFiles(e.Spec.Files), Volumes: volumes(e.Spec.Volumes), Code: map[string]string{
		projects.ExecFieldCommand: argv(e.Spec.Command),
		projects.ExecFieldRelease: releaseCmd(e.Spec.Release),
	}}
	for _, m := range e.Spec.EnvFromSecrets {
		ls, err := s.mount(m)
		if err != nil {
			return w, err
		}
		w.Layers = append(w.Layers, ls...)
	}
	ls, err := s.vars(e.Spec.EnvVars)
	w.Layers = append(w.Layers, ls...)
	return w, err
}

// serviceWorkload is svc's own settings over what its environments mount.
func (s *state) serviceWorkload(svc *kube.KusoService) (Workload, error) {
	sp := svc.Spec
	var projRepo *kube.KusoRepoRef
	if s.proj != nil {
		projRepo = s.proj.Spec.DefaultRepo
	}
	repo, branch, dir := effectiveRepo(sp.Repo, projRepo)
	runtime := sp.Runtime
	if runtime == "" {
		runtime = "dockerfile"
	}
	dockerfile := strings.TrimPrefix(strings.TrimSpace(sp.Dockerfile), "./")
	if dockerfile == "Dockerfile" {
		dockerfile = ""
	}
	w := Workload{Name: svc.Name, Public: sp.PublicEnv, Files: specFiles(sp.Files), Volumes: volumes(sp.Volumes), Code: map[string]string{
		projects.ExecFieldRuntime:     runtime,
		projects.ExecFieldRepo:        repo,
		projects.ExecFieldRepoBranch:  branch,
		projects.ExecFieldRepoPath:    dir,
		projects.ExecFieldDockerfile:  dockerfile,
		projects.ExecFieldCommand:     argv(sp.Command),
		projects.ExecFieldRelease:     releaseCmd(sp.Release),
		projects.ExecFieldFromService: sp.FromService,
	}}
	if sp.Repo != nil {
		w.Code[projects.ExecFieldSubmodules] = strings.Join(sp.Repo.PrivateSubmodules, " ")
	}
	if sp.Image != nil && sp.Image.Repository != "" {
		w.Code[projects.ExecFieldImage] = sp.Image.Repository + ":" + sp.Image.Tag
	}
	if sp.Static != nil {
		w.Code[projects.ExecFieldBuildCmd] = sp.Static.BuildCmd
		w.Code[projects.ExecFieldStaticBuilder] = sp.Static.BuilderImage
		w.Code[projects.ExecFieldStaticRuntime] = sp.Static.RuntimeImage
	}
	if sp.Previews != nil {
		w.Code[fieldPreviewSeed] = sp.Previews.Seed
	}
	if sp.Buildpacks != nil {
		w.Code[projects.ExecFieldBuildpackBuilder] = sp.Buildpacks.BuilderImage
		w.Code[projects.ExecFieldBuildpackLife] = sp.Buildpacks.LifecycleImage
	}
	if len(sp.BuildArgs) > 0 {
		var kv []string
		for _, k := range slices.Sorted(maps.Keys(sp.BuildArgs)) {
			kv = append(kv, k+"="+sp.BuildArgs[k])
		}
		w.Code[projects.ExecFieldBuildArgs] = argv(kv)
	}
	mounts := []string{kube.ServiceSecretName(s.project, kube.ServiceShort(s.project, svc.Name))}
	for i := range s.envs {
		e := &s.envs[i]
		if e.Spec.Service != svc.Name {
			continue
		}
		mounts = append(mounts, e.Spec.EnvFromSecrets...)
		// Set on this environment alone, so next to what the service sets.
		own := slices.DeleteFunc(slices.Clone(e.Spec.EnvVars), func(v kube.KusoEnvVar) bool { return !slices.Contains(e.Spec.EnvOverrides, v.Name) })
		ls, err := s.vars(own)
		if err != nil {
			return w, err
		}
		w.Layers = append(w.Layers, ls...)
	}
	for _, a := range sp.SubscribedAddons {
		mounts = append(mounts, addons.ConnSecretName(addons.CRName(s.project, a)))
	}
	sort.Strings(mounts)
	for _, m := range slices.Compact(mounts) {
		ls, err := s.mount(m)
		if err != nil {
			return w, err
		}
		w.Layers = append(w.Layers, ls...)
	}
	ls, err := s.vars(sp.EnvVars)
	if err != nil {
		return w, err
	}
	w.Layers = append(w.Layers, ls...)
	var refs []kube.KusoEnvVar
	for _, key := range sp.SharedEnvKeys {
		for _, name := range kube.SharedSecretNames(s.project) {
			data, err := s.data(name)
			if err != nil {
				return w, err
			}
			if _, ok := data[key]; ok {
				refs = append(refs, kube.KusoEnvVar{Name: key, ValueFrom: map[string]any{"secretKeyRef": map[string]any{"name": name, "key": key}}})
				break
			}
		}
	}
	ls, err = s.vars(refs)
	w.Layers = append(w.Layers, ls...)
	return w, err
}

func (s *state) change(before, after Workload) Change {
	return Change{
		Before: before, After: after, Trusted: s.trusted, Stored: kube.StoredValues(s.ctx),
		Supplied: func(secret, key string) bool { return s.c.hasSupplied(s.ns, secret, key) },
	}
}

// service judges a write of a service's spec.
func (s *state) service(before, after *kube.KusoService) ([]string, error) {
	if err := s.load(); err != nil {
		return nil, err
	}
	aw, err := s.serviceWorkload(after)
	if err != nil {
		return nil, err
	}
	base := &kube.KusoService{ObjectMeta: metav1.ObjectMeta{Name: after.Name}, Spec: kube.KusoServiceSpec{Project: s.project}}
	if before != nil {
		base = before
	} else {
		// A new one picks its own runtime; what it would build is compared
		// with the project's code.
		base.Spec.Runtime = after.Spec.Runtime
	}
	bw, err := s.serviceWorkload(base)
	if err != nil {
		return nil, err
	}
	var from string
	if base.Spec.Image != nil {
		from = base.Spec.Image.Repository
	}
	if img := aw.Code[projects.ExecFieldImage]; img != "" && img != bw.Code[projects.ExecFieldImage] && (s.runsElsewhere(after.Name, img) || after.Spec.Image != nil && s.servedBefore(after.Name, from, *after.Spec.Image)) {
		bw.Code[projects.ExecFieldImage] = img
	}
	fields := Violations(s.change(bw, aw))
	if !productionLabel(after.Labels[kube.LabelEnv]) {
		fields = append(fields, s.freshSharedReads(bw, aw, before != nil && before.Spec.SharedEnvKeys == nil, nil)...)
	}
	return fields, nil
}

// freshSharedReads labels each variable a workload outside production
// starts reading from a shared Secret (kube.SharedSecretNames), which holds
// production's values. One it mounted whole already, or that its service
// subscribes, is no new read, and neither is any with legacy: without
// sharedEnvKeys a workload is given every shared key. Neither are values
// kuso kept and brings back.
func (s *state) freshSharedReads(before, after Workload, legacy bool, subscribed []string) []string {
	if legacy {
		return nil
	}
	if kube.StoredValues(s.ctx) {
		return nil
	}
	had, mounted := map[Layer]bool{}, map[string]bool{}
	for _, l := range before.Layers {
		had[l] = true
		mounted[l.Secret] = mounted[l.Secret] || l.Mount
	}
	var out []string
	for _, l := range after.Layers {
		if had[l] || mounted[l.Secret] || !slices.Contains(kube.SharedSecretNames(s.project), l.Secret) || l.Name == l.Key && slices.Contains(subscribed, l.Key) {
			continue
		}
		f := projects.ExecEnvField(l.Name) + " (it reads " + l.Secret + ", whose values are production's)"
		if !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	return out
}

// runsElsewhere: an environment of the service other than production, or of
// an env group's copy of it, runs image ("repo:tag"). Promoting it moves the
// service's own image along with production's.
func (s *state) runsElsewhere(service, image string) bool {
	return slices.ContainsFunc(s.envs, func(e kube.KusoEnvironment) bool {
		if e.Spec.Service != service && e.Annotations[annEnvGroupSource] != service {
			return false
		}
		return !productionLabel(e.Labels[kube.LabelEnv]) && !addons.IsPreviewEnv(&e) && e.Spec.Kind != "preview" &&
			e.Spec.Image != nil && e.Spec.Image.Repository+":"+e.Spec.Image.Tag == image
	})
}

// servedBefore: service ran img, a tag of repository from, before: one of
// its environments rolled out on it fully, or a recorded change replaced it.
// Going back to it is a rollback, which docs/ROLES.md lets an editor make;
// another repository stays a project admin's. Whether the request may change
// production at all is the production rule's (production.go).
func (s *state) servedBefore(service, from string, img kube.KusoImage) bool {
	if img.Repository == "" || img.Repository != from {
		return false
	}
	if slices.ContainsFunc(s.envs, func(e kube.KusoEnvironment) bool {
		return e.Spec.Service == service && e.Spec.Kind != "preview" && !addons.IsPreviewEnv(&e) && imagerelease.RanLive(&e, img.TagRef())
	}) {
		return true
	}
	return s.c.RanBefore != nil && s.c.RanBefore(s.ctx, s.project, kube.ServiceShort(s.project, service), img)
}

const annEnvGroupSource = "kuso.sislelabs.com/env-group-source-service"

// environment judges a write of an environment's spec. What it takes over
// from its service was judged there.
func (s *state) environment(before, after *kube.KusoEnvironment) ([]string, error) {
	if err := s.load(); err != nil {
		return nil, err
	}
	aw, err := s.envWorkload(after)
	if err != nil {
		return nil, err
	}
	var bw Workload
	if before != nil {
		if bw, err = s.envWorkload(before); err != nil {
			return nil, err
		}
	}
	var svc *kube.KusoService
	for i := range s.services {
		if s.services[i].Name == after.Spec.Service {
			svc = &s.services[i]
		}
	}
	// What the service's other environments already run.
	for i := range s.envs {
		e := &s.envs[i]
		if e.Name == after.Name || e.Spec.Service != after.Spec.Service || addons.IsPreviewEnv(e) {
			continue
		}
		if before == nil || e.Labels[kube.LabelEnv] == "production" {
			ow, err := s.envWorkload(e)
			if err != nil {
				return nil, err
			}
			bw.Layers = append(bw.Layers, ow.Layers...)
		}
	}
	if before == nil {
		bw.Code = map[string]string{}
		bw.Volumes = map[string]string{}
	}
	if svc != nil {
		if before != nil || s.hasEnv(svc.Name, after.Name) {
			ls, err := s.vars(svc.Spec.EnvVars)
			if err != nil {
				return nil, err
			}
			bw.Layers = append(bw.Layers, ls...)
		}
		// The service's own settings are always allowed to reach it.
		inherit := func(field, v string) {
			if aw.Code[field] == v {
				bw.Code[field] = v
			}
		}
		inherit(projects.ExecFieldCommand, argv(svc.Spec.Command))
		inherit(projects.ExecFieldRelease, releaseCmd(svc.Spec.Release))
		inherited := volumes(svc.Spec.Volumes)
		for n, at := range aw.Volumes {
			if inherited[n] != "" && path.Clean(inherited[n]) == path.Clean(at) {
				bw.Volumes[n] = at
			}
		}
		for _, n := range svc.Spec.PublicEnv {
			if slices.Contains(aw.Public, n) {
				bw.Public = append(bw.Public, n)
			}
		}
		if s.filesOf(svc, aw.Files) {
			bw.Files = aw.Files
		}
	}
	fields := Violations(s.change(bw, aw))
	if !productionLabel(after.Labels[kube.LabelEnv]) {
		var subscribed []string
		legacy := before != nil && before.Spec.SharedEnvKeys == nil
		if svc != nil {
			subscribed, legacy = svc.Spec.SharedEnvKeys, legacy || before == nil && svc.Spec.SharedEnvKeys == nil
		}
		fields = append(fields, s.freshSharedReads(bw, aw, legacy, subscribed)...)
	}
	if img := after.Spec.Image; img != nil && img.Repository != "" && !s.runs(before, svc, img.Repository) {
		fields = append(fields, projects.ExecFieldImage)
	}
	return fields, nil
}

func (s *state) hasEnv(service, but string) bool {
	return slices.ContainsFunc(s.envs, func(e kube.KusoEnvironment) bool { return e.Spec.Service == service && e.Name != but })
}

// filesOf: every file is the service's, from one of its managed Secrets.
func (s *state) filesOf(svc *kube.KusoService, files []File) bool {
	for _, f := range files {
		if !slices.ContainsFunc(svc.Spec.Files, func(o kube.KusoFile) bool {
			return o.Path == f.Path && o.SecretKey == f.Key && (f.Key != "" || o.Content == f.Content)
		}) {
			return false
		}
	}
	return true
}

// runs: an environment of the project, or the service, runs repo already.
func (s *state) runs(before *kube.KusoEnvironment, svc *kube.KusoService, repo string) bool {
	if before != nil && before.Spec.Image != nil && before.Spec.Image.Repository == repo {
		return true
	}
	if svc != nil && svc.Spec.Image != nil && svc.Spec.Image.Repository == repo {
		return true
	}
	return slices.ContainsFunc(s.envs, func(e kube.KusoEnvironment) bool {
		return e.Spec.Image != nil && e.Spec.Image.Repository == repo && !addons.IsPreviewEnv(&e)
	})
}

func (s *state) cron(before, after *kube.KusoCron) ([]string, error) {
	if err := s.load(); err != nil {
		return nil, err
	}
	// A project cron runs its own image with none of the project's secrets.
	if after.Spec.Service == "" && len(after.Spec.EnvFromSecrets) == 0 && len(after.Spec.Env) == 0 {
		return nil, nil
	}
	var fields []string
	var had kube.KusoCronSpec
	if before != nil {
		had = before.Spec
	}
	if len(after.Spec.Command) > 0 && !slices.Equal(after.Spec.Command, had.Command) {
		fields = append(fields, projects.ExecFieldCommand)
	}
	if img := after.Spec.Image; img != nil && img.Repository != "" && (had.Image == nil || had.Image.Repository != img.Repository) {
		svc := &kube.KusoService{}
		for i := range s.services {
			if s.services[i].Name == kube.ServiceFQN(s.project, after.Spec.Service) {
				svc = &s.services[i]
			}
		}
		if !s.runs(nil, svc, img.Repository) {
			fields = append(fields, projects.ExecFieldImage)
		}
	}
	return fields, nil
}

// sandbox: every Secret a new sandbox reads is the conn of a database kuso
// made for a non-production environment (which the caller may tunnel to),
// or of a mail catcher.
func (s *state) sandbox(run *kube.KusoRun) ([]string, error) {
	if err := s.load(); err != nil {
		return nil, err
	}
	names := slices.Clone(run.Spec.EnvFromSecrets)
	for _, v := range run.Spec.Env {
		if name, _ := projects.SecretKeyRef(v.ValueFrom); name != "" {
			names = append(names, name)
		} else if v.ValueFrom != nil {
			names = append(names, "valueFrom of "+v.Name)
		}
	}
	for _, n := range names {
		cr, ok := strings.CutSuffix(n, suffixConn)
		if !ok {
			cr, ok = strings.CutSuffix(n, "-readonly")
		}
		a := s.addons[cr]
		switch {
		case !ok || a == nil:
		case a.Spec.Kind == "mailpit":
			continue
		case !external(a) && !productionLabel(a.Labels[kube.LabelEnv]) && a.Spec.UseInstanceAddon == "" && a.Spec.RestoreFrom == nil && !s.productionReads(cr):
			continue
		}
		return []string{"sandbox secrets (" + n + ")"}, nil
	}
	return nil, nil
}

// productionReads: a production environment mounts or references the
// addon's credentials.
func (s *state) productionReads(addon string) bool {
	for i := range s.envs {
		e := &s.envs[i]
		if !productionLabel(e.Labels[kube.LabelEnv]) {
			continue
		}
		for _, n := range e.Spec.EnvFromSecrets {
			if n == addon+suffixConn || n == addon+"-readonly" {
				return true
			}
		}
		for _, v := range e.Spec.EnvVars {
			if n, _ := projects.SecretKeyRef(v.ValueFrom); n == addon+suffixConn || n == addon+"-readonly" {
				return true
			}
		}
	}
	return false
}

func addonViolations(before, after *kube.KusoAddon) []string {
	var had kube.KusoAddonSpec
	if before != nil {
		had = before.Spec
	}
	var out []string
	adopts := after.Spec.External != nil && after.Spec.External.SecretName != "" && !strings.HasSuffix(after.Spec.External.SecretName, suffixExternal)
	if addons.PoolerTarget(after.Spec.Pooler) != addons.PoolerTarget(had.Pooler) && (before != nil || adopts) {
		out = append(out, "pooler host")
	}
	if before == nil {
		return out
	}
	if !reflect.DeepEqual(had.External, after.Spec.External) {
		out = append(out, "external")
	}
	if !reflect.DeepEqual(had.PasswordSecret, after.Spec.PasswordSecret) {
		out = append(out, "passwordSecret")
	}
	if backupImage(had.Backup) != backupImage(after.Spec.Backup) {
		out = append(out, "backup.image")
	}
	if had.UseInstanceAddon != after.Spec.UseInstanceAddon {
		out = append(out, "useInstanceAddon")
	}
	return out
}

func backupImage(b *kube.KusoBackup) string {
	if b == nil {
		return ""
	}
	return b.Image
}

// secret judges new values of a Secret for everything that reads it, or that
// an editor can have read it.
func (s *state) secret(sec *corev1.Secret, before, after map[string]string, changed map[string]bool) ([]string, error) {
	if err := s.load(); err != nil {
		return nil, err
	}
	name := sec.Name
	cr, conn := strings.CutSuffix(name, suffixConn)
	if conn {
		if a := s.addons[cr]; a != nil && !external(a) {
			return nil, nil // the server writes it
		}
	}
	// What a mirrored conn Secret got from its source was judged there.
	writes := name
	if src := sec.Labels["kuso.sislelabs.com/external-source"]; conn && src != "" {
		from, err := s.data(src)
		if err != nil {
			return nil, err
		}
		mirrored := true
		for k := range changed {
			if from[k] != after[k] && !(k == "DIRECT_URL" && after[k] == from["DATABASE_URL"]) && !strings.HasPrefix(k, "POOLER_") {
				mirrored = false
			}
		}
		if mirrored {
			writes = ""
		}
	}
	bare := Workload{Name: name}
	works := []Workload{bare}
	mountsIt := []bool{true}
	add := func(w Workload, force bool) {
		works, mountsIt = append(works, w), append(mountsIt, force)
	}
	// Anything may be subscribed to a conn Secret.
	every := conn || strings.HasSuffix(name, suffixExternal)
	s.over[name] = before
	for i := range s.services {
		w, err := s.serviceWorkload(&s.services[i])
		if err != nil {
			return nil, err
		}
		own := name == kube.ServiceSecretName(s.project, kube.ServiceShort(s.project, s.services[i].Name))
		add(w, every || own)
	}
	for i := range s.envs {
		w, err := s.envWorkload(&s.envs[i])
		if err != nil {
			return nil, err
		}
		add(w, every)
	}
	for i := range s.crons {
		w := Workload{Name: s.crons[i].Name}
		var err error
		if w.Layers, err = s.vars(runEnv(s.crons[i].Spec.Env)); err != nil {
			return nil, err
		}
		add(w, false)
	}
	s.over[name] = after
	var out []string
	for i, w := range works {
		aw := w
		aw.Layers = nil
		uses := mountsIt[i]
		for _, l := range w.Layers {
			if l.Secret == name {
				uses = uses || l.Mount
				if l.Mount {
					continue
				}
				l.Value = after[l.Key]
			}
			aw.Layers = append(aw.Layers, l)
		}
		bw := w
		if uses {
			ls, err := s.mount(name)
			if err != nil {
				return nil, err
			}
			aw.Layers = append(aw.Layers, ls...)
			// Keys that did not change are judged when it is mounted.
			bw.Layers = slices.Clone(bw.Layers)
			for _, l := range ls {
				if !changed[l.Key] {
					bw.Layers = append(bw.Layers, l)
				}
			}
		}
		ch := s.change(bw, aw)
		ch.Writes = writes
		out = append(out, Violations(ch)...)
	}
	if s.filesFrom(name, changed) {
		out = append(out, projects.ExecFieldFiles)
	}
	sort.Strings(out)
	return slices.Compact(out), nil
}

// filesFrom: a mounted file takes its content from a changed key of name.
func (s *state) filesFrom(name string, changed map[string]bool) bool {
	for i := range s.envs {
		for _, f := range s.envs[i].Spec.Files {
			if f.Secret == name && changed[f.SecretKey] {
				return true
			}
		}
	}
	for i := range s.services {
		svc := &s.services[i]
		short := kube.ServiceShort(s.project, svc.Name)
		sources := []string{kube.ServiceSecretName(s.project, short)}
		for j := range s.envs {
			if s.envs[j].Spec.Service != svc.Name {
				continue
			}
			if _, listed := s.envs[j].Annotations[kube.AnnManagedSecrets]; listed {
				sources = append(sources, kube.EnvOwnSecrets(s.project, &s.envs[j])...)
			} else if scope := s.envs[j].Labels[kube.LabelEnv]; scope != "" {
				sources = append(sources, kube.EnvScopeSecretName(s.project, short, scope))
			}
		}
		if !slices.Contains(sources, name) {
			continue
		}
		for _, f := range svc.Spec.Files {
			if f.SecretKey != "" && changed[f.SecretKey] {
				return true
			}
		}
	}
	return false
}

func runEnv(env []kube.KusoRunEnv) []kube.KusoEnvVar {
	var out []kube.KusoEnvVar
	for _, e := range env {
		out = append(out, kube.KusoEnvVar{Name: e.Name, Value: e.Value, ValueFrom: e.ValueFrom})
	}
	return out
}
