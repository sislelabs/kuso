package runs

// Sandboxes are KusoRuns with spec.mode=sandbox: a pod that sleeps until it
// expires, for people and agents to exec into. A sandbox runs as one
// environment (its NetworkPolicy labels, placement and the addons that
// environment owns) but gets none of what production uses or shares unless
// a project admin asks for it (AllowProductionData). The runs poller
// deletes it at its expiry; the Job's activeDeadlineSeconds is the backstop
// when no poller runs.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"

	"kuso/server/internal/audit"
	"kuso/server/internal/kube"
	"kuso/server/internal/registryauth"
)

// ErrForbidden is a sandbox request the caller's role may not make.
var ErrForbidden = errors.New("runs: forbidden")

const (
	// AnnSandboxExpiresAt is when the poller deletes a sandbox (RFC3339).
	AnnSandboxExpiresAt = "kuso.sislelabs.com/sandbox-expires-at"
	// LabelSandbox marks sandbox CRs and pods.
	LabelSandbox = "kuso.sislelabs.com/sandbox"

	SandboxDefaultTTL  = 2 * time.Hour
	SandboxMaxLifetime = 24 * time.Hour
	// DefaultSandboxQuota is KUSO_SANDBOX_MAX_PER_PROJECT's default.
	DefaultSandboxQuota = 5

	defaultSandboxStorage = "5Gi"
	maxSandboxStorage     = "50Gi"
	// sandboxDeadlineGrace is how far past its expiry the Job's own
	// deadline ends a sandbox the poller didn't delete.
	sandboxDeadlineGrace = 10 * time.Minute
	// sandboxFailedKeep is how long a sandbox that died keeps its reason.
	sandboxFailedKeep = time.Hour
)

// SandboxRequest is the body of POST /api/projects/{p}/sandboxes.
type SandboxRequest struct {
	// Service whose image and environment the sandbox uses; empty takes
	// Image and the addons of Env only.
	Service string `json:"service,omitempty"`
	// Env is the environment: "staging", "preview-pr-7" or a CR name.
	// Empty is production.
	Env   string `json:"env,omitempty"`
	Image string `json:"image,omitempty"`
	// TTL is a duration such as "2h" or "1d"; empty is two hours.
	TTL string `json:"ttl,omitempty"`
	// Size is a pod-size preset; empty is the instance default.
	Size    string `json:"size,omitempty"`
	Storage string `json:"storage,omitempty"`
	// Repo checks the service's repository out into /workspace/src.
	Repo *SandboxRepoRequest `json:"repo,omitempty"`
	// Vars are extra variables, set on top of the environment's.
	Vars []EnvVar `json:"vars,omitempty"`
	// AllowProductionData mounts what production uses or shares too.
	// Project admins only.
	AllowProductionData bool `json:"allowProductionData,omitempty"`

	// ReadSecrets: the caller may read the project's secret values.
	ReadSecrets bool `json:"-"`
	// Isolated: the caller reaches the project only through environments.
	Isolated  bool   `json:"-"`
	CreatedBy string `json:"-"`
}

// SandboxRepoRequest picks the checkout; an empty Ref is the branch the
// environment deploys.
type SandboxRepoRequest struct {
	Ref string `json:"ref,omitempty"`
}

// Sandbox is the API view of a sandbox.
type Sandbox struct {
	Name           string        `json:"name"`
	Project        string        `json:"project"`
	Service        string        `json:"service,omitempty"`
	Env            string        `json:"env"`
	Image          string        `json:"image"`
	Phase          string        `json:"phase"`
	Message        string        `json:"message,omitempty"`
	CreatedAt      time.Time     `json:"createdAt"`
	ExpiresAt      time.Time     `json:"expiresAt"`
	CreatedBy      string        `json:"createdBy,omitempty"`
	Size           string        `json:"size,omitempty"`
	Storage        string        `json:"storage,omitempty"`
	Repo           *SandboxRepo  `json:"repo,omitempty"`
	ProductionData bool          `json:"productionData,omitempty"`
	Withheld       []string      `json:"withheld,omitempty"`
	Secrets        []string      `json:"secrets,omitempty"`
	Resources      *SandboxLimit `json:"resources,omitempty"`
}

type SandboxRepo struct {
	URL string `json:"url"`
	Ref string `json:"ref"`
}

type SandboxLimit struct {
	CPU    string `json:"cpu,omitempty"`
	Memory string `json:"memory,omitempty"`
}

// CloneSource is what a sandbox checks out (builds.CloneSource).
type CloneSource struct {
	URL, DefaultBranch, Token, User string
}

// CloneSources resolves a service's repository and clone credential.
type CloneSources interface {
	CloneSource(ctx context.Context, project, service string) (CloneSource, error)
}

