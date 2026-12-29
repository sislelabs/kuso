package secretflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	corev1ac "k8s.io/client-go/applyconfigurations/core/v1"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	typedcorev1 "k8s.io/client-go/kubernetes/typed/core/v1"

	"kuso/server/internal/auth"
	"kuso/server/internal/kube"
)

// Caller is who a request acts for. Writes without one (workers, webhooks,
// the server's own housekeeping) are not judged.
type Caller struct {
	// MayReadSecrets reports whether the caller may read project's secrets;
	// such a caller's writes are not judged. An unknown project is "".
	MayReadSecrets func(ctx context.Context, project string) bool
	// Production reports how far the request may change project's
	// production. nil is any change. Limited reports whether it is anything
	// less for some project.
	Production func(ctx context.Context, project string) auth.ProductionChange
	Limited    func(ctx context.Context) bool
	// AnyRepo reports whether the caller may have builds read a repo the
	// project doesn't use yet. nil is no.
	AnyRepo func(ctx context.Context) bool
	// ProductionAddons are the addons production uses, whichever
	// environment they belong to.
	ProductionAddons func(ctx context.Context, project string) (map[string]bool, error)
	// RanBefore reports whether service (its short name) ran image before a
	// recorded change replaced it. nil is never.
	RanBefore func(ctx context.Context, project, service string, image kube.KusoImage) bool

	mu       sync.Mutex
	supplied map[string]bool
	refusal  *Refusal
	// What the request has read, dropped when it writes it: a change that
	// fans out to every environment judges each of them.
	secrets map[string]*corev1.Secret
	addons  map[string][]kube.KusoAddon
	// What puts back each write so far (undo.go).
	undo       []undoStep
	rolledBack bool
}

func (c *Caller) cachedSecret(ns, name string) (sec *corev1.Secret, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	sec, ok = c.secrets[ns+"/"+name]
	return sec, ok
}

func (c *Caller) keepSecret(ns, name string, sec *corev1.Secret) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.secrets == nil {
		c.secrets = map[string]*corev1.Secret{}
	}
	c.secrets[ns+"/"+name] = sec
}

// forget drops what is kept of the Secret, or of the project's addons.
func forget(ctx context.Context, ns, secret string) {
	c, _ := ctx.Value(callerKey{}).(*Caller)
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if secret == "" {
		c.addons = nil
		return
	}
	delete(c.secrets, ns+"/"+secret)
}

// Refusal is a write the policy refused.
type Refusal struct {
	Fields []string
	// Production is set when the write would have changed production.
	Production error
	// Repo is set when the write would have let builds read a repo that the
	// project doesn't use.
	Repo error
}

func (r *Refusal) Error() string {
	if r.Production != nil {
		return "forbidden: " + r.Production.Error()
	}
	if r.Repo != nil {
		return "forbidden: " + r.Repo.Error()
	}
	return fmt.Sprintf("forbidden: changing %s requires the project admin role, because it runs code with the service's secrets or exposes them",
		strings.Join(r.Fields, ", "))
}

func (r *Refusal) Is(err error) bool { return err == kube.ErrWriteRefused }

type callerKey struct{}

// WithCaller makes every write under ctx one of c's.
func WithCaller(ctx context.Context, c *Caller) context.Context {
	return context.WithValue(ctx, callerKey{}, c)
}

// Refused returns what the policy refused so far. A service that swallowed
// the error must not make the request look done.
func (c *Caller) Refused() *Refusal {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.refusal
}

func (c *Caller) supply(ns, secret, key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.supplied == nil {
		c.supplied = map[string]bool{}
	}
	c.supplied[ns+"/"+secret+"/"+key] = true
}

func (c *Caller) hasSupplied(ns, secret, key string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.supplied[ns+"/"+secret+"/"+key]
}

func (c *Caller) refuse(fields []string) error {
	if len(fields) == 0 {
		return nil
	}
	return c.refused(&Refusal{Fields: fields})
}

