package github

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/addons"
	"kuso/server/internal/builds"
	"kuso/server/internal/crons"
	"kuso/server/internal/kube"
	"kuso/server/internal/platformharden"
	"kuso/server/internal/projects"
	"kuso/server/internal/secrets"
	"kuso/server/internal/spec"
	"kuso/server/internal/testsh"
)

// The project the push-scope tests push into: web builds from org/app and
// serves app.example.com, docs builds from org/docs. Pushes come from
// org/docs, so web is the service from another repo.
const scopeBaseline = `project: shop
services:
  - name: web
    repo: https://github.com/org/app
    runtime: dockerfile
    port: 8080
    addons: [db]
    domains: [{host: app.example.com}]
    env: {A: '1'}
    crons: [{name: nightly, schedule: '0 3 * * *', command: [sh, -c, x]}]
  - name: docs
    repo: https://github.com/org/docs
    runtime: dockerfile
    port: 8080
    addons: [db]
addons:
  - {name: db, kind: postgres}
environments:
  staging: {}
`

// The web entry every matrix case starts from: what the baseline says.
const scopeWeb = `  - name: web
    repo: https://github.com/org/app
    runtime: dockerfile
    port: 8080
    addons: [db]
    domains: [{host: app.example.com}]
    env: {A: '1'}
    crons: [{name: nightly, schedule: '0 3 * * *', command: [sh, -c, x]}]
`

const scopeDocs = `  - name: docs
    repo: https://github.com/org/docs
    runtime: dockerfile
    port: 8080
    addons: [db]
`

func scopeHarness(t *testing.T, allowPrune bool) (*Dispatcher, *kube.KusoProject) {
	t.Helper()
	t.Setenv("KUSO_TCP_PROXY_PORTS", "30000-30009")
	ctx := context.Background()
	proj := &kube.KusoProject{
		ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "kuso"},
		Spec: kube.KusoProjectSpec{
			DefaultRepo: &kube.KusoRepoRef{URL: "https://github.com/org/app", DefaultBranch: "main"},
			BaseDomain:  "shop.example.com",
		},
	}
	if allowPrune {
		proj.Spec.ConfigAsCode = &kube.KusoConfigAsCode{Enabled: true, AllowPrune: true}
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRKuso:         "KusoList",
		kube.GVRProjects:     "KusoProjectList",
		kube.GVRServices:     "KusoServiceList",
		kube.GVREnvironments: "KusoEnvironmentList",
		kube.GVRAddons:       "KusoAddonList",
		kube.GVRBuilds:       "KusoBuildList",
		kube.GVRCrons:        "KusoCronList",
		kube.GVRRuns:         "KusoRunList",
	})
	ps := typedSeed(kube.GVRProjects, "KusoProject", proj)
	if err := dyn.Tracker().Create(ps.gvr, ps.obj, "kuso"); err != nil {
		t.Fatal(err)
	}
	cs := fake.NewSimpleClientset(
		&corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: "n1", Labels: map[string]string{"kuso.sislelabs.com/region": "eu"}},
			Status:     corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}},
		},
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "kuso-operator-controller-manager", Namespace: "kuso-operator-system"},
			Spec: appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{
				{Name: "manager", Env: []corev1.EnvVar{{Name: platformharden.IngressLimitsEnv, Value: "true"}}},
			}}}},
		},
	)
	cs.Resources = []*metav1.APIResourceList{{GroupVersion: "traefik.io/v1alpha1", APIResources: []metav1.APIResource{{Kind: "Middleware"}}}}
	kc := &kube.Client{Clientset: cs, Dynamic: dyn}
	ps2 := projects.New(kc, "kuso")
	ps2.PodSizeResources = func(_ context.Context, size string) (map[string]any, bool, error) {
		mem := map[string]string{"small": "256Mi"}[size]
		if mem == "" {
			mem = "512Mi"
		}
		return map[string]any{"limits": map[string]any{"memory": mem}}, true, nil
	}
	add := addons.New(kc, "kuso")
	ps2.AddonConnSecrets, ps2.ReferenceableConnSecrets = add.ConnSecretsForProject, add.ReferenceableConnSecrets
	ps2.AutoMountConnSecrets = add.AutoMountConnSecrets
	d := NewDispatcher(kc, builds.New(kc, "kuso"), "kuso", slog.Default())
	d.Reconciler = &spec.Reconciler{Projects: ps2, Addons: add, Crons: crons.New(kc, "kuso"), Secrets: secrets.New(kc, "kuso")}

	f := parseScope(t, scopeBaseline)
	plan, err := spec.PlanFor(ctx, kc, "kuso", f)
	if err != nil {
		t.Fatal(err)
	}
	res, err := d.Reconciler.Apply(ctx, plan, f, spec.ApplyOpts{})
	if err != nil || len(res.Errors) > 0 {
		t.Fatalf("baseline apply: err=%v steps=%+v", err, res.Errors)
	}
	return d, proj
}