// SizeResolver turns a pod-size preset into container resources; an empty
// name is the instance default. ok=false: no preset has that name.
type SizeResolver func(ctx context.Context, name string) (resources map[string]any, resolved string, ok bool, err error)

// SandboxView converts a sandbox CR.
func SandboxView(r *kube.KusoRun) Sandbox {
	a := r.Annotations
	out := Sandbox{
		Name:      r.Name,
		Project:   r.Spec.Project,
		Service:   serviceShort(r.Spec.Project, r.Spec.Service),
		Env:       a[AnnRunEnvLabel],
		Phase:     a[annRunPhase],
		Message:   a[annRunMessage],
		CreatedAt: r.CreationTimestamp.UTC(),
		CreatedBy: r.Spec.TriggeredByUser,
	}
	if t, err := time.Parse(time.RFC3339, a[AnnSandboxExpiresAt]); err == nil {
		out.ExpiresAt = t
	}
	if r.Spec.Image != nil {
		out.Image = r.Spec.Image.TagRef()
	}
	if sb := r.Spec.Sandbox; sb != nil {
		out.Size, out.Storage, out.ProductionData = sb.Size, sb.Storage, sb.ProductionData
		out.Withheld = sb.Withheld
		if sb.Repo != nil {
			out.Repo = &SandboxRepo{URL: sb.Repo.URL, Ref: sb.Repo.Ref}
		}
	}
	out.Secrets = r.Spec.EnvFromSecrets
	if lim, ok := r.Spec.Resources["limits"].(map[string]any); ok {
		out.Resources = &SandboxLimit{}
		out.Resources.CPU, _ = lim["cpu"].(string)
		out.Resources.Memory, _ = lim["memory"].(string)
	}
	return out
}

// sandboxRefRE is the checkout ref charset the CRD allows.
var sandboxRefRE = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)

// ParseTTL reads a sandbox lifetime: a Go duration or a number of days
// ("1d"). Empty is SandboxDefaultTTL.
func ParseTTL(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return SandboxDefaultTTL, nil
	}
	var d time.Duration
	if days, ok := strings.CutSuffix(s, "d"); ok {
		n, err := strconv.Atoi(days)
		if err != nil {
			return 0, fmt.Errorf("%w: ttl %q: use a duration such as 30m, 2h or 1d", ErrInvalid, s)
		}
		d = time.Duration(n) * 24 * time.Hour
	} else {
		var err error
		if d, err = time.ParseDuration(s); err != nil {
			return 0, fmt.Errorf("%w: ttl %q: use a duration such as 30m, 2h or 1d", ErrInvalid, s)
		}
	}
	if d < time.Minute || d > SandboxMaxLifetime {
		return 0, fmt.Errorf("%w: ttl must be between 1m and %s", ErrInvalid, SandboxMaxLifetime)
	}
	return d, nil
}

// splitImage reads "repo[:tag]" into a KusoImage; no tag is latest.
func splitImage(project, ref string) (*kube.KusoImage, error) {
	ref = strings.TrimSpace(ref)
	if len(ref) > 255 || !imageRefRE.MatchString(ref) || strings.Contains(ref, "@") {
		return nil, fmt.Errorf("%w: image %q must be repository[:tag] (letters, digits and ./_-:)", ErrInvalid, ref)
	}
	if registryauth.ForeignRepo(project, ref) {
		return nil, fmt.Errorf("%w: %s", ErrInvalid, registryauth.ForeignRepoReason("image", project))
	}
	repo, tag := ref, "latest"
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		repo, tag = ref[:i], ref[i+1:]
	}
	if repo == "" || tag == "" {
		return nil, fmt.Errorf("%w: image %q has no repository or tag", ErrInvalid, ref)
	}
	return &kube.KusoImage{Repository: repo, Tag: tag, PullPolicy: "IfNotPresent"}, nil
}

var imageRefRE = regexp.MustCompile(`^[a-zA-Z0-9._/:-]+$`)

// sandboxTarget is the environment a sandbox runs as.
type sandboxTarget struct {
	env   *kube.KusoEnvironment // nil without a service
	label string
	scope string
	fqn   string
	prod  bool
}