// refused records r, the first refusal ending the request, and puts back
// what the request wrote before it.
func (c *Caller) refused(r *Refusal) *Refusal {
	c.mu.Lock()
	if c.refusal == nil {
		c.refusal = r
	}
	c.mu.Unlock()
	_ = c.Rollback(context.Background())
	return r
}

// judged returns the caller a write under ctx has to be judged for.
func judged(ctx context.Context, project string) *Caller {
	c, _ := ctx.Value(callerKey{}).(*Caller)
	if c == nil || kube.ServerValues(ctx) || c.MayReadSecrets(ctx, project) {
		return nil
	}
	return c
}

// Install puts the policy in front of kc's writes. Idempotent.
func Install(kc *kube.Client) {
	if kc == nil || kc.Clientset == nil || kc.Dynamic == nil {
		return
	}
	if _, done := kc.Dynamic.(*guardedDynamic); done {
		return
	}
	g := &guard{kc: kc, dyn: kc.Dynamic, cs: kc.Clientset}
	kc.Dynamic = &guardedDynamic{kc.Dynamic, g}
	kc.Clientset = &guardedClientset{kc.Clientset, g}
}

type guard struct {
	kc  *kube.Client
	dyn dynamic.Interface
	cs  kubernetes.Interface
}

// ---- custom resources -----------------------------------------------

var guardedResources = map[schema.GroupVersionResource]bool{
	kube.GVRProjects: true, kube.GVRServices: true, kube.GVREnvironments: true, kube.GVRAddons: true, kube.GVRCrons: true, kube.GVRRuns: true,
}

type guardedDynamic struct {
	dynamic.Interface
	g *guard
}

func (d *guardedDynamic) Resource(gvr schema.GroupVersionResource) dynamic.NamespaceableResourceInterface {
	return &guardedResource{d.Interface.Resource(gvr), gvr, d.g}
}

type guardedResource struct {
	dynamic.NamespaceableResourceInterface
	gvr schema.GroupVersionResource
	g   *guard
}

func (r *guardedResource) Namespace(ns string) dynamic.ResourceInterface {
	return &guardedNS{r.NamespaceableResourceInterface.Namespace(ns), r.gvr, ns, r.g}
}

type guardedNS struct {
	dynamic.ResourceInterface
	gvr schema.GroupVersionResource
	ns  string
	g   *guard
}

func (r *guardedNS) Create(ctx context.Context, o *unstructured.Unstructured, opts metav1.CreateOptions, sub ...string) (*unstructured.Unstructured, error) {
	if err := stopped(ctx); err != nil {
		return nil, err
	}
	if len(sub) == 0 && guardedResources[r.gvr] {
		if err := r.g.production(ctx, r.gvr, r.ns, nil, o); err != nil {
			return nil, err
		}
		if err := r.g.object(ctx, r.gvr, r.ns, nil, o); err != nil {
			return nil, err
		}
	}
	defer r.written(ctx)
	out, err := r.ResourceInterface.Create(ctx, o, opts, sub...)
	if err == nil && len(sub) == 0 {
		journal(ctx, "create "+r.gvr.Resource+" "+out.GetName(), undoCreate(r.ResourceInterface, out))
	}
	return out, err
}

// before is the object a request's write of name replaces, nil when the
// write is not one of a request's.
func (r *guardedNS) before(ctx context.Context, name string, sub []string) (*unstructured.Unstructured, error) {
	if len(sub) > 0 || callerOf(ctx) == nil {
		return nil, nil
	}
	return r.ResourceInterface.Get(ctx, name, metav1.GetOptions{})
}