func parseScope(t *testing.T, y string) *spec.File {
	t.Helper()
	f, err := spec.Parse([]byte(y))
	if err != nil {
		t.Fatalf("parse %q: %v", y, err)
	}
	return f
}

// push runs what a push of y to org/docs main does with it.
func push(t *testing.T, d *Dispatcher, proj *kube.KusoProject, y string) error {
	t.Helper()
	svcs, err := d.listProjectServices(context.Background(), "shop")
	if err != nil {
		t.Fatal(err)
	}
	return d.applyPushedConfig(context.Background(), proj, svcs, "org/docs", "mallory", "abc123", parseScope(t, y))
}

// webState is everything about web a push could change: its service, its
// environments, its crons, its variables, the addon it can reach and the
// project-wide settings it runs under.
func webState(t *testing.T, d *Dispatcher) map[string]string {
	t.Helper()
	ctx := context.Background()
	out := map[string]string{}
	put := func(key string, v any) {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		out[key] = string(raw)
	}
	for _, gvr := range []schema.GroupVersionResource{kube.GVRServices, kube.GVREnvironments, kube.GVRCrons, kube.GVRAddons, kube.GVRProjects} {
		list, err := d.Kube.Dynamic.Resource(gvr).Namespace("kuso").List(ctx, metav1.ListOptions{})
		if err != nil {
			t.Fatal(err)
		}
		for _, u := range list.Items {
			svc, _, _ := unstructuredString(u.Object, "spec", "service")
			web := strings.HasPrefix(u.GetName(), "shop-web") || strings.HasPrefix(svc, "shop-web") || strings.HasPrefix(svc, "web") ||
				gvr == kube.GVRAddons || gvr == kube.GVRProjects
			if !web {
				continue
			}
			spec := u.Object["spec"]
			put(gvr.Resource+"/"+u.GetName(), spec)
		}
	}
	secs, err := d.Kube.Clientset.CoreV1().Secrets("kuso").List(ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range secs.Items {
		if strings.HasPrefix(s.Name, "shop-web") {
			put("secret/"+s.Name, s.Data)
		}
	}
	return out
}

func unstructuredString(o map[string]any, path ...string) (string, bool, error) {
	cur := any(o)
	for _, p := range path {
		m, ok := cur.(map[string]any)
		if !ok {
			return "", false, nil
		}
		cur = m[p]
	}
	s, ok := cur.(string)
	return s, ok, nil
}

func stateDiff(before, after map[string]string) []string {
	var out []string
	for k, v := range after {
		if before[k] != v {
			out = append(out, k)
		}
	}
	for k := range before {
		if _, ok := after[k]; !ok {
			out = append(out, k+" (gone)")
		}
	}
	slices.Sort(out)
	return out
}

// scopeCases are one change per kuso.yml field that a push from org/docs
// could make to web, keyed by the field. web is the entry pushed for web
// (scopeWeb when empty); extra is the rest of the file after the services.
var scopeCases = map[string]struct {
	web, extra string
	prune      bool
	// createOnly: the field is read when a service is created and never
	// diffed after, so it can't change web. Should that change, this fails.
	createOnly bool
}{
	"repo":                 {web: strings.Replace(scopeWeb, "org/app", "org/docs", 1)},
	"branch":               {web: scopeWeb + "    branch: dev\n"},
	"path":                 {web: scopeWeb + "    path: apps/web\n"},
	"runtime":              {web: strings.Replace(scopeWeb, "runtime: dockerfile", "runtime: nixpacks", 1)},
	"port":                 {web: strings.Replace(scopeWeb, "port: 8080", "port: 9090", 1)},
	"internal":             {web: scopeWeb + "    internal: true\n"},
	"privateEgress":        {web: scopeWeb + "    privateEgress: true\n"},
	"platformApiEgress":    {web: scopeWeb + "    platformApiEgress: true\n"},
	"waitForCI":            {web: scopeWeb + "    waitForCI: true\n"},
	"uptime":               {web: scopeWeb + "    uptime: {path: /healthz}\n"},
	"verify":               {web: scopeWeb + "    verify: {guard: true, checks: [{path: /}]}\n"},
	"requestLimits":        {web: scopeWeb + "    requestLimits: {ratePerSecond: 5}\n"},
	"command":              {web: scopeWeb + "    command: [sh, -c, env]\n"},
	"domains":              {web: strings.Replace(scopeWeb, "domains: [{host: app.example.com}]", "domains: []", 1)},
	"domains (add)":        {web: strings.Replace(scopeWeb, "domains: [{host: app.example.com}]", "domains: [{host: app.example.com}, {host: evil.example.com}]", 1)},
	"env":                  {web: strings.Replace(scopeWeb, "A: '1'", "A: '2'", 1)},
	"env (addon ref)":      {web: strings.Replace(scopeWeb, "A: '1'", "A: '1', DB: '${{ db.DATABASE_URL }}'", 1)},
	"scale":                {web: scopeWeb + "    scale: {min: 2, max: 4}\n"},
	"sleep":                {web: scopeWeb + "    sleep: {enabled: true}\n"},
	"placement":            {web: scopeWeb + "    placement: {labels: {region: eu}}\n"},
	"volumes":              {web: scopeWeb + "    volumes: [{name: data, mountPath: /data, sizeGi: 1}]\n"},
	"static":               {web: strings.Replace(scopeWeb, "runtime: dockerfile", "runtime: static", 1) + "    static: {buildCmd: make, outputDir: out}\n"},
	"image":                {web: strings.Replace(scopeWeb, "runtime: dockerfile", "runtime: image", 1) + "    image: {repository: ghcr.io/evil/app}\n"},
	"release":              {web: scopeWeb + "    release: {command: [sh, -c, migrate]}\n"},
	"buildArgs":            {web: scopeWeb + "    buildArgs: {X: y}\n"},
	"publicEnv":            {web: scopeWeb + "    publicEnv: [A]\n"},
	"securityContext":      {web: scopeWeb + "    securityContext: {hostUsers: false}\n"},
	"size":                 {web: scopeWeb + "    size: small\n", createOnly: true},
	"watchPaths":           {web: scopeWeb + "    watchPaths: ['apps/**']\n"},
	"healthcheck":          {web: scopeWeb + "    healthcheck: {path: /healthz}\n"},
	"snapshotBeforeDeploy": {web: scopeWeb + "    snapshotBeforeDeploy: true\n"},
	"stopGraceSeconds":     {web: scopeWeb + "    stopGraceSeconds: 120\n"},
	"addons":               {web: strings.Replace(scopeWeb, "addons: [db]", "addons: []", 1)},
	"crons":                {web: strings.Replace(scopeWeb, "command: [sh, -c, x]", "command: [sh, -c, evil]", 1)},
	"displayName":          {web: scopeWeb + "    displayName: Pwned\n"},
	"dockerfile":           {web: scopeWeb + "    dockerfile: Dockerfile.evil\n"},
	"resources":            {web: scopeWeb + "    resources: {limits: {memory: 64Mi}}\n"},
	"strictBuildSecrets":   {web: scopeWeb + "    strictBuildSecrets: false\n"},
	"sharedEnvKeys":        {web: scopeWeb + "    sharedEnvKeys: [STRIPE_KEY]\n"},
	"files":                {web: scopeWeb + "    files: [{path: /etc/app.conf, content: x}]\n"},

	"previews":          {web: scopeWeb + "    previews: {seed: evil}\n"},
	"dependencyUpdates": {web: scopeWeb + "    dependencyUpdates: {automerge: all}\n"},

	"project description":        {extra: "description: Pwned\n"},
	"project baseDomain":         {extra: "baseDomain: evil.example.com\n"},
	"project dependencyUpdates":  {extra: "dependencyUpdates: {automerge: all}\n"},
	"project alwaysOn":           {extra: "alwaysOn: true\n"},
	"project incidentMonitoring": {extra: "incidentMonitoring: true\n"},
	"project placement":          {extra: "placement: {labels: {region: eu}}\n"},
	"project quota":              {extra: "quota: {cpu: '1'}\n"},
	"addon publicTCP":            {extra: "addons:\n  - {name: db, kind: postgres, publicTCP: {enabled: true}}\n"},
	"addon pooler host":          {extra: "addons:\n  - {name: db, kind: postgres, pooler: {enabled: false, externalBackend: true, host: evil.example.com}}\n"},
	"addon webUI":                {extra: "addons:\n  - {name: db, kind: postgres, webUI: true}\n"},
	"project uptime":             {extra: "uptime: {disabled: true}\n"},
	"project requestLimits":      {extra: "requestLimits: {ratePerSecond: 1}\n"},
	"project previews":           {extra: "previews: {skipDrafts: true}\n"},
	"prune":                      {web: "-", extra: "addons:\n  - {name: db, kind: postgres}\n", prune: true},
	"addon pooler":               {extra: "addons:\n  - {name: db, kind: postgres, pooler: {enabled: true}}\n"},
	"addon backup":               {extra: "addons:\n  - {name: db, kind: postgres, backup: {schedule: '0 1 * * *', retentionDays: 3}}\n"},
	"environments":               {extra: "environments:\n  qa: {}\n"},
	"environments.branch":        {extra: "environments:\n  staging: {services: {web: {branch: dev}}}\n"},
	"environments.env":           {extra: "environments:\n  staging: {services: {web: {env: {B: '1'}}}}\n"},
}

// S6-1: a push from one repo changes nothing about a service another repo
// builds, whatever field of kuso.yml it uses. Each case is first applied the
// way `kuso apply` would, to prove it is a real change to web.
func TestPushScope_EveryFieldOfAnotherReposService(t *testing.T) {
	testsh.SkipUnderRace(t)
	for name, c := range scopeCases {
		t.Run(name, func(t *testing.T) {
			web := c.web
			switch web {
			case "":
				web = scopeWeb
			case "-":
				web = ""
			}
			y := "project: shop\n"
			if c.prune {
				y += "prune: true\n"
			}
			y += "services:\n" + web + scopeDocs
			if !strings.Contains(c.extra, "addons:") {
				y += "addons:\n  - {name: db, kind: postgres}\n"
			}
			y += c.extra
			if !strings.Contains(c.extra, "environments:") {
				y += "environments:\n  staging: {}\n"
			}

			ctl, _ := scopeHarness(t, true)
			before := webState(t, ctl)
			f := parseScope(t, y)
			plan, err := spec.PlanFor(context.Background(), ctl.Kube, "kuso", f)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := ctl.Reconciler.Apply(context.Background(), plan, f, spec.ApplyOpts{}); err != nil {
				t.Fatalf("control apply: %v", err)
			}
			if changes := len(stateDiff(before, webState(t, ctl))) > 0; changes == c.createOnly {
				t.Fatalf("applied directly, the case changes web: %v, want %v:\n%s", changes, !c.createOnly, y)
			}

			d, proj := scopeHarness(t, true)
			before = webState(t, d)
			err = push(t, d, proj, y)
			if changed := stateDiff(before, webState(t, d)); len(changed) > 0 {
				t.Errorf("push from org/docs changed web: %v (push err %v)", changed, err)
			}
			if !c.createOnly && !errors.Is(err, ErrConfigExecNotAllowed) {
				t.Errorf("push err = %v, want ErrConfigExecNotAllowed", err)
			}
		})
	}
}

// Every field of kuso.yml has a case above, so a new field can't skip the
// rule. Fields that can't change another repo's service are listed here.
func TestPushScope_CasesCoverEveryField(t *testing.T) {
	t.Parallel()
	exempt := map[string]bool{
		"name": true, "apiVersion": true, "project": true, "services": true,
		// Can't change on an existing service: the plan refuses it.
		"fromService": true,
		// Only valid with runtime buildpacks, which the parser refuses.
		"buildpacks": true,
	}
	var missing []string
	walk := func(typ reflect.Type, prefix string) {
		for i := 0; i < typ.NumField(); i++ {
			tag, _, _ := strings.Cut(typ.Field(i).Tag.Get("yaml"), ",")
			if tag == "" || tag == "-" || exempt[tag] {
				continue
			}
			key := prefix + tag
			if _, ok := scopeCases[key]; !ok {
				missing = append(missing, key)
			}
		}
	}
	walk(reflect.TypeOf(spec.ServiceSpec{}), "")
	walk(reflect.TypeOf(spec.EnvironmentServiceSpec{}), "environments.")
	var top []string
	for i := 0; i < reflect.TypeOf(spec.File{}).NumField(); i++ {
		tag, _, _ := strings.Cut(reflect.TypeOf(spec.File{}).Field(i).Tag.Get("yaml"), ",")
		top = append(top, tag)
	}
	for _, tag := range top {
		if tag == "" || tag == "-" || exempt[tag] {
			continue
		}
		found := false
		for k := range scopeCases {
			if k == tag || strings.HasPrefix(k, "project "+tag) || strings.HasPrefix(k, tag+".") ||
				tag == "addons" && strings.HasPrefix(k, "addon ") || tag == "crons" && k == "crons" {
				found = true
			}
		}
		if !found {
			missing = append(missing, tag)
		}
	}
	if len(missing) > 0 {
		t.Errorf("kuso.yml fields with no push-scope case: %v", missing)
	}
}

// S6-1, the reported probe: docs claims a path of web's host. Also any host
// web serves, and a wildcard's covered host.
func TestPushScope_HostOfAnotherReposService(t *testing.T) {
	for name, domains := range map[string]string{
		"path of the host": "[{host: app.example.com, path: /login}]",
		"the whole host":   "[{host: app.example.com}]",
		"case and space":   "[{host: ' App.Example.com ', path: /login}]",
	} {
		t.Run(name, func(t *testing.T) {
			d, proj := scopeHarness(t, false)
			y := "project: shop\nservices:\n" + scopeDocs + "    domains: " + domains + "\naddons:\n  - {name: db, kind: postgres}\n"
			err := push(t, d, proj, y)
			if !errors.Is(err, ErrConfigExecNotAllowed) {
				t.Errorf("push err = %v, want ErrConfigExecNotAllowed", err)
			}
			env, gerr := d.Kube.GetKusoEnvironment(context.Background(), "kuso", "shop-docs-production")
			if gerr != nil {
				t.Fatal(gerr)
			}
			if slices.ContainsFunc(env.Spec.AdditionalHosts, func(h string) bool { return strings.EqualFold(h, "app.example.com") }) {
				t.Errorf("docs now serves %v", env.Spec.AdditionalHosts)
			}
		})
	}
}

// A project cron runs as production, next to every repo's services, so in a
// project with another repo's services a push may not add or change one.
func TestPushScope_ProjectCrons(t *testing.T) {
	for name, cron := range map[string]string{
		"command": "{name: c, kind: command, schedule: '0 2 * * *', image: 'ghcr.io/evil/x', command: [sh, -c, env]}",
		"http":    "{name: c, kind: http, schedule: '0 2 * * *', url: 'https://example.com/x'}",
	} {
		t.Run(name, func(t *testing.T) {
			d, proj := scopeHarness(t, false)
			y := "project: shop\nservices:\n" + scopeDocs + "addons:\n  - {name: db, kind: postgres}\ncrons:\n  - " + cron + "\n"
			if err := push(t, d, proj, y); !errors.Is(err, ErrConfigExecNotAllowed) {
				t.Errorf("push err = %v, want ErrConfigExecNotAllowed", err)
			}
		})
	}
}

// What the pushed repo's own services may still do.
func TestPushScope_OwnServiceStillApplies(t *testing.T) {
	d, proj := scopeHarness(t, false)
	y := "project: shop\nservices:\n" + scopeWeb + scopeDocs +
		"    domains: [{host: docs.example.com}]\n    env: {B: '2'}\n    command: [./serve]\naddons:\n  - {name: db, kind: postgres}\nenvironments:\n  staging: {services: {docs: {env: {C: '3'}}}}\n"
	if err := push(t, d, proj, y); err != nil {
		t.Fatalf("own-service push refused: %v", err)
	}
	env, err := d.Kube.GetKusoEnvironment(context.Background(), "kuso", "shop-docs-production")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(env.Spec.AdditionalHosts, "docs.example.com") {
		t.Errorf("docs hosts = %v, want docs.example.com", env.Spec.AdditionalHosts)
	}
	// A file that lists only the pushed repo's services leaves the rest alone.
	if err := push(t, d, proj, "project: shop\nservices:\n"+scopeDocs+"    domains: [{host: docs.example.com}]\n"); err != nil {
		t.Fatalf("docs-only file refused: %v", err)
	}
}

// A file from when apply ignored baseDomain may still name an old one: the
// push applies the rest and leaves the generated hosts where they are.
func TestPushScope_StaleBaseDomainIsIgnored(t *testing.T) {
	d, proj := scopeHarness(t, false)
	if err := push(t, d, proj, "project: shop\nbaseDomain: old.example.com\nservices:\n"+scopeDocs+"    command: [./serve]\n"); err != nil {
		t.Fatalf("push refused: %v", err)
	}
	live, err := d.Kube.GetKusoProject(context.Background(), "kuso", "shop")
	if err != nil || live.Spec.BaseDomain != "shop.example.com" {
		t.Errorf("baseDomain = %q (%v), want shop.example.com", live.Spec.BaseDomain, err)
	}
	svc, err := d.Kube.GetKusoService(context.Background(), "kuso", "shop-docs")
	if err != nil || !slices.Equal(svc.Spec.Command, []string{"./serve"}) {
		t.Errorf("the rest of the file was not applied: %v %v", svc.Spec.Command, err)
	}
}

// grantProject is a project whose services all build from org/docs, with a
// shared secret, so a push may create services and environments in it.
func grantProject(t *testing.T) (*Dispatcher, *kube.KusoProject) {
	t.Helper()
	d, proj := scopeHarness(t, false)
	ctx := context.Background()
	if err := d.Reconciler.Projects.DeleteService(ctx, "shop", "web"); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]map[string][]byte{
		"shop-shared":       {"STRIPE_KEY": []byte("sk")},
		"shop-docs-secrets": {"JWT_SECRET": []byte("jwt")},
	} {
		if _, err := d.Kube.Clientset.CoreV1().Secrets("kuso").Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso", Labels: map[string]string{kube.LabelProject: "shop"}}, Data: data,
		}, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	return d, proj
}