func (s *Service) sandboxTarget(ctx context.Context, ns, project string, req SandboxRequest) (sandboxTarget, error) {
	if req.Service != "" {
		e, err := s.ResolveEnv(ctx, project, req.Service, req.Env)
		if err != nil {
			return sandboxTarget{}, err
		}
		if e.DeletionTimestamp != nil {
			return sandboxTarget{}, fmt.Errorf("%w: environment %s is being deleted", ErrConflict, envLabel(e))
		}
		return sandboxTarget{env: e, label: envLabel(e), scope: e.Spec.EnvScope, fqn: e.Spec.Service, prod: kube.IsProductionEnv(e)}, nil
	}
	label := req.Env
	if label == "" {
		label = "production"
	}
	if label != "production" {
		if errs := validation.IsValidLabelValue(label); len(errs) > 0 {
			return sandboxTarget{}, fmt.Errorf("%w: environment %q of project %s", ErrNotFound, label, project)
		}
		envs, err := s.Kube.ListKusoEnvironmentsByLabels(ctx, ns, map[string]string{kube.LabelProject: project, kube.LabelEnv: label})
		if err != nil {
			return sandboxTarget{}, fmt.Errorf("list envs: %w", err)
		}
		if len(envs) == 0 {
			return sandboxTarget{}, fmt.Errorf("%w: environment %q of project %s", ErrNotFound, label, project)
		}
	}
	return sandboxTarget{label: label, scope: label, prod: label == "production"}, nil
}

// SandboxEnvLabel is the label of the environment req would run in, for the
// caller's environment checks. It resolves the same way CreateSandbox does.
func (s *Service) SandboxEnvLabel(ctx context.Context, project string, req SandboxRequest) (string, error) {
	t, err := s.sandboxTarget(ctx, s.nsFor(ctx, project), project, req)
	if err != nil {
		return "", err
	}
	if t.env != nil {
		return t.env.Labels[kube.LabelEnv], nil
	}
	return t.label, nil
}

// productionHolds reports an addon that is production's data whatever its
// label: one a production environment reads, a database on a shared
// instance server, or a copy restored from a backup (docs/ROLES.md).
func productionHolds(a *kube.KusoAddon, envs []kube.KusoEnvironment) bool {
	if a.Spec.UseInstanceAddon != "" || a.Spec.RestoreFrom != nil {
		return true
	}
	conns := []string{a.Name + "-conn", a.Name + "-readonly"}
	for i := range envs {
		if l := envs[i].Labels[kube.LabelEnv]; l != "" && l != "production" {
			continue
		}
		if slices.ContainsFunc(envs[i].Spec.EnvFromSecrets, func(n string) bool { return slices.Contains(conns, n) }) {
			return true
		}
		for _, v := range envs[i].Spec.EnvVars {
			if ref, _ := v.ValueFrom["secretKeyRef"].(map[string]any); ref != nil && slices.Contains(conns, fmt.Sprint(ref["name"])) {
				return true
			}
		}
	}
	return false
}

// sandboxMounts picks what of an environment a sandbox gets. Production's
// addons, the service's and project's shared secrets and the instance
// secret are withheld unless productionData. A caller who may read the
// project's secrets gets the environment's own addons, its own secret, the
// service's secret when the service runs only there, and the literal
// variables; anyone else only the databases kuso made for the environment
// (which they may tunnel to) and mail catchers. A variable that references
// a Secret is kept when the Secret is.
func sandboxMounts(t sandboxTarget, project string, svcOwned bool, addons []kube.KusoAddon, productionData, readSecrets bool) (from []string, vars []kube.KusoRunEnv, withheld []string) {
	own := map[string]bool{}
	for i := range addons {
		a := &addons[i]
		l := a.Labels[kube.LabelEnv]
		external := a.Spec.External != nil && a.Spec.External.SecretName != ""
		ownsIt := !t.prod && l != "" && l == t.label && (readSecrets || !external)
		// A sandbox without a service has no environment to copy mounts
		// from; asked for production's data, it gets production's addons.
		prodsIt := productionData && t.env == nil && (l == "" || l == "production")
		if a.Spec.Kind == "mailpit" || ownsIt || prodsIt {
			own[a.Name+"-conn"], own[a.Name+"-readonly"] = true, true
		}
	}
	if readSecrets && !t.prod && t.env != nil {
		svc := serviceShort(project, t.fqn)
		own[kube.EnvScopeSecretName(project, svc, t.label)] = true
		if _, listed := t.env.Annotations[kube.AnnManagedSecrets]; listed {
			for _, n := range kube.EnvOwnSecrets(project, t.env) {
				own[n] = true
			}
		}
		if svcOwned {
			own[kube.ServiceSecretName(project, svc)] = true
		}
	}
	allowed := func(secret string) bool { return productionData || own[secret] }
	if t.env == nil {
		for name := range own {
			if strings.HasSuffix(name, "-conn") {
				from = append(from, name)
			}
		}
		sort.Strings(from)
		return from, nil, nil
	}
	for _, n := range t.env.Spec.EnvFromSecrets {
		if allowed(n) {
			from = append(from, n)
		} else {
			withheld = append(withheld, n)
		}
	}
	for _, v := range mergeRunEnv(t.env.Spec.EnvVars, nil) {
		keep := readSecrets || productionData
		if ref, ok := v.ValueFrom["secretKeyRef"].(map[string]any); ok {
			name, _ := ref["name"].(string)
			keep = allowed(name)
		}
		if keep {
			vars = append(vars, v)
		} else {
			withheld = append(withheld, "$"+v.Name)
		}
	}
	return from, vars, withheld
}