func (r *guardedNS) Update(ctx context.Context, o *unstructured.Unstructured, opts metav1.UpdateOptions, sub ...string) (*unstructured.Unstructured, error) {
	if err := stopped(ctx); err != nil {
		return nil, err
	}
	cur, err := r.before(ctx, o.GetName(), sub)
	if err != nil {
		return nil, err
	}
	if cur != nil && guardedResources[r.gvr] && r.g.judges(ctx, r.gvr) {
		if err := r.g.production(ctx, r.gvr, r.ns, cur, o); err != nil {
			return nil, err
		}
		if err := r.g.object(ctx, r.gvr, r.ns, cur, o); err != nil {
			return nil, err
		}
	}
	defer r.written(ctx)
	out, err := r.ResourceInterface.Update(ctx, o, opts, sub...)
	if err == nil && cur != nil {
		journal(ctx, "update "+r.gvr.Resource+" "+cur.GetName(), undoWrite(r.ResourceInterface, cur, out))
	}
	return out, err
}

func (r *guardedNS) Patch(ctx context.Context, name string, pt types.PatchType, data []byte, opts metav1.PatchOptions, sub ...string) (*unstructured.Unstructured, error) {
	if err := stopped(ctx); err != nil {
		return nil, err
	}
	cur, err := r.before(ctx, name, sub)
	if err != nil {
		return nil, err
	}
	if cur != nil && guardedResources[r.gvr] && r.g.judges(ctx, r.gvr) {
		next, err := mergePatched(cur, pt, data)
		if err != nil {
			return nil, err
		}
		if err := r.g.production(ctx, r.gvr, r.ns, cur, next); err != nil {
			return nil, err
		}
		if err := r.g.object(ctx, r.gvr, r.ns, cur, next); err != nil {
			return nil, err
		}
	}
	defer r.written(ctx)
	out, err := r.ResourceInterface.Patch(ctx, name, pt, data, opts, sub...)
	if err == nil && cur != nil {
		journal(ctx, "patch "+r.gvr.Resource+" "+name, undoWrite(r.ResourceInterface, cur, out))
	}
	return out, err
}

func (r *guardedNS) Delete(ctx context.Context, name string, opts metav1.DeleteOptions, sub ...string) error {
	if err := stopped(ctx); err != nil {
		return err
	}
	cur, err := r.before(ctx, name, sub)
	if err != nil {
		return err
	}
	if cur != nil && guardedResources[r.gvr] && r.g.judges(ctx, r.gvr) {
		if err := r.g.production(ctx, r.gvr, r.ns, cur, nil); err != nil {
			return err
		}
	}
	defer r.written(ctx)
	err = r.ResourceInterface.Delete(ctx, name, opts, sub...)
	if err == nil && cur != nil {
		journal(ctx, "delete "+r.gvr.Resource+" "+name, undoDelete(r.ResourceInterface, cur))
	}
	return err
}

func (r *guardedNS) written(ctx context.Context) {
	if r.gvr == kube.GVRAddons {
		forget(ctx, r.ns, "")
	}
}

func (r *guardedNS) Apply(ctx context.Context, name string, o *unstructured.Unstructured, opts metav1.ApplyOptions, sub ...string) (*unstructured.Unstructured, error) {
	if len(sub) == 0 && hasCaller(ctx) {
		return nil, errors.New("server-side apply on a request is not supported")
	}
	return r.ResourceInterface.Apply(ctx, name, o, opts, sub...)
}

func hasCaller(ctx context.Context) bool {
	return callerOf(ctx) != nil && !kube.ServerValues(ctx)
}

func callerOf(ctx context.Context) *Caller {
	c, _ := ctx.Value(callerKey{}).(*Caller)
	return c
}

// limited: the request may not change every production (production.go).
func limited(ctx context.Context) bool {
	c := callerOf(ctx)
	return c != nil && c.Production != nil && c.Limited(ctx)
}

// judges reports whether the request's writes of gvr need comparing.
func (g *guard) judges(ctx context.Context, gvr schema.GroupVersionResource) bool {
	return hasCaller(ctx) && gvr != kube.GVRProjects || limited(ctx)
}

// mergePatched is cur with a merge patch applied; other kinds of patch are
// not used on these resources.
func mergePatched(cur *unstructured.Unstructured, pt types.PatchType, data []byte) (*unstructured.Unstructured, error) {
	if pt != types.MergePatchType {
		return nil, fmt.Errorf("a %s on a request is not supported", pt)
	}
	var p map[string]any
	if err := json.Unmarshal(data, &p); err != nil {
		return nil, err
	}
	next := cur.DeepCopy()
	next.Object = mergeJSON(next.Object, p)
	return next, nil
}