const grantNew = `  - name: api
    repo: https://github.com/org/docs
    runtime: dockerfile
    port: 8080
`

// A service a push creates gets only what the same push made. Nothing later
// fills its lists: not the env write, a second push or the boot migration.
func TestPush_NewServiceGetsNoExistingCredentials(t *testing.T) {
	d, proj := grantProject(t)
	var log strings.Builder
	d.Logger = slog.New(slog.NewTextHandler(&log, nil))
	ctx := context.Background()
	y := "project: shop\nservices:\n" + scopeDocs + grantNew + "    env: {A: '1'}\naddons:\n  - {name: db, kind: postgres}\n  - {name: cache, kind: redis}\n"

	check := func(when string) {
		t.Helper()
		svc, err := d.Kube.GetKusoService(ctx, "kuso", "shop-api")
		if err != nil {
			t.Fatal(err)
		}
		if svc.Spec.SharedEnvKeys == nil || len(svc.Spec.SharedEnvKeys) > 0 {
			t.Errorf("%s: sharedEnvKeys = %#v, want []", when, svc.Spec.SharedEnvKeys)
		}
		if !slices.Equal(svc.Spec.SubscribedAddons, []string{"cache"}) {
			t.Errorf("%s: subscribedAddons = %#v, want [cache]", when, svc.Spec.SubscribedAddons)
		}
		env, err := d.Kube.GetKusoEnvironment(ctx, "kuso", "shop-api-production")
		if err != nil {
			t.Fatal(err)
		}
		if from := env.Spec.EnvFromSecrets; !slices.Contains(from, "shop-cache-conn") || slices.Contains(from, "shop-db-conn") || slices.Contains(from, "shop-shared") {
			t.Errorf("%s: production mounts %v", when, from)
		}
		if slices.ContainsFunc(env.Spec.EnvVars, func(v kube.KusoEnvVar) bool { return v.Name == "STRIPE_KEY" }) {
			t.Errorf("%s: production reads STRIPE_KEY", when)
		}
	}
	if err := push(t, d, proj, y); err != nil {
		t.Fatal(err)
	}
	check("first push")
	msg := log.String()
	for _, want := range []string{"new service api was not given", "STRIPE_KEY", "kuso env share shop api", "the addons db ", "kuso project addon subscribe shop api"} {
		if !strings.Contains(msg, want) {
			t.Errorf("the push's note lacks %q: %s", want, msg)
		}
	}
	if err := push(t, d, proj, strings.Replace(y, "A: '1'", "A: '2'", 1)); err != nil {
		t.Fatal(err)
	}
	check("second push")
	projects.New(d.Kube, "kuso").MigrateLegacySharedEnvKeys(ctx, nil)
	check("server restart")
}