// CreateSandbox mints a sandbox CR and, for a private checkout, its token
// Secret.
func (s *Service) CreateSandbox(ctx context.Context, project string, req SandboxRequest) (*kube.KusoRun, error) {
	if project == "" {
		return nil, fmt.Errorf("%w: project required", ErrInvalid)
	}
	if req.AllowProductionData && (!req.ReadSecrets || req.Isolated) {
		return nil, fmt.Errorf("%w: a sandbox with production data needs the project admin role, with access to every environment", ErrForbidden)
	}
	ttl, err := ParseTTL(req.TTL)
	if err != nil {
		return nil, err
	}
	storage, err := sandboxStorage(req.Storage)
	if err != nil {
		return nil, err
	}
	ns := s.nsFor(ctx, project)
	t, err := s.sandboxTarget(ctx, ns, project, req)
	if err != nil {
		return nil, err
	}
	var image *kube.KusoImage
	switch {
	case req.Image != "":
		if image, err = splitImage(project, req.Image); err != nil {
			return nil, err
		}
	case t.env != nil && t.env.Spec.Image != nil && t.env.Spec.Image.Tag != "":
		image = t.env.Spec.Image
	case t.env != nil:
		return nil, fmt.Errorf("%w: %s has no image in %s yet; deploy it or pass an image", ErrInvalid, req.Service, t.label)
	default:
		return nil, fmt.Errorf("%w: a sandbox without a service needs an image", ErrInvalid)
	}
	addonList, err := s.Kube.ListKusoAddonsByLabels(ctx, ns, map[string]string{kube.LabelProject: project})
	if err != nil {
		return nil, fmt.Errorf("list addons: %w", err)
	}
	svcOwned := false
	privateEgress, platformAPIEgress := false, false
	var sc *kube.KusoSecurityContext
	var placement *kube.KusoPlacement
	if t.env != nil {
		privateEgress, platformAPIEgress = t.env.Spec.PrivateEgress, t.env.Spec.PlatformAPIEgress
		svc, serr := s.Kube.GetOwnedService(ctx, ns, project, t.fqn)
		switch {
		case serr == nil && svc != nil:
			l := svc.Labels[kube.LabelEnv]
			svcOwned = !t.prod && l != "" && l == t.label
			privateEgress = privateEgress || svc.Spec.PrivateEgress
			platformAPIEgress = platformAPIEgress && svc.Spec.PlatformAPIEgress
		case !apierrors.IsNotFound(serr):
			privateEgress, platformAPIEgress = true, false
		}
		sc, placement = t.env.Spec.SecurityContext, t.env.Spec.Placement
	}
	if s.SandboxUserNS {
		c := kube.KusoSecurityContext{}
		if sc != nil {
			c = *sc
		}
		off := false
		c.HostUsers = &off
		sc = &c
	}
	envs, err := s.Kube.ListKusoEnvironmentsByLabels(ctx, ns, map[string]string{kube.LabelProject: project})
	if err != nil {
		return nil, fmt.Errorf("list envs: %w", err)
	}
	if !req.AllowProductionData {
		addonList = slices.DeleteFunc(addonList, func(a kube.KusoAddon) bool { return a.Spec.Kind != "mailpit" && productionHolds(&a, envs) })
	}
	if t.env, err = s.Kube.WithOwnedSecrets(ctx, ns, project, t.env); err != nil {
		return nil, err
	}
	from, vars, withheld := sandboxMounts(t, project, svcOwned, addonList, req.AllowProductionData, req.ReadSecrets)
	vars = overlayVars(vars, req.Vars)

	sandbox := &kube.KusoRunSandbox{Storage: storage, ProductionData: req.AllowProductionData, Withheld: withheld}
	resources, err := s.sandboxResources(ctx, req.Size, storage, sandbox)
	if err != nil {
		return nil, err
	}
	var token string
	if req.Repo != nil {
		if t.env == nil {
			return nil, fmt.Errorf("%w: a checkout needs a service (--service)", ErrInvalid)
		}
		if s.Sources == nil {
			return nil, fmt.Errorf("%w: this server can't check out repositories", ErrInvalid)
		}
		src, err := s.Sources.CloneSource(ctx, project, serviceShort(project, t.fqn))
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		ref := req.Repo.Ref
		if ref == "" {
			ref = t.env.Spec.Branch
		}
		if ref == "" {
			ref = src.DefaultBranch
		}
		if !sandboxRefRE.MatchString(ref) || len(ref) > 255 || strings.Contains(ref, "..") || strings.HasPrefix(ref, "-") {
			return nil, fmt.Errorf("%w: ref %q: letters, digits and ._/- only", ErrInvalid, ref)
		}
		token = src.Token
		sandbox.Repo = &kube.KusoRunSandboxRepo{URL: src.URL, Ref: ref, Private: token != "", User: src.User}
	}

	if err := s.sandboxQuota(ctx, ns, project, 0); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	expires := now.Add(ttl)
	prefix := project
	if t.fqn != "" {
		prefix = t.fqn
	}
	name := genName(prefix, "-sbx-")
	labels := map[string]string{
		"app.kubernetes.io/managed-by": "kuso-server",
		"app.kubernetes.io/component":  "kusorun",
		kube.LabelProject:              project,
		labelRunPhase:                  "pending",
		LabelSandbox:                   "true",
	}
	if t.fqn != "" {
		labels[kube.LabelService] = t.fqn
	}
	envName := ""
	var owners []metav1.OwnerReference
	if t.env != nil {
		envName, owners = t.env.Name, runOwners(t.env)
	}
	run := &kube.KusoRun{
		TypeMeta: metav1.TypeMeta{APIVersion: "application.kuso.sislelabs.com/v1alpha1", Kind: "KusoRun"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: ns,
			Labels:    labels,
			Annotations: map[string]string{
				annRunPhase:         "pending",
				annRunStartedAt:     now.Format(time.RFC3339),
				AnnRunEnv:           envName,
				AnnRunEnvLabel:      t.label,
				AnnSandboxExpiresAt: expires.Format(time.RFC3339),
			},
			OwnerReferences: owners,
		},
		Spec: kube.KusoRunSpec{
			Project:           project,
			Service:           t.fqn,
			Command:           []string{"sleep", "infinity"},
			WaitScript:        kube.CurrentWaitScript,
			Env:               vars,
			Image:             image,
			EnvFromSecrets:    from,
			Placement:         placement,
			PrivateEgress:     privateEgress,
			PlatformAPIEgress: platformAPIEgress,
			EnvScope:          t.scope,
			SecurityContext:   sc,
			Resources:         resources,
			TimeoutSeconds:    sandboxDeadline(now, expires),
			TriggeredBy:       "user",
			TriggeredByUser:   req.CreatedBy,
			Mode:              kube.RunModeSandbox,
			Sandbox:           sandbox,
		},
	}
	if t.env != nil {
		run.Annotations = kube.WithUnsetMounts(run.Annotations, t.env)
	}
	out, err := s.Kube.CreateKusoRun(ctx, ns, run)
	if err != nil {
		return nil, fmt.Errorf("create sandbox: %w", err)
	}
	// Two creates can pass the check above together.
	if err := s.sandboxQuota(ctx, ns, project, 1); err != nil {
		_ = s.Kube.DeleteKusoRun(context.WithoutCancel(ctx), ns, name)
		return nil, err
	}
	if token != "" {
		if err := s.writeGitToken(ctx, ns, out, token); err != nil {
			_ = s.Kube.DeleteKusoRun(context.WithoutCancel(ctx), ns, name)
			return nil, err
		}
	}
	s.Logger.Info("sandbox: created", "name", name, "project", project, "env", t.label, "expiresAt", expires)
	return out, nil
}