func mergeJSON(dst, patch map[string]any) map[string]any {
	if dst == nil {
		dst = map[string]any{}
	}
	for k, v := range patch {
		switch t := v.(type) {
		case nil:
			delete(dst, k)
		case map[string]any:
			sub, _ := dst[k].(map[string]any)
			dst[k] = mergeJSON(sub, t)
		default:
			dst[k] = v
		}
	}
	return dst
}

func (g *guard) object(ctx context.Context, gvr schema.GroupVersionResource, ns string, cur, next *unstructured.Unstructured) error {
	if !hasCaller(ctx) {
		return nil
	}
	project, _, _ := unstructured.NestedString(next.Object, "spec", "project")
	if project == "" {
		project = next.GetLabels()[kube.LabelProject]
	}
	if gvr == kube.GVRServices {
		if err := g.submodules(ctx, ns, project, cur, next); err != nil {
			return err
		}
	}
	c := judged(ctx, project)
	if c == nil {
		return nil
	}
	s := newState(ctx, g, c, ns, project)
	var fields []string
	var err error
	switch gvr {
	case kube.GVRServices:
		var before, after *kube.KusoService
		if before, after, err = decode2[kube.KusoService](cur, next); err == nil {
			fields, err = s.service(before, after)
		}
	case kube.GVREnvironments:
		var before, after *kube.KusoEnvironment
		if before, after, err = decode2[kube.KusoEnvironment](cur, next); err == nil {
			fields, err = s.environment(before, after)
		}
	case kube.GVRAddons:
		var before, after *kube.KusoAddon
		if before, after, err = decode2[kube.KusoAddon](cur, next); err == nil {
			fields = addonViolations(before, after)
		}
	case kube.GVRCrons:
		var before, after *kube.KusoCron
		if before, after, err = decode2[kube.KusoCron](cur, next); err == nil {
			fields, err = s.cron(before, after)
		}
	case kube.GVRRuns:
		// A run is a command of the caller's choice. So is a sandbox: it
		// may hold only what the caller can reach anyway.
		if cur == nil {
			var run kube.KusoRun
			if err = kube.Decode(next, &run); err == nil {
				if run.IsSandbox() {
					fields, err = s.sandbox(&run)
				} else {
					fields = []string{"run"}
				}
			}
		}
	}
	if err != nil {
		return fmt.Errorf("check what the change exposes: %w", err)
	}
	return c.refuse(fields)
}

func decode2[T any](cur, next *unstructured.Unstructured) (before, after *T, err error) {
	if cur != nil {
		before = new(T)
		if err = kube.Decode(cur, before); err != nil {
			return nil, nil, err
		}
	}
	after = new(T)
	err = kube.Decode(next, after)
	return before, after, err
}

// ---- Secrets --------------------------------------------------------

type guardedClientset struct {
	kubernetes.Interface
	g *guard
}

func (c *guardedClientset) CoreV1() typedcorev1.CoreV1Interface {
	return &guardedCore{c.Interface.CoreV1(), c.g}
}

type guardedCore struct {
	typedcorev1.CoreV1Interface
	g *guard
}

func (c *guardedCore) Secrets(ns string) typedcorev1.SecretInterface {
	return &guardedSecrets{c.CoreV1Interface.Secrets(ns), ns, c.g}
}

type guardedSecrets struct {
	typedcorev1.SecretInterface
	ns string
	g  *guard
}