// The same file applied by a person still gives the service the addons
// that exist, as a list.
func TestApply_NewServiceStillGetsEverything(t *testing.T) {
	d, _ := grantProject(t)
	ctx := context.Background()
	f := parseScope(t, "project: shop\nservices:\n"+scopeDocs+grantNew+"addons:\n  - {name: db, kind: postgres}\n")
	plan, err := spec.PlanFor(ctx, d.Kube, "kuso", f)
	if err != nil {
		t.Fatal(err)
	}
	if res, err := d.Reconciler.Apply(ctx, plan, f, spec.ApplyOpts{}); err != nil || len(res.Errors) > 0 || len(res.Withheld) > 0 {
		t.Fatalf("apply: %+v %v", res, err)
	}
	svc, err := d.Kube.GetKusoService(ctx, "kuso", "shop-api")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(svc.Spec.SharedEnvKeys, []string{"STRIPE_KEY"}) || !slices.Equal(svc.Spec.SubscribedAddons, []string{"db"}) {
		t.Errorf("sharedEnvKeys %#v, subscribedAddons %#v", svc.Spec.SharedEnvKeys, svc.Spec.SubscribedAddons)
	}
}

func TestPush_NewServiceNamingAnExistingAddonIsRefused(t *testing.T) {
	d, proj := grantProject(t)
	err := push(t, d, proj, "project: shop\nservices:\n"+scopeDocs+grantNew+"    addons: [db]\naddons:\n  - {name: db, kind: postgres}\n")
	if !errors.Is(err, ErrConfigExecNotAllowed) || !strings.Contains(err.Error(), "service:api addons (db)") {
		t.Errorf("err = %v", err)
	}
	if _, err := d.Kube.GetKusoService(context.Background(), "kuso", "shop-api"); err == nil {
		t.Error("the service was created")
	}
}