// sandboxDeadline is the Job's activeDeadlineSeconds for a sandbox started
// at start that expires at expires.
func sandboxDeadline(start, expires time.Time) int {
	d := int((expires.Sub(start) + sandboxDeadlineGrace) / time.Second)
	return min(d, int(SandboxMaxLifetime/time.Second))
}

func sandboxStorage(v string) (string, error) {
	if v == "" {
		return defaultSandboxStorage, nil
	}
	q, err := resource.ParseQuantity(v)
	if err != nil || !regexp.MustCompile(`^[0-9]+(Mi|Gi)$`).MatchString(v) {
		return "", fmt.Errorf("%w: storage %q: use Mi or Gi, such as 10Gi", ErrInvalid, v)
	}
	if q.Cmp(resource.MustParse(maxSandboxStorage)) > 0 || q.Cmp(resource.MustParse("256Mi")) < 0 {
		return "", fmt.Errorf("%w: storage must be between 256Mi and %s", ErrInvalid, maxSandboxStorage)
	}
	return v, nil
}

func (s *Service) sandboxResources(ctx context.Context, size, storage string, sb *kube.KusoRunSandbox) (map[string]any, error) {
	out := map[string]any{}
	if s.Sizes != nil {
		res, name, ok, err := s.Sizes(ctx, size)
		if err != nil {
			return nil, fmt.Errorf("pod size: %w", err)
		}
		if !ok && size != "" {
			return nil, fmt.Errorf("%w: no pod size %q (kuso instance-config podsize list)", ErrInvalid, size)
		}
		sb.Size = name
		for k, v := range res {
			if m, isMap := v.(map[string]any); isMap {
				out[k] = cloneMap(m)
			}
		}
	} else if size != "" {
		return nil, fmt.Errorf("%w: pod sizes are not available on this server", ErrInvalid)
	}
	if len(out) == 0 {
		out = map[string]any{
			"requests": map[string]any{"cpu": "100m", "memory": "256Mi"},
			"limits":   map[string]any{"memory": "1Gi"},
		}
	}
	lim, _ := out["limits"].(map[string]any)
	if lim == nil {
		lim = map[string]any{}
		out["limits"] = lim
	}
	lim["ephemeral-storage"] = storage
	return out, nil
}

func cloneMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func overlayVars(vars []kube.KusoRunEnv, extra []EnvVar) []kube.KusoRunEnv {
	for _, e := range extra {
		if e.Name == "" {
			continue
		}
		if i := slices.IndexFunc(vars, func(v kube.KusoRunEnv) bool { return v.Name == e.Name }); i >= 0 {
			vars[i] = kube.KusoRunEnv{Name: e.Name, Value: e.Value}
			continue
		}
		vars = append(vars, kube.KusoRunEnv{Name: e.Name, Value: e.Value})
	}
	return vars
}

// sandboxQuota refuses one more sandbox in project when it has quota+extra
// live ones already (extra=1 re-checks after a create). Read live: the
// informer may not hold a sandbox created a moment ago.
func (s *Service) sandboxQuota(ctx context.Context, ns, project string, extra int) error {
	limit := s.SandboxQuota
	if limit <= 0 {
		limit = DefaultSandboxQuota
	}
	list, err := s.Kube.Dynamic.Resource(kube.GVRRuns).Namespace(ns).List(ctx, metav1.ListOptions{
		LabelSelector: kube.LabelSelector(map[string]string{LabelSandbox: "true", kube.LabelProject: project}),
	})
	if err != nil {
		return fmt.Errorf("count sandboxes: %w", err)
	}
	n := 0
	for _, u := range list.Items {
		if u.GetDeletionTimestamp() == nil && !isTerminal(u.GetLabels()[labelRunPhase]) {
			n++
		}
	}
	if n > limit-1+extra {
		return fmt.Errorf("%w: project %s has %d sandboxes, the most it may have (KUSO_SANDBOX_MAX_PER_PROJECT=%d); delete one with kuso sandbox delete", ErrConflict, project, n-extra, limit)
	}
	return nil
}

// GitTokenSecretName is the Secret a sandbox's clone reads its token from.
// The chart derives the same name from the release.
func GitTokenSecretName(sandbox string) string { return sandbox + "-git-token" }

func (s *Service) writeGitToken(ctx context.Context, ns string, run *kube.KusoRun, token string) error {
	ctrl := false
	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      GitTokenSecretName(run.Name),
			Namespace: ns,
			Labels:    map[string]string{"app.kubernetes.io/managed-by": "kuso-server", kube.LabelProject: run.Spec.Project, LabelSandbox: "true"},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "application.kuso.sislelabs.com/v1alpha1", Kind: "KusoRun",
				Name: run.Name, UID: run.UID, Controller: &ctrl,
			}},
		},
		Type:       corev1.SecretTypeOpaque,
		StringData: map[string]string{"token": token},
	}
	if _, err := s.Kube.Clientset.CoreV1().Secrets(ns).Create(ctx, sec, metav1.CreateOptions{}); err != nil {
		return fmt.Errorf("write clone token: %w", err)
	}
	return nil
}

// dropGitToken deletes a sandbox's clone token once the clone is done.
func (s *Service) dropGitToken(ctx context.Context, ns, name string) {
	err := s.Kube.Clientset.CoreV1().Secrets(ns).Delete(ctx, GitTokenSecretName(name), metav1.DeleteOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		s.Logger.Warn("sandbox: drop clone token", "sandbox", name, "err", err)
	}
}