func (s *guardedSecrets) Create(ctx context.Context, sec *corev1.Secret, opts metav1.CreateOptions) (*corev1.Secret, error) {
	if err := stopped(ctx); err != nil {
		return nil, err
	}
	if err := s.g.productionSecret(ctx, s.ns, sec); err != nil {
		return nil, err
	}
	if err := s.g.secret(ctx, s.ns, nil, sec); err != nil {
		return nil, err
	}
	defer forget(ctx, s.ns, sec.Name)
	out, err := s.SecretInterface.Create(ctx, sec, opts)
	if err == nil {
		journal(ctx, "create secret "+out.Name, undoSecretCreate(s.SecretInterface, out))
	}
	return out, err
}

// before is the Secret a request's write of name replaces, nil when the
// write is not one of a request's.
func (s *guardedSecrets) before(ctx context.Context, name string) (*corev1.Secret, error) {
	if callerOf(ctx) == nil {
		return nil, nil
	}
	return s.SecretInterface.Get(ctx, name, metav1.GetOptions{})
}

func (s *guardedSecrets) Update(ctx context.Context, sec *corev1.Secret, opts metav1.UpdateOptions) (*corev1.Secret, error) {
	if err := stopped(ctx); err != nil {
		return nil, err
	}
	cur, err := s.before(ctx, sec.Name)
	if err != nil {
		return nil, err
	}
	if hasCaller(ctx) || limited(ctx) {
		if err := s.g.productionSecret(ctx, s.ns, cur); err != nil {
			return nil, err
		}
		if err := s.g.secret(ctx, s.ns, cur, sec); err != nil {
			return nil, err
		}
	}
	defer forget(ctx, s.ns, sec.Name)
	out, err := s.SecretInterface.Update(ctx, sec, opts)
	if err == nil && cur != nil {
		journal(ctx, "update secret "+cur.Name, undoSecretWrite(s.SecretInterface, cur, out))
	}
	return out, err
}

func (s *guardedSecrets) Patch(ctx context.Context, name string, pt types.PatchType, data []byte, opts metav1.PatchOptions, sub ...string) (*corev1.Secret, error) {
	if err := stopped(ctx); err != nil {
		return nil, err
	}
	if err := s.productionNamed(ctx, name); err != nil {
		return nil, err
	}
	cur, err := s.before(ctx, name)
	if err != nil {
		return nil, err
	}
	if hasCaller(ctx) {
		switch pt {
		case types.MergePatchType, types.StrategicMergePatchType:
			var p struct {
				Data       map[string]*[]byte `json:"data"`
				StringData map[string]*string `json:"stringData"`
			}
			if err := json.Unmarshal(data, &p); err != nil {
				return nil, err
			}
			next := cur.DeepCopy()
			if next.Data == nil {
				next.Data = map[string][]byte{}
			}
			for k, v := range p.Data {
				if v == nil {
					delete(next.Data, k)
				} else {
					next.Data[k] = *v
				}
			}
			for k, v := range p.StringData {
				if v != nil {
					next.Data[k] = []byte(*v)
				}
			}
			if err := s.g.secret(ctx, s.ns, cur, next); err != nil {
				return nil, err
			}
		case types.JSONPatchType:
			var ops []struct {
				Op string `json:"op"`
			}
			if err := json.Unmarshal(data, &ops); err != nil {
				return nil, err
			}
			for _, op := range ops {
				if op.Op != "test" && op.Op != "remove" {
					return nil, fmt.Errorf("a JSON patch %q of a Secret on a request is not supported", op.Op)
				}
			}
		default:
			return nil, fmt.Errorf("a %s of a Secret on a request is not supported", pt)
		}
	}
	defer forget(ctx, s.ns, name)
	out, err := s.SecretInterface.Patch(ctx, name, pt, data, opts, sub...)
	if err == nil && cur != nil {
		journal(ctx, "patch secret "+name, undoSecretWrite(s.SecretInterface, cur, out))
	}
	return out, err
}

func (s *guardedSecrets) Delete(ctx context.Context, name string, opts metav1.DeleteOptions) error {
	if err := stopped(ctx); err != nil {
		return err
	}
	if err := s.productionNamed(ctx, name); err != nil {
		return err
	}
	cur, err := s.before(ctx, name)
	if err != nil {
		return err
	}
	defer forget(ctx, s.ns, name)
	err = s.SecretInterface.Delete(ctx, name, opts)
	if err == nil && cur != nil {
		journal(ctx, "delete secret "+name, undoSecretDelete(s.SecretInterface, cur))
	}
	return err
}