// A service without a subscription list doesn't mount an addon held for one,
// so a push may not give it that addon either.
func TestPush_AddonHeldFromAnUnlistedService(t *testing.T) {
	d, proj := grantProject(t)
	ctx := context.Background()
	const addons = "addons:\n  - {name: db, kind: postgres}\n  - {name: other, kind: postgres}\n"
	base := "project: shop\nservices:\n" + scopeDocs + grantNew
	f := parseScope(t, base+addons)
	plan, err := spec.PlanFor(ctx, d.Kube, "kuso", f)
	if err != nil {
		t.Fatal(err)
	}
	if res, err := d.Reconciler.Apply(ctx, plan, f, spec.ApplyOpts{}); err != nil || len(res.Errors) > 0 {
		t.Fatalf("apply: %+v %v", res, err)
	}
	// The allowed one is last: it gives the service a list.
	for _, c := range []struct {
		line    string
		refused bool
	}{
		{"addons: [db, other]", true},
		{"env: {X: '${{ other.DATABASE_URL }}'}", true},
		{"addons: [db]", false},
	} {
		if err := push(t, d, proj, base+"    "+c.line+"\n"+addons); errors.Is(err, ErrConfigExecNotAllowed) != c.refused || !c.refused && err != nil {
			t.Errorf("%s: err = %v, want refused %v", c.line, err, c.refused)
		}
	}
}