// ListSandboxes returns project's sandboxes, newest first; envLabel ""
// is every environment's.
func (s *Service) ListSandboxes(ctx context.Context, project, envLabel string) ([]Sandbox, error) {
	runs, err := s.Kube.ListProjectRuns(ctx, s.nsFor(ctx, project), project)
	if err != nil {
		return nil, fmt.Errorf("list sandboxes: %w", err)
	}
	out := []Sandbox{}
	for i := range runs {
		r := &runs[i]
		if !r.IsSandbox() || !runOwnedByProject(r, project) || (envLabel != "" && r.Annotations[AnnRunEnvLabel] != envLabel) {
			continue
		}
		out = append(out, SandboxView(r))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}

// GetSandbox returns one sandbox CR of project.
func (s *Service) GetSandbox(ctx context.Context, project, name string) (*kube.KusoRun, error) {
	r, err := s.Kube.GetKusoRun(ctx, s.nsFor(ctx, project), name)
	if apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("%w: sandbox %s", ErrNotFound, name)
	}
	if err != nil {
		return nil, fmt.Errorf("get sandbox: %w", err)
	}
	if !r.IsSandbox() || !runOwnedByProject(r, project) {
		return nil, fmt.Errorf("%w: sandbox %s", ErrNotFound, name)
	}
	return r, nil
}

// SandboxLabels are the environment labels a sandbox acts as, for the
// caller's environment checks: its environment's, and production's when it
// holds production data.
func SandboxLabels(r *kube.KusoRun) []string {
	labels := []string{r.Annotations[AnnRunEnvLabel]}
	if r.Spec.Sandbox != nil && r.Spec.Sandbox.ProductionData {
		labels = append(labels, "production")
	}
	return labels
}

// SandboxTouchesProduction reports whether a sandbox runs as production or
// holds its data.
func SandboxTouchesProduction(r *kube.KusoRun) bool {
	l := r.Annotations[AnnRunEnvLabel]
	return l == "" || l == "production" || (r.Spec.Sandbox != nil && r.Spec.Sandbox.ProductionData)
}

// ExtendSandbox moves a sandbox's expiry to ttl from now, at most
// SandboxMaxLifetime after it was created.
func (s *Service) ExtendSandbox(ctx context.Context, project, name, ttlStr string) (*kube.KusoRun, error) {
	ttl, err := ParseTTL(ttlStr)
	if err != nil {
		return nil, err
	}
	r, err := s.GetSandbox(ctx, project, name)
	if err != nil {
		return nil, err
	}
	if isTerminal(r.Annotations[annRunPhase]) {
		return nil, fmt.Errorf("%w: sandbox %s has ended (%s)", ErrConflict, name, r.Annotations[annRunPhase])
	}
	created := r.CreationTimestamp.UTC()
	expires := time.Now().UTC().Add(ttl)
	if limit := created.Add(SandboxMaxLifetime); expires.After(limit) {
		expires = limit
	}
	body, err := json.Marshal(map[string]any{
		"metadata": map[string]any{
			"resourceVersion": r.ResourceVersion,
			"annotations":     map[string]string{AnnSandboxExpiresAt: expires.Format(time.RFC3339)},
		},
		"spec": map[string]any{"timeoutSeconds": sandboxDeadline(created, expires)},
	})
	if err != nil {
		return nil, err
	}
	out, err := s.Kube.Dynamic.Resource(kube.GVRRuns).Namespace(s.nsFor(ctx, project)).
		Patch(ctx, name, types.MergePatchType, body, metav1.PatchOptions{})
	if apierrors.IsConflict(err) {
		return nil, fmt.Errorf("%w: sandbox %s changed; try again", ErrConflict, name)
	}
	if err != nil {
		return nil, fmt.Errorf("extend sandbox: %w", err)
	}
	var run kube.KusoRun
	if err := fromUnstructured(out.Object, &run); err != nil {
		return nil, err
	}
	return &run, nil
}

// DeleteSandbox removes a sandbox: its pod now, then the CR and its token.
func (s *Service) DeleteSandbox(ctx context.Context, project, name string) error {
	r, err := s.GetSandbox(ctx, project, name)
	if err != nil {
		return err
	}
	return s.removeSandbox(ctx, s.nsFor(ctx, project), r)
}

func (s *Service) removeSandbox(ctx context.Context, ns string, r *kube.KusoRun) error {
	bg := metav1.DeletePropagationBackground
	if err := s.Kube.Clientset.BatchV1().Jobs(ns).Delete(ctx, r.Name, metav1.DeleteOptions{PropagationPolicy: &bg}); err != nil && !apierrors.IsNotFound(err) {
		s.Logger.Warn("sandbox: delete job", "sandbox", r.Name, "err", err)
	}
	if r.Spec.Sandbox != nil && r.Spec.Sandbox.Repo != nil && r.Spec.Sandbox.Repo.Private {
		s.dropGitToken(ctx, ns, r.Name)
	}
	if err := s.Kube.DeleteKusoRun(ctx, ns, r.Name); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete sandbox: %w", err)
	}
	return nil
}