func (s *guardedSecrets) productionNamed(ctx context.Context, name string) error {
	if !limited(ctx) || !mountable(name) {
		return nil
	}
	cur, err := s.SecretInterface.Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return err
	}
	return s.g.productionSecret(ctx, s.ns, cur)
}

func (s *guardedSecrets) Apply(ctx context.Context, sec *corev1ac.SecretApplyConfiguration, opts metav1.ApplyOptions) (*corev1.Secret, error) {
	if hasCaller(ctx) {
		return nil, errors.New("server-side apply of a Secret on a request is not supported")
	}
	return s.SecretInterface.Apply(ctx, sec, opts)
}

// secret judges a write of the Secret cur (nil when new) to next.
func (g *guard) secret(ctx context.Context, ns string, cur, next *corev1.Secret) error {
	if !hasCaller(ctx) || !mountable(next.Name) {
		return nil
	}
	owners, err := g.secretProjects(ctx, ns, next)
	if err != nil {
		return fmt.Errorf("check what the change exposes: %w", err)
	}
	var c *Caller
	project := ""
	for _, project = range owners {
		if c = judged(ctx, project); c != nil {
			break
		}
	}
	if c == nil {
		return nil
	}
	after := secretData(next)
	var before map[string]string
	if cur != nil {
		before = secretData(cur)
	}
	changed := map[string]bool{}
	for k, v := range after {
		if was, ok := before[k]; !ok || was != v {
			changed[k] = true
		}
	}
	if len(changed) == 0 {
		return nil
	}
	s := newState(ctx, g, c, ns, project)
	fields, err := s.secret(next, before, after, changed)
	if err != nil {
		return fmt.Errorf("check what the change exposes: %w", err)
	}
	if err := c.refuse(fields); err != nil {
		return err
	}
	if !kube.StoredValues(ctx) {
		for k := range changed {
			c.supply(ns, next.Name, k)
		}
	}
	return nil
}

func secretData(s *corev1.Secret) map[string]string {
	out := make(map[string]string, len(s.Data)+len(s.StringData))
	for k, v := range s.Data {
		out[k] = string(v)
	}
	for k, v := range s.StringData {
		out[k] = v
	}
	return out
}

const (
	suffixConn     = "-conn"
	suffixExternal = "-external"
	suffixSecrets  = "-secrets"
	suffixShared   = "-shared"
)

// mountable: the Secrets a workload can take variables or files from. The
// server's own records (locks, tokens, histories) have other names.
func mountable(name string) bool {
	for _, s := range []string{suffixConn, suffixExternal, suffixSecrets, suffixShared} {
		if strings.HasSuffix(name, s) {
			return true
		}
	}
	return false
}

// secretProjects is the project a Secret belongs to. One that says nothing
// and isn't an addon's yet may be any whose name its own starts with.
func (g *guard) secretProjects(ctx context.Context, ns string, sec *corev1.Secret) ([]string, error) {
	if p := sec.Labels[kube.LabelProject]; p != "" {
		return []string{p}, nil
	}
	for _, s := range []string{suffixConn, suffixExternal} {
		if cr, ok := strings.CutSuffix(sec.Name, s); ok {
			a, err := g.kc.GetKusoAddon(ctx, ns, cr)
			if err == nil {
				return []string{a.Spec.Project}, nil
			}
			if !apierrors.IsNotFound(err) {
				return nil, err
			}
		}
	}
	projs, err := g.kc.ListKusoProjects(ctx, "")
	if err != nil {
		return nil, err
	}
	var out []string
	for i := range projs {
		if strings.HasPrefix(sec.Name, projs[i].Name+"-") {
			out = append(out, projs[i].Name)
		}
	}
	if len(out) == 0 {
		out = []string{""}
	}
	return out, nil
}