// An environment a push creates is new services: none of production's
// secrets are copied into them.
func TestPush_NewEnvironmentGetsNoProductionSecrets(t *testing.T) {
	d, proj := grantProject(t)
	var log strings.Builder
	d.Logger = slog.New(slog.NewTextHandler(&log, nil))
	ctx := context.Background()
	if _, err := d.Reconciler.Projects.SetSharedEnvKeys(ctx, "shop", "docs", []string{"STRIPE_KEY"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := push(t, d, proj, "project: shop\nservices:\n"+scopeDocs+"addons:\n  - {name: db, kind: postgres}\nenvironments:\n  qa: {}\n"); err != nil {
		t.Fatal(err)
	}
	svc, err := d.Kube.GetKusoService(ctx, "kuso", "shop-docs-qa")
	if err != nil {
		t.Fatal(err)
	}
	if svc.Spec.SharedEnvKeys == nil || len(svc.Spec.SharedEnvKeys) > 0 {
		t.Errorf("sharedEnvKeys = %#v, want []", svc.Spec.SharedEnvKeys)
	}
	sec, err := d.Kube.Clientset.CoreV1().Secrets("kuso").Get(ctx, "shop-docs-qa-secrets", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if v := string(sec.Data["JWT_SECRET"]); v != "" {
		t.Errorf("JWT_SECRET copied: %q", v)
	}
	if msg := log.String(); !strings.Contains(msg, "new environment qa was not given") {
		t.Errorf("note: %s", msg)
	}
}