// SandboxPod is the running pod of a sandbox.
func (s *Service) SandboxPod(ctx context.Context, project, name string) (ns, pod string, err error) {
	r, err := s.GetSandbox(ctx, project, name)
	if err != nil {
		return "", "", err
	}
	ns = s.nsFor(ctx, project)
	pods, err := s.runPods(ctx, ns, r.Name)
	if err != nil {
		return "", "", fmt.Errorf("list sandbox pods: %w", err)
	}
	for _, p := range pods {
		if p.Status.Phase == corev1.PodRunning && p.DeletionTimestamp == nil {
			return ns, p.Name, nil
		}
	}
	msg := r.Annotations[annRunMessage]
	switch phase := r.Annotations[annRunPhase]; {
	case phase == "succeeded" || phase == "failed" || phase == "cancelled":
		return "", "", fmt.Errorf("%w: sandbox %s has ended (%s); create another", ErrConflict, name, phase)
	case msg == "":
		msg = StillStarting
	}
	return "", "", fmt.Errorf("%w: sandbox %s is not running yet: %s; retry in a few seconds", ErrConflict, name, msg)
}

// SandboxNamespace is the namespace project's sandboxes live in.
func (s *Service) SandboxNamespace(ctx context.Context, project string) string {
	return s.nsFor(ctx, project)
}

// sandboxExpired reports whether the poller should delete r now.
func sandboxExpired(r *kube.KusoRun, now time.Time) bool {
	t, err := time.Parse(time.RFC3339, r.Annotations[AnnSandboxExpiresAt])
	if err != nil {
		// No readable expiry: the longest a sandbox may live.
		return now.Sub(r.CreationTimestamp.Time) >= SandboxMaxLifetime
	}
	return !now.Before(t)
}

// expireSandbox deletes a sandbox whose time is up and says so.
func (p *Poller) expireSandbox(ctx context.Context, ns string, r *kube.KusoRun) {
	if err := p.Svc.removeSandbox(ctx, ns, r); err != nil {
		p.logger().Warn("sandbox: expire", "sandbox", r.Name, "ns", ns, "err", err)
		return
	}
	p.logger().Info("sandbox: expired", "sandbox", r.Name, "project", r.Spec.Project)
	if p.Svc.Notifier != nil {
		_ = p.Svc.Notifier.Emit(RunEvent{
			Kind:     "sandbox-expired",
			Project:  r.Spec.Project,
			Service:  serviceShort(r.Spec.Project, r.Spec.Service),
			Env:      r.Annotations[AnnRunEnvLabel],
			RunName:  r.Name,
			UserName: r.Spec.TriggeredByUser,
		})
	}
	p.Svc.Audit.Log(ctx, audit.Entry{
		Severity: "info",
		Action:   "sandbox.expire",
		Pipeline: r.Spec.Project,
		Phase:    r.Annotations[AnnRunEnvLabel],
		App:      serviceShort(r.Spec.Project, r.Spec.Service),
		Resource: "sandbox",
		Message:  fmt.Sprintf("sandbox %s expired and was deleted", r.Name),
	})
}

// sweepEndedSandboxes deletes sandboxes that died more than
// sandboxFailedKeep ago, or whose time is up anyway.
func (p *Poller) sweepEndedSandboxes(ctx context.Context, ns string, runs []kube.KusoRun, now time.Time) {
	for i := range runs {
		r := &runs[i]
		if !r.IsSandbox() || !isTerminal(r.Annotations[annRunPhase]) {
			continue
		}
		ended, err := time.Parse(time.RFC3339, r.Annotations[annRunCompletedAt])
		if (err == nil && now.Sub(ended) < sandboxFailedKeep) && !sandboxExpired(r, now) {
			continue
		}
		if err := p.Svc.removeSandbox(ctx, ns, r); err != nil {
			p.logger().Warn("sandbox: sweep", "sandbox", r.Name, "ns", ns, "err", err)
		}
	}
}

// genName is <prefix><infix><unix millis, base36><4 random>, cut to fit a helm
// release name with a hash of the full prefix so distinct prefixes stay
// distinct.
func genName(prefix, infix string) string {
	tail := infix + strings.ToLower(base36(time.Now().UnixMilli())+rand.Text()[:4])
	if len(prefix)+len(tail) > kube.MaxReleaseNameLen {
		sum := sha256.Sum256([]byte(prefix))
		h := hex.EncodeToString(sum[:])[:8]
		keep := kube.MaxReleaseNameLen - len(tail) - len("-"+h)
		prefix = strings.TrimRight(prefix[:keep], "-") + "-" + h
	}
	return prefix + tail
}
