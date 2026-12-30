// Package addons owns the KusoAddon CRD lifecycle and the
// envFromSecrets refresh that runs whenever a project's addon set
// changes.
//
// Naming convention matches TS: addon CR name is "<project>-<short>",
// connection secret name is "<cr-name>-conn" (rendered by the
// kusoaddon helm chart's connSecretName template).
package addons

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation"

	"kuso/server/internal/addonop"
	"kuso/server/internal/kube"
	"kuso/server/internal/placement"
)

// Service is the entrypoint for /api/projects/:p/addons.
type Service struct {
	Kube       *kube.Client
	Namespace  string
	NSResolver *kube.ProjectNamespaceResolver
	// RecordRevision, when set, is called after a successful Update with
	// the original patch body so the History tab can render addon config
	// changes and revert them. Same hook shape as projects.Service.
	// Optional: nil → no history recorded (CLI / tests).
	RecordRevision func(ctx context.Context, project, kind, name, summary string, snapshot []byte)

	// CloneForEnv gives a named env its own copy of the project's addons of
	// the given kinds. Optional: nil skips it.
	CloneForEnv func(ctx context.Context, project, envScope string, kinds []string) error

	// MountsChanged hears that the project's envs may mount other addons
	// than before, for what copies its mounts from an env. Optional.
	MountsChanged func(ctx context.Context, project string) error

	// execFn replaces the pod exec in tests.
	execFn func(ctx context.Context, ns, pod, container string, argv []string) (stdout, stderr string, err error)
	// execStdinFn does the same for execInPodStdin.
	execStdinFn func(ctx context.Context, ns, pod, container string, argv []string, stdin string) (stdout, stderr string, err error)
	// mountsSettled, in tests, hears when a settleMounts pass has ended.
	mountsSettled func()

	// refreshMu serialises env refreshes per project (project -> *sync.Mutex).
	refreshMu sync.Map

	// instanceSnaps (instance name -> *instanceSnap) and overviewCache
	// (instance name -> *overviewEntry) back the shared-server health and
	// the settings page; see instance_health.go / instance_overview.go.
	instanceSnaps sync.Map
	overviewCache sync.Map
}

// New constructs a Service. namespace defaults to "kuso".
func New(k *kube.Client, namespace string) *Service {
	if namespace == "" {
		namespace = "kuso"
	}
	return &Service{Kube: k, Namespace: namespace}
}

// NamespaceFor is the exported view of nsFor — handlers that need
// the project's execution namespace (e.g. the addon port-forward
// WebSocket) reach it via this method instead of replicating the
// per-project-namespace fallback themselves.
func (s *Service) NamespaceFor(ctx context.Context, project string) string {
	return s.nsFor(ctx, project)
}

// AddonFQN returns the CR name for an addon.
//
// SECURITY WARNING: this is a pure string mapping with NO ownership
// check — CRName tolerates pre-qualified input, so with overlapping
// project names ("foo" vs "foo-bar") AddonFQN("foo", "foo-bar-pg")
// returns foo-bar's CR name. NEVER use it to resolve a resource on an
// authorization-gated path; fetch through GetOwned instead (it verifies
// the fetched CR's spec.project and yields cr.Name). The web-UI proxy
// and port-forward handlers both used to resolve through this and were
// cross-tenant exploitable for exactly that reason.
func (s *Service) AddonFQN(project, addon string) string {
	return addonCRName(project, addon)
}

// nsFor returns the execution namespace for project, defaulting to home.
func (s *Service) nsFor(ctx context.Context, project string) string {
	if s.NSResolver == nil || project == "" {
		return s.Namespace
	}
	return s.NSResolver.NamespaceFor(ctx, project)
}

// Errors mirroring sibling packages.
var (
	ErrNotFound = errors.New("addons: not found")
	ErrConflict = errors.New("addons: conflict")
	ErrInvalid  = errors.New("addons: invalid")
	// ErrEnvRefresh marks an Add/Delete whose CR write succeeded but whose
	// follow-up envFrom refresh failed: the change happened, so callers
	// must not report a plain failure (a retry gets 409/404).
	ErrEnvRefresh = errors.New("addons: env refresh failed")
)

// noHAKinds lists addon kinds whose chart templates gate on `not
// .Values.ha` and have NO -ha counterpart — ha=true renders zero
// resources, so the chart's unsupported.yaml fails the release. Keep in
// sync with operator/helm-charts/kusoaddon/templates/unsupported.yaml
// ($noHA). postgres/redis/nats have real HA templates; clickhouse,
// mailpit, meilisearch and s3 ignore ha by design (single-node
// fallback), so they're deliberately absent here.
var noHAKinds = map[string]bool{
	"valkey":   true,
	"mongodb":  true,
	"rabbitmq": true,
	"redpanda": true,
	"mysql":    true,
}

// checkSyncReplication refuses the setting where the chart would ignore it.
func checkSyncReplication(v, kind string, ha bool) error {
	switch v {
	case "", "off":
		return nil
	case "preferred", "required":
	default:
		return fmt.Errorf("%w: syncReplication must be \"off\", \"preferred\" or \"required\", got %q", ErrInvalid, v)
	}
	if kind != "postgres" || !ha {
		return fmt.Errorf("%w: syncReplication needs an HA postgres: without standbys there is nothing to wait for", ErrInvalid)
	}
	return nil
}

// tlsRequireUnsupported names why tls=require can't be honoured, or "".
// External and instance-shared conn data follow their source DSN, so the
// field would be silently inert.
func tlsRequireUnsupported(external bool, instanceAddon string) string {
	switch {
	case external:
		return "tls=require does not apply to external addons — set sslmode in the external connection URL instead"
	case instanceAddon != "":
		return "tls=require does not apply to instance-shared databases — the connection follows the instance's admin DSN"
	}
	return ""
}

// errPlainPooler is the answer to tls=require with the single-node pooler.
const errPlainPooler = "tls=require can't be combined with the pooler on a single-node Postgres: that pooler takes unencrypted connections only, so POOLER_URL would not be encrypted. Leave one of them off, or use ha=true, whose pooler serves TLS"

// plainPoolerWithTLS reports a tls=require addon whose pooler is the chart's
// own PgBouncer Deployment, which has no client TLS.
func plainPoolerWithTLS(spec kube.KusoAddonSpec) bool {
	external := spec.External != nil && spec.External.SecretName != ""
	return spec.TLS == "require" && spec.Pooler != nil && spec.Pooler.Enabled && !spec.Pooler.Direct && !spec.HA && !external && spec.UseInstanceAddon == ""
}

// CopyPooler is the pooler of an env's copy of src, which runs single-node
// with pooler p and tls. A source whose pooled path is encrypted (HA) does not
// turn into a copy with a plaintext one: the copy's POOLER_URL names the
// database itself. A source that already has the plaintext pooler keeps it.
func CopyPooler(src kube.KusoAddonSpec, tls string, p *kube.KusoAddonPooler) *kube.KusoAddonPooler {
	if p == nil {
		return nil
	}
	out := *p
	copied := kube.KusoAddonSpec{TLS: tls, Pooler: &out, UseInstanceAddon: src.UseInstanceAddon}
	if plainPoolerWithTLS(copied) && !plainPoolerWithTLS(src) {
		out.Direct = true
	}
	return &out
}

// SupportedKinds are the addon kinds the kusoaddon chart can deploy. Keep
// in sync with $supported in
// operator/helm-charts/kusoaddon/templates/unsupported.yaml.
var SupportedKinds = []string{
	"postgres", "redis", "valkey", "mongodb", "mysql", "rabbitmq",
	"s3", "mailpit", "nats", "meilisearch", "clickhouse", "redpanda",
}

// reservedKinds are in the CRD's spec.kind enum but have no chart template;
// the chart renders a "not implemented" marker for them. Still accepted so a
// create that the CRD itself allows keeps working.
var reservedKinds = []string{"memcached", "elasticsearch", "kafka", "cockroachdb", "couchdb"}

// Sizes are the t-shirt sizes the CRD's spec.size enum accepts.
var Sizes = []string{"tiny", "small", "medium", "large"}

// tinyKinds are the engines that idle well under tiny's 96Mi request. The
// others hold more than that from the start, so a tiny request would only
// mislead the scheduler. MUST stay in step with kusoaddon.resources.
var tinyKinds = []string{"postgres", "redis", "valkey", "nats", "mailpit", "meilisearch"}

// DefaultSize is the size a new addon of kind gets when none is asked for.
// An empty spec.size still renders as small in the chart, so addons created
// before tiny became the default keep their reservation.
func DefaultSize(kind string) string {
	if slices.Contains(tinyKinds, kind) {
		return "tiny"
	}
	return "small"
}

// checkSize rejects a size the CRD doesn't know, or tiny on an engine that
// doesn't fit in it.
func checkSize(kind, size string) error {
	if !slices.Contains(Sizes, size) {
		return fmt.Errorf("%w: unknown size %q; supported sizes: %s", ErrInvalid, size, strings.Join(Sizes, ", "))
	}
	if size == "tiny" && !slices.Contains(tinyKinds, kind) {
		return fmt.Errorf("%w: size tiny is too small for %s, which uses more memory than that when idle; the smallest size for it is small", ErrInvalid, kind)
	}
	return nil
}

// validateCreateShape checks name, kind and size before anything touches the
// cluster, so a typo gets a 400 naming the accepted values instead of a CRD
// 422 surfacing as a 500.
func validateCreateShape(req CreateAddonRequest) error {
	if req.Name == "" || req.Kind == "" {
		return fmt.Errorf("%w: name and kind are required", ErrInvalid)
	}
	if errs := validation.IsDNS1123Label(req.Name); len(errs) > 0 {
		return fmt.Errorf("%w: name %q must be lowercase letters, digits and '-', start and end with a letter or digit, max 63 chars", ErrInvalid, req.Name)
	}
	if !slices.Contains(SupportedKinds, req.Kind) && !slices.Contains(reservedKinds, req.Kind) {
		return fmt.Errorf("%w: unknown kind %q; supported kinds: %s", ErrInvalid, req.Kind, strings.Join(SupportedKinds, ", "))
	}
	if req.Size != "" {
		if err := checkSize(req.Kind, req.Size); err != nil {
			return err
		}
	}
	return nil
}

// CreateAddonRequest is the body of POST /api/projects/:p/addons.
type CreateAddonRequest struct {
	Name        string `json:"name"`
	Kind        string `json:"kind"`
	Version     string `json:"version,omitempty"`
	Size        string `json:"size,omitempty"`
	HA          bool   `json:"ha,omitempty"`
	StorageSize string `json:"storageSize,omitempty"`
	Database    string `json:"database,omitempty"`
	// Variant picks a postgres image with an extension: "pgvector" or
	// "postgis"; "" / "standard" = the official image.
	Variant string `json:"variant,omitempty"`
	// ImagePin overrides the variant's default digest, for a copy that must
	// run the same build as its source. Internal only.
	ImagePin *kube.KusoAddonImagePin `json:"-"`
	// ExtraLabels merge into the CR's metadata.labels at creation
	// time. The preview-DB clone path uses this to stamp
	// `kuso.sislelabs.com/preview-pr=<N>` so the env-delete sweep
	// can enumerate the clones it owns. Not exposed to the JSON API
	// (the field is `-`); only internal callers populate it.
	ExtraLabels map[string]string `json:"-"`
	// ExtraAnnotations are stamped on the CR at creation. Internal only,
	// like ExtraLabels: the env-addon cloner records a clone's source here.
	ExtraAnnotations map[string]string `json:"-"`
	// CloneAppRole: the env-scoped clone's source connects as a
	// non-superuser, so the clone can too. Internal only.
	CloneAppRole bool `json:"-"`
	// External, when set, switches the addon into connect-to-existing
	// mode: no StatefulSet is provisioned; kuso mirrors the user-
	// provided Secret as the addon's <name>-conn so envFromSecrets
	// works the same way as a native addon.
	External *kube.KusoAddonExternal `json:"external,omitempty"`
	// UseInstanceAddon switches the addon into instance-shared mode:
	// kuso creates a per-project database on the shared server (whose
	// admin DSN is registered in the kuso-instance-shared Secret as
	// INSTANCE_ADDON_<UPPER>_DSN_ADMIN) and writes the per-project
	// DSN into <name>-conn. No StatefulSet is provisioned.
	UseInstanceAddon string `json:"useInstanceAddon,omitempty"`
	// Pooler enables the opt-in PgBouncer pooler at create time.
	// Nil = no pooler.
	Pooler *kube.KusoAddonPooler `json:"pooler,omitempty"`
	// Placement pins the new addon's pods. The env-addon cloner carries the
	// source's (already validated) one.
	Placement *kube.KusoPlacement `json:"-"`
	// Resources replaces the requests and limits Size gives, SingleNode lets
	// the replicas of an HA postgres share a node, and WebUI opens the
	// addon's own console through kuso. kuso.yml only.
	Resources  map[string]any `json:"-"`
	SingleNode bool           `json:"-"`
	WebUI      bool           `json:"-"`
	// TLS opts a native kind=postgres addon into in-cluster wire TLS.
	// "" / "disable" (default) = plaintext + sslmode=disable. "require"
	// = serve TLS + sslmode=require, for apps that mandate encrypted
	// DB connections. Ignored for non-postgres / external / instance.
	TLS string `json:"tls,omitempty"`
	// SyncReplication makes a commit on an HA postgres wait for a standby:
	// "off" (default), "preferred" (skipped while no standby is up) or
	// "required" (writes wait until one is).
	SyncReplication string `json:"syncReplication,omitempty"`
	// ExternalCredentials creates the source Secret that External mirrors,
	// instead of requiring one to exist already. Without it, connecting a
	// managed database meant producing a namespace Secret by hand — there
	// is no kuso verb for that (`kuso secret set` writes a service-scoped
	// env var), so the documented path ended at raw kubectl. Mutually
	// exclusive with External.
	ExternalCredentials map[string]string `json:"externalCredentials,omitempty"`
	// BackupSchedule: nil = the default (postgres/mysql/mongodb get a
	// nightly dump once backup S3 is configured); "" = no scheduled
	// backups; otherwise a 5-field cron expression.
	BackupSchedule *string `json:"backupSchedule,omitempty"`
	// Restore makes this the target of a point-in-time restore. Internal
	// only: AddRestored fills it.
	Restore *restoreSource `json:"-"`
	// reattach is the whole spec of an addon brought back over its kept
	// data (Service.Reattach).
	reattach *kube.KusoAddonSpec
	// upgradeFrom is the addon this one is an upgrade copy of
	// (AddUpgradeTarget).
	upgradeFrom *kube.KusoAddon
}

// CRName builds the addon CR name from a project + a name that may
// be either the short form ("pg") or the already-qualified form
// ("alpha-pg"). Idempotent: passing an already-prefixed name returns
// it unchanged. Exported because handlers outside this package
// (backups, sql) get the addon arg from URL params and need to be
// tolerant of either form their callers send.
func CRName(project, name string) string {
	if len(name) > len(project)+1 && name[:len(project)+1] == project+"-" {
		return name
	}
	return project + "-" + name
}

// addonCRName is the package-private alias of CRName. Internal
// callers and tests reach for the lowercase name.
func addonCRName(project, name string) string { return CRName(project, name) }

// addonOwnedByProject reports whether a fetched addon CR actually
// belongs to project. CRName tolerates pre-qualified input, so with
// overlapping project names ("foo" vs "foo-bar") a foo-authorized
// caller passing "foo-bar-pg" resolves to foo-bar's CR — the string
// layer cannot disambiguate; only the fetched CR's spec.project (or,
// for older CRs, its project label) can.
func addonOwnedByProject(a *kube.KusoAddon, project string) bool {
	if a == nil {
		return false
	}
	if a.Spec.Project != "" {
		return a.Spec.Project == project
	}
	return a.Labels[kube.LabelProject] == project
}

// GetOwned fetches the addon CR for (project, name) and verifies it
// belongs to project. A CR that exists under the resolved name but is
// owned by another project returns ErrNotFound — same as a missing CR,
// so existence isn't leaked. Exported so HTTP handlers can gate routes
// whose implementations fetch by CR name in sibling files (secret
// keys/values, public-tcp, repair, instance resync) without repeating
// the ownership rule per handler.
func (s *Service) GetOwned(ctx context.Context, project, name string) (*kube.KusoAddon, error) {
	ns := s.nsFor(ctx, project)
	a, err := s.Kube.GetKusoAddon(ctx, ns, addonCRName(project, name))
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("%w: addon %s/%s", ErrNotFound, project, name)
		}
		return nil, fmt.Errorf("get addon: %w", err)
	}
	if !addonOwnedByProject(a, project) {
		return nil, fmt.Errorf("%w: addon %s/%s", ErrNotFound, project, name)
	}
	return a, nil
}

// ShortName is the inverse of CRName: strip the "<project>-" prefix
// if it's there. Useful for paths that key on the short name (S3
// backup prefixes, helm chart .Values.name).
func ShortName(project, name string) string {
	prefix := project + "-"
	if len(name) > len(prefix) && name[:len(prefix)] == prefix {
		return name[len(prefix):]
	}
	return name
}

// ConnSecretName returns the conn-secret name for an addon CR.
// Exported for the same reason as CRName.
func ConnSecretName(addonCR string) string { return addonCR + "-conn" }

// connSecretName is the package-private alias.
func connSecretName(addonCR string) string { return ConnSecretName(addonCR) }

// List returns every KusoAddon in the project. Routes through the
// typed kube helper so the result is served from the informer cache
// when warm (slice filter, no network call); the previous bespoke
// dynamic-client path bypassed the cache.
func (s *Service) List(ctx context.Context, project string) ([]kube.KusoAddon, error) {
	out, err := s.Kube.ListKusoAddonsByLabels(ctx, s.nsFor(ctx, project), map[string]string{
		kube.LabelProject: project,
	})
	if err != nil {
		return nil, fmt.Errorf("list addons: %w", err)
	}
	return out, nil
}

// listLive lists the project's addons straight from the apiserver,
// bypassing the informer cache.
func (s *Service) listLive(ctx context.Context, project string) ([]kube.KusoAddon, error) {
	raw, err := s.Kube.Dynamic.Resource(kube.GVRAddons).Namespace(s.nsFor(ctx, project)).List(ctx, metav1.ListOptions{
		LabelSelector: kube.LabelSelector(map[string]string{kube.LabelProject: project}),
	})
	if err != nil {
		return nil, fmt.Errorf("list addons: %w", err)
	}
	out := make([]kube.KusoAddon, 0, len(raw.Items))
	for i := range raw.Items {
		var a kube.KusoAddon
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(raw.Items[i].Object, &a); err != nil {
			return nil, fmt.Errorf("decode addon %s: %w", raw.Items[i].GetName(), err)
		}
		out = append(out, a)
	}
	return out, nil
}

// listProjectScoped returns only the project's OWN addons, excluding
// env-scoped clones (preview-pr-N / staging / qa copies minted by
// previewdb.EnsureEnvAddons). Clones carry the project label too, so
// plain List returns them — and any PROJECT-WIDE derivation built from
// that list silently inherits them.
//
// That was a live data-loss bug: refreshEnvSecretsFiltered rebuilds
// every env's envFromSecrets from this list, so a clone conn landed in
// projectAddonSet, failed the base-name allow-set, and was dropped —
// while the PRODUCTION conn matched and was kept. Any addon add/delete
// therefore repointed every staging and preview env at the production
// database.
//
// Use this for anything project-wide. Use List for user-facing reads
// (the UI legitimately shows clones).
func (s *Service) listProjectScoped(ctx context.Context, project string) ([]kube.KusoAddon, error) {
	all, err := s.List(ctx, project)
	if err != nil {
		return nil, err
	}
	out := make([]kube.KusoAddon, 0, len(all))
	for _, a := range all {
		if a.Labels[kube.LabelEnv] != "" {
			continue // env-scoped clone; belongs to one env, not the project
		}
		if detachedInBin(&a) {
			continue
		}
		out = append(out, a)
	}
	return out, nil
}

// ConnSecretsForProject returns the list of addon conn-secret names
// for the project. Called by projects.Service when creating a new env
// (production or custom) so the env starts with envFromSecrets already
// pointing at every existing addon — without this, services added
// after an addon would never get DATABASE_URL/REDIS_URL/etc. injected.
func (s *Service) ConnSecretsForProject(ctx context.Context, project string) ([]string, error) {
	addons, err := s.listProjectScoped(ctx, project)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(addons))
	for _, a := range addons {
		out = append(out, connSecretName(a.Name))
	}
	// Sort for the same reason orderedConnSecrets does: s.List is
	// informer-cache backed, so iteration order is non-deterministic.
	// An unsorted list here means two envs of the same project created
	// moments apart carry the same secrets in different orders — and
	// kube envFrom is last-source-wins on duplicate keys, so a key
	// present in two mounted secrets would resolve differently per env.
	// It also makes the first refreshEnvSecrets after any addon churn
	// look like a real spec diff and roll those pods for nothing.
	slices.Sort(out)
	return out, nil
}

// ReferenceableConnSecrets is ConnSecretsForProject plus env-scoped clones.
//
// The two are deliberately separate. ConnSecretsForProject seeds a new env's
// envFromSecrets, so a clone appearing there mounts one env's private database
// onto another — the leak TestConnSecretsForProject_ExcludesClones guards.
// Name RESOLUTION has the opposite requirement: `${{ db-staging.DATABASE_URL }}`
// names an addon that exists, and refusing it made it impossible to pin a
// staging or preview env to its own database — the very thing clones are for —
// leaving an inline DSN as the only option.
//
// Resolving a name never mounts anything; it only rewrites a ref the user
// wrote by hand into the secretKeyRef it already meant.
func (s *Service) ReferenceableConnSecrets(ctx context.Context, project string) ([]string, error) {
	all, err := s.List(ctx, project)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(all))
	for _, a := range all {
		out = append(out, connSecretName(a.Name))
	}
	slices.Sort(out)
	return out, nil
}

// pgIdentRe matches an unquoted Postgres identifier: a letter or
// underscore, then letters/digits/underscore/$, capped at Postgres's
// 63-byte NAMEDATALEN limit. Deliberately ASCII-only — Postgres accepts
// more, but every extra character we admit is one that has to survive
// quoting in DDL we execute as superuser, and no real addon needs them.
var pgIdentRe = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_$]{0,62}$`)

var drillDatabaseRe = regexp.MustCompile(`^kuso_drill_[0-9]{10}$`)

var s3BucketRe = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)

// validDatabaseName gates KusoAddon.spec.database. Empty is allowed —
// the field is optional and the charts derive a default from the addon
// name when it's unset. Any non-empty value must be a plain Postgres
// identifier, because it reaches DDL executed as the addon superuser
// (EnsureBrowserRole) where identifiers cannot be parameter-bound.
func validDatabaseName(s string) bool {
	if s == "" {
		return true
	}
	return pgIdentRe.MatchString(s)
}

// validateStorageSize gates KusoAddon.spec.storageSize. Empty is
// allowed — the chart derives a default from the t-shirt `size`.
//
// A non-empty value must parse as a Kubernetes quantity AND contain no
// whitespace. ParseQuantity alone is not sufficient protection: the
// danger is not a malformed quantity but a value carrying a newline,
// which lets a YAML block scalar break out of its field and inject a
// whole extra manifest. Rejecting whitespace outright is what closes
// that, and it costs nothing — no legitimate quantity contains any.
func validateStorageSize(s string) error {
	if s == "" {
		return nil
	}
	if strings.ContainsAny(s, " \t\r\n") {
		return fmt.Errorf("storageSize must not contain whitespace")
	}
	q, err := resource.ParseQuantity(s)
	if err != nil {
		return fmt.Errorf("storageSize %q is not a valid quantity (e.g. 10Gi, 500Mi)", s)
	}
	if q.Sign() <= 0 {
		return fmt.Errorf("storageSize %q must be more than zero (e.g. 10Gi)", s)
	}
	return nil
}

// validateResources lets only quantities through: the chart renders the
// block as it is.
func validateResources(res map[string]any) error {
	for _, section := range []string{"requests", "limits"} {
		values, _ := res[section].(map[string]any)
		for name, v := range values {
			if _, ok := v.(string); !ok || !slices.Contains([]string{"cpu", "memory", "ephemeral-storage"}, name) {
				return fmt.Errorf("%w: resources.%s.%s %v: want a quantity of cpu, memory or ephemeral-storage (e.g. 250m, 512Mi)", ErrInvalid, section, name, v)
			}
		}
	}
	if err := kube.CheckResources(res); err != nil {
		return fmt.Errorf("%w: %s", ErrInvalid, err.Error())
	}
	return nil
}

// addonVersionRe is the OCI tag grammar. spec.version is interpolated
// inside a quoted `image:` line in every engine template, so a quote or
// newline would let it inject extra manifests into the helm release.
var addonVersionRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// Add creates a KusoAddon CR and refreshes every env's envFromSecrets
// list to include the new addon's connection secret.
func (s *Service) Add(ctx context.Context, project string, req CreateAddonRequest) (*kube.KusoAddon, error) {
	return s.add(ctx, project, req, false)
}

// CheckAdd reports what Add would refuse req for, and Update the settings in
// then, without writing anything. Data kept from a deleted addon is left to
// ListRetained.
func (s *Service) CheckAdd(ctx context.Context, project string, req CreateAddonRequest, then *UpdateAddonRequest) error {
	addon, err := s.add(ctx, project, req, true)
	if err != nil || then == nil {
		return err
	}
	return s.updateMutation(ctx, s.nsFor(ctx, project), project, req.Name, *then, nil)(addon)
}

func (s *Service) add(ctx context.Context, project string, req CreateAddonRequest, checkOnly bool) (*kube.KusoAddon, error) {
	if err := validateCreateShape(req); err != nil {
		return nil, err
	}
	req.Variant = NormVariant(req.Variant)
	// SECURITY: spec.database is interpolated into DDL that runs as the
	// addon's Postgres SUPERUSER (see EnsureBrowserRole / the backup
	// path). Identifiers can't be bound as parameters, so the only
	// defenses are quoting at the sink and a strict charset here.
	// Reject at the boundary so a bad value never reaches the CR —
	// previously this field was copied verbatim into the spec.
	if err := validateCreateBackup(req); err != nil {
		return nil, err
	}
	if !validDatabaseName(req.Database) {
		return nil, fmt.Errorf("%w: database must be a valid Postgres identifier "+
			"(letter or underscore, then letters/digits/underscore/$, max 63 chars)", ErrInvalid)
	}
	// The backup job drops a day-old database of this name as the leftover of
	// a killed restore drill, and never dumps one.
	if len(req.ExtraLabels) == 0 && drillDatabaseRe.MatchString(req.Database) {
		return nil, fmt.Errorf("%w: database %q is a name kuso uses for restore drills; pick another", ErrInvalid, req.Database)
	}
	// For s3 the field is the bucket name, which reaches the MinIO init
	// shell and IAM policy JSON (K8S-10/A14). `$` and upper case pass the
	// Postgres rule but are not valid bucket names.
	if req.Kind == "s3" && req.Database != "" && !s3BucketRe.MatchString(req.Database) {
		return nil, fmt.Errorf("%w: an s3 bucket name must be 3-63 lowercase letters, digits, dots or hyphens, starting and ending with a letter or digit", ErrInvalid)
	}
	// SECURITY: storageSize is rendered into 15 addon manifests. Emitted
	// unvalidated, a YAML block scalar carrying a newline + `---` injects
	// a COMPLETE separate Kubernetes object into the helm release — a
	// privileged hostPID Pod was reproducible this way, and Helm's
	// kind-ordering installs it before the StatefulSet. The chart helper
	// now regex-guards this too, but reject it here so the user gets a
	// clear 400 instead of a silent fallback to the t-shirt default.
	if err := validateStorageSize(req.StorageSize); err != nil {
		return nil, fmt.Errorf("%w: %s", ErrInvalid, err.Error())
	}
	if err := validateResources(req.Resources); err != nil {
		return nil, err
	}
	if len(req.ExtraLabels) == 0 {
		if err := s.validatePlacement(ctx, req.Placement); err != nil {
			return nil, err
		}
	}
	if req.Version != "" && !addonVersionRe.MatchString(req.Version) {
		return nil, fmt.Errorf("%w: version must be an image tag (letters, digits, '.', '_', '-'; max 128 chars)", ErrInvalid)
	}
	if req.Pooler != nil {
		if err := validatePooler(*req.Pooler); err != nil {
			return nil, err
		}
	}
	if req.External == nil && req.UseInstanceAddon == "" && len(req.ExternalCredentials) == 0 {
		if err := checkEngineVersion(req.Kind, req.Version); err != nil {
			return nil, err
		}
	}
	if req.Version == "" && req.External == nil && req.UseInstanceAddon == "" {
		req.Version = DefaultAddonVersion(req.Kind, req.HA)
	}
	// Validate before any side effect: a 400 after createExternalSecret
	// left an orphan <fqn>-external Secret holding plaintext credentials.
	if req.TLS != "" && req.TLS != "disable" && req.TLS != "require" {
		return nil, fmt.Errorf("%w: tls must be \"disable\" or \"require\"", ErrInvalid)
	}
	if req.TLS == "require" && req.Kind != "postgres" {
		return nil, fmt.Errorf("%w: tls=require only supports kind=postgres", ErrInvalid)
	}
	if req.External != nil && req.External.SecretName != "" && req.UseInstanceAddon != "" {
		return nil, fmt.Errorf("%w: external and useInstanceAddon are mutually exclusive", ErrInvalid)
	}
	// Mirror the kusoaddon chart's unsupported.yaml guard: these kinds
	// have no -ha template, so ha=true would fail helm rendering after
	// the CR is written (a wedged addon the user has to delete). Refuse
	// at the API boundary instead. external / useInstanceAddon bypass
	// provisioning entirely, so ha is moot on those paths — same
	// conditions the chart guard applies.
	isExternal := len(req.ExternalCredentials) > 0 || (req.External != nil && req.External.SecretName != "")
	if req.HA && noHAKinds[req.Kind] && !isExternal && req.UseInstanceAddon == "" {
		return nil, fmt.Errorf("%w: kind %q does not support ha=true — no HA template exists; set ha=false or use an HA-capable kind (postgres, redis, nats)", ErrInvalid, req.Kind)
	}
	if req.UseInstanceAddon != "" && req.Kind != "postgres" {
		return nil, fmt.Errorf("%w: useInstanceAddon only supports kind=postgres", ErrInvalid)
	}
	if req.TLS == "require" {
		if msg := tlsRequireUnsupported(isExternal, req.UseInstanceAddon); msg != "" {
			return nil, fmt.Errorf("%w: %s", ErrInvalid, msg)
		}
	}
	// An env's copy keeps what its source has (CopyPooler), and so does the
	// target of a major upgrade.
	keepsSource := req.upgradeFrom != nil && plainPoolerWithTLS(req.upgradeFrom.Spec)
	if len(req.ExtraLabels) == 0 && !keepsSource && !isExternal && plainPoolerWithTLS(kube.KusoAddonSpec{TLS: req.TLS, Pooler: req.Pooler, HA: req.HA, UseInstanceAddon: req.UseInstanceAddon}) {
		return nil, fmt.Errorf("%w: %s", ErrInvalid, errPlainPooler)
	}
	if err := checkSyncReplication(req.SyncReplication, req.Kind, req.HA && !isExternal && req.UseInstanceAddon == ""); err != nil {
		return nil, err
	}
	if err := checkVariant(req, isExternal); err != nil {
		return nil, err
	}
	if err := s.checkVariantArch(ctx, req); err != nil {
		return nil, err
	}
	// Project CR always lives in the home namespace. We also need its
	// UID for the ownerReferences cascade below — so kube garbage-
	// collects the addon CR (and the helm release that owns the
	// StatefulSet + connection Secret) when the project is deleted.
	// Without this, Project.Delete had to enumerate-and-cascade
	// addons by hand (T1-C in de74a24); the manual sweep is fragile
	// across operator versions.
	projectCR, err := s.Kube.GetKusoProject(ctx, s.Namespace, project)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("%w: project %s", ErrNotFound, project)
		}
		return nil, fmt.Errorf("preflight project: %w", err)
	}
	ns := s.nsFor(ctx, project)
	fqn := addonCRName(project, req.Name)
	if existing, err := s.Kube.GetKusoAddon(ctx, ns, fqn); err == nil && existing != nil {
		if existing.DeletionTimestamp != nil {
			return nil, fmt.Errorf("%w: addon %s/%s is still being deleted; retry in a few seconds", ErrConflict, project, req.Name)
		}
		return nil, fmt.Errorf("%w: addon %s/%s already exists", ErrConflict, project, req.Name)
	} else if err != nil && !apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("preflight addon: %w", err)
	}
	if !checkOnly {
		opCtx, done, err := s.beginOp(ctx, ns, fqn, addonop.Create, 5*time.Minute)
		if err != nil {
			return nil, err
		}
		defer done()
		ctx = opCtx
	}
	if err := s.checkReleaseName(ctx, ns, fqn, req.ExtraLabels[kube.LabelEnv] != ""); err != nil {
		return nil, err
	}
	if err := s.checkProjectNameOverlap(ctx, ns, project, fqn); err != nil {
		return nil, err
	}
	if checkOnly {
		if isExternal && len(req.ExternalCredentials) == 0 {
			if _, err := s.externalSource(ctx, ns, fqn, req.External); err != nil {
				return nil, externalSourceError(err, req.External, ns)
			}
		}
		return &kube.KusoAddon{Spec: kube.KusoAddonSpec{
			Project: project, Kind: req.Kind, Version: req.Version, Size: req.Size, HA: req.HA, StorageSize: req.StorageSize,
			Database: req.Database, TLS: req.TLS, SyncReplication: req.SyncReplication, External: req.External, UseInstanceAddon: req.UseInstanceAddon, Pooler: req.Pooler,
		}}, nil
	}
	// A deleted native addon keeps its data PVC; re-adding the name would
	// silently mount that old data (and crash-loop a new engine version
	// against an old data directory).
	// A PR preview or branch env clone is the exception: an earlier one's leftovers are
	// stale by definition, so purge them rather than leave the preview
	// without a database.
	pvcs, err := s.retainedPVCsForAddon(ctx, ns, fqn)
	if err != nil {
		return nil, fmt.Errorf("check for retained data: %w", err)
	}
	if len(pvcs) > 0 && req.reattach == nil {
		if req.ExtraLabels["kuso.sislelabs.com/preview-pr"] == "" && req.ExtraLabels[kube.LabelPreviewBranch] == "" {
			return nil, fmt.Errorf("%w: data from a previous %s still exists (%s) — bring it back with: kuso project addon reattach %s %s --confirm %s, pick another name, or remove it for good with: kuso project addon delete %s %s --purge-data", ErrConflict, req.Name, strings.Join(pvcs, ", "), project, req.Name, req.Name, project, req.Name)
		}
		if err := s.PurgeNativeData(ctx, ns, fqn); err != nil {
			return nil, fmt.Errorf("remove the data of an earlier %s: %w", req.Name, err)
		}
	}

	size := req.Size
	if size == "" {
		size = DefaultSize(req.Kind)
	}
	labels := map[string]string{
		"kuso.sislelabs.com/project":    project,
		"kuso.sislelabs.com/addon":      req.Name,
		"kuso.sislelabs.com/addon-kind": req.Kind,
	}
	for k, v := range req.ExtraLabels {
		labels[k] = v
	}
	// Cascade-delete the addon CR (and its helm release → StatefulSet +
	// conn Secret) when the project is deleted — but ONLY when the addon
	// lands in the same namespace as the project CR. A cross-namespace
	// ownerRef (custom execution namespace ≠ home) is invalid and makes
	// the GC churn the addon seconds after create; Project.DeleteWithOptions
	// enumerates-and-cascades addons by ns+label in that case. See
	// kube.ProjectOwnerRefsForChild.
	var projUID string
	if projectCR != nil {
		projUID = string(projectCR.UID)
	}
	if req.ImagePin == nil {
		req.ImagePin = variantPin(req.Variant, req.Version)
	}
	// Resolve externalCredentials into a real Secret BEFORE the CR is built —
	// spec.external is captured below, and resync-external later reads the
	// name from there.
	if len(req.ExternalCredentials) > 0 {
		if req.External != nil && req.External.SecretName != "" {
			return nil, fmt.Errorf("%w: external and externalCredentials are mutually exclusive — "+
				"externalCredentials creates the source Secret, external adopts an existing one", ErrInvalid)
		}
		if req.UseInstanceAddon != "" {
			return nil, fmt.Errorf("%w: externalCredentials and useInstanceAddon are mutually exclusive", ErrInvalid)
		}
		if !hasConnectionURL(req.ExternalCredentials) {
			return nil, fmt.Errorf("%w: externalCredentials needs a connection URL "+
				"(one of %s) — services read it as the addon's primary DSN",
				ErrInvalid, strings.Join(connectionURLKeys, ", "))
		}
		login := map[string][]byte{}
		for k, v := range req.ExternalCredentials {
			login[k] = []byte(v)
		}
		if err := fillPoolerLogin(req.Pooler, login); err != nil {
			return nil, err
		}
		secretName, err := s.createExternalSecret(ctx, ns, project, fqn, req.ExternalCredentials)
		if err != nil {
			return nil, fmt.Errorf("create external secret: %w", err)
		}
		req.External = &kube.KusoAddonExternal{SecretName: secretName}
	}

	owners := kube.ProjectOwnerRefsForChild(project, projUID, ns, s.Namespace)
	addon := &kube.KusoAddon{
		ObjectMeta: metav1.ObjectMeta{
			Name:            fqn,
			Labels:          labels,
			Annotations:     req.ExtraAnnotations,
			OwnerReferences: owners,
		},
		Spec: kube.KusoAddonSpec{
			Project:          project,
			Kind:             req.Kind,
			Version:          req.Version,
			Size:             size,
			HA:               req.HA,
			StorageSize:      req.StorageSize,
			Database:         req.Database,
			Variant:          req.Variant,
			ImagePin:         req.ImagePin,
			External:         req.External,
			UseInstanceAddon: req.UseInstanceAddon,
			Pooler:           req.Pooler,
			Placement:        req.Placement,
			Resources:        req.Resources,
			SingleNode:       req.SingleNode,
			TLS:              req.TLS,
			SyncReplication:  req.SyncReplication,
			Backup:           s.createBackup(ctx, CRName(project, req.Name), req),
			AppRole:          newAddonGetsAppRole(req, isExternal),
		},
	}
	if req.WebUI {
		addon.Spec.WebUI = &kube.KusoAddonWebUI{Enabled: true}
	}
	if req.Restore != nil {
		req.Restore.apply(&addon.Spec)
	}
	if req.upgradeFrom != nil {
		carryUpgrade(&addon.Spec, req.upgradeFrom)
	}
	if req.reattach != nil {
		addon.Spec = *req.reattach
	}
	if req.External != nil && req.External.SecretName != "" {
		if err := s.mirrorExternalSecret(ctx, ns, project, fqn, req.External, req.Pooler); err != nil {
			return nil, externalSourceError(err, req.External, ns)
		}
	}
	createdInstanceDB := false
	if req.UseInstanceAddon != "" {
		if req.Kind != "postgres" {
			return nil, fmt.Errorf("%w: useInstanceAddon only supports kind=postgres", ErrInvalid)
		}
		createdInstanceDB, _, err = s.provisionInstanceConn(ctx, instanceConn{ns: ns, fqn: fqn, project: project, name: req.Name, instance: req.UseInstanceAddon})
		if err != nil {
			return nil, fmt.Errorf("provision instance addon db: %w", err)
		}
		if addon.Labels[kube.LabelEnv] == "" {
			s.carryTenantBackups(ctx, ns, projUID, addon, !createdInstanceDB)
		}
	}
	autoMounts := addon.Labels[kube.LabelEnv] == "" && addon.AutoMounts()
	if autoMounts {
		if why := s.mountConflict(ctx, ns, project, connSecretName(fqn), req.Kind); why != "" {
			holdMount(addon, why)
		}
	}
	// Clones, restored copies and held addons are not fanned out; see below.
	var owed *pendingMounts
	if addon.Labels[kube.LabelEnv] == "" && addon.AutoMounts() {
		if owed, err = s.owe(ctx, project, pendingMounts{Added: []string{ShortName(project, fqn)}}); err != nil {
			s.cleanupAddSideEffects(ctx, ns, fqn, project, req, createdInstanceDB)
			return nil, err
		}
	}
	created, err := createAddon(ctx, s, ns, addon)
	if err != nil {
		s.clearMounts(ctx, project, owed)
		if apierrors.IsAlreadyExists(err) {
			// A concurrent create won the race between our existence
			// preflight and this write. Do NOT clean up the side effects
			// above — same name means same conn secret / instance DB, so
			// they now serve the winner's CR. Same message as the
			// preflight so the client sees one conflict shape.
			return nil, fmt.Errorf("%w: addon %s/%s already exists", ErrConflict, project, req.Name)
		}
		// The CR never landed, but the side effects above (mirrored conn
		// secret, instance database + role) did — without cleanup they'd
		// linger with no addon owning them, and a later re-create would
		// silently adopt the stale state. Best-effort; failures are
		// logged as an orphan trail.
		s.cleanupAddSideEffects(ctx, ns, fqn, project, req, createdInstanceDB)
		return nil, err
	}
	if req.UseInstanceAddon != "" {
		// Dropped while this was provisioned (instancepg.Disable, which looks
		// for tenants once more after dropping it).
		if _, derr := s.instanceAdminDSN(ctx, req.UseInstanceAddon); errors.Is(derr, ErrInvalid) {
			if err := s.Kube.DeleteKusoAddon(ctx, ns, fqn); err != nil && !apierrors.IsNotFound(err) {
				derr = errors.Join(derr, err)
			}
			s.clearMounts(ctx, project, owed)
			return nil, fmt.Errorf("%w: the shared server was disabled meanwhile: %w", ErrConflict, derr)
		}
	}
	// Env-scoped addons (preview-DB clones, which carry a preview-pr env
	// label) must NOT be fanned out project-wide. refreshEnvSecrets walks
	// every env in the project, and the clone's conn secret isn't in the
	// subscription allow-set the filter knows about, so it gets passed
	// through onto EVERY env — leaking e.g. db-pr-35-conn into production
	// frontend and into services that don't subscribe to the db addon.
	// The clone is env-scoped: the PR-N preview envs wire its conn
	// themselves (the dispatcher's swapPGCloneSecrets), so leave placement
	// to that path and skip the project-wide refresh here.
	if created.Labels[kube.LabelEnv] != "" {
		return created, nil
	}
	if created.AutoMounts() {
		if created, err = s.holdIfRaced(ctx, ns, project, created); err != nil {
			return created, fmt.Errorf("%w: addon created but not mounted anywhere: %w", ErrEnvRefresh, err)
		}
	}
	if err := s.cloneForOwnEnvs(ctx, ns, project, created); err != nil {
		return created, fmt.Errorf("%w: addon created but not mounted anywhere: %w", ErrEnvRefresh, err)
	}
	// Mounting an addon whose keys a service already has (a second database,
	// a restored copy of one) would repoint running services.
	if !created.AutoMounts() {
		s.clearMounts(ctx, project, owed)
		return created, nil
	}
	if err := s.settleMounts(ctx, project, owed, func(ctx context.Context) error {
		return s.refreshEnvSecrets(ctx, project, connSecretName(created.Name))
	}); err != nil {
		return created, fmt.Errorf("addon created, but not yet wired into every env: %w", err)
	}
	return created, nil
}

// ProvisionInstanceAddon provisions the per-project database + <addon>-conn
// secret for an instance-shared addon (spec.useInstanceAddon) that already
// has a CR but no backing DB — e.g. an env-group clone, which writes the CR
// directly via Kube.CreateKusoAddon and so bypasses Add's provisioning path.
// It mirrors the sequence Add runs at addons.go for a useInstanceAddon
// request: instanceAdminDSN -> provisionInstanceAddonDB ->
// writeInstanceAddonConnSecret. addonShort is the cloned addon's short name
// (its CR is <project>-<addonShort>); instanceName is the shared instance the
// clone points at (clone.Spec.UseInstanceAddon).
//
// Idempotent: the password of an existing <addon>-conn secret is re-asserted,
// so a retry of a partially-completed clone is safe.
func (s *Service) ProvisionInstanceAddon(ctx context.Context, project, addonShort, instanceName string) error {
	ns := s.nsFor(ctx, project)
	fqn := addonCRName(project, addonShort)
	if _, _, err := s.provisionInstanceConn(ctx, instanceConn{ns: ns, fqn: fqn, project: project, name: addonShort, instance: instanceName}); err != nil {
		if errors.Is(err, ErrConflict) {
			return err
		}
		return fmt.Errorf("%w: provision instance addon db: %w", ErrInvalid, err)
	}
	return nil
}

// PreflightEnvClone runs the checks Add applies before an env-group clone's CR
// is written directly (env groups bypass Add). It refuses when data from an
// earlier addon of the same name survived: a native clone would mount the
// retained PVC (with the conn Secret's old password), and an instance clone
// would re-adopt the old database through its surviving conn Secret or
// ownership stamp. instanceName is the clone's spec.useInstanceAddon.
func (s *Service) PreflightEnvClone(ctx context.Context, project, addonShort, instanceName string) error {
	ns := s.nsFor(ctx, project)
	fqn := addonCRName(project, addonShort)
	if err := s.checkReleaseName(ctx, ns, fqn, true); err != nil {
		return err
	}
	pvcs, err := s.retainedPVCsForAddon(ctx, ns, fqn)
	if err != nil {
		return fmt.Errorf("check for retained data: %w", err)
	}
	if len(pvcs) > 0 {
		return fmt.Errorf("%w: data from a previous %s still exists (%s) — purge it or pick another env name", ErrConflict, fqn, strings.Join(pvcs, ", "))
	}
	if instanceName == "" {
		return nil
	}
	if _, err := s.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, connSecretName(fqn), metav1.GetOptions{}); err == nil {
		return fmt.Errorf("%w: conn secret %s from a previous %s still exists — it points at that addon's database", ErrConflict, connSecretName(fqn), fqn)
	} else if !apierrors.IsNotFound(err) {
		return fmt.Errorf("check conn secret: %w", err)
	}
	adminDSN, err := s.instanceAdminDSN(ctx, instanceName)
	if err != nil {
		return err
	}
	exists, err := instanceDBExists(ctx, adminDSN, pgIdentifier(project, addonShort))
	if err != nil {
		return err
	}
	if exists {
		return fmt.Errorf("%w: database %s from a previous %s still exists on the shared instance server", ErrConflict, pgIdentifier(project, addonShort), fqn)
	}
	return nil
}

// CleanupInstanceAddon rolls back the durable side effects
// ProvisionInstanceAddon creates for an instance-shared addon
// (spec.useInstanceAddon): the per-project database + login role on the
// shared server and the <addon>-conn secret. It's the teardown mirror of
// ProvisionInstanceAddon, exposed so callers that provision a clone's
// instance addon by hand (env-group create/delete) can undo it on partial
// failure — the same way cleanupAddSideEffects undoes Add's provisioning
// when the CR write fails.
//
// addonShort is the cloned addon's short name (its CR is
// <project>-<addonShort>). The shared instance to target is read from the
// addon CR's spec.useInstanceAddon; if the CR is already gone we fall
// through and only drop the conn secret (nothing else to key the admin DSN
// off). Best-effort + not-found-safe throughout: every failure is logged
// so an operator has an orphan trail, and we return nil so the caller's
// rollback loop never aborts. Runs on a cancel-shielded context so an
// aborted request still cleans up after itself.
func (s *Service) CleanupInstanceAddon(ctx context.Context, project, addonShort string) error {
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()

	ns := s.nsFor(cctx, project)
	fqn := addonCRName(project, addonShort)

	// Resolve the shared instance name from the CR before it (possibly)
	// gets deleted by the caller's CR-teardown loop. Best-effort: if the
	// CR is gone we can still drop the conn secret below.
	var instanceName string
	if s.Kube != nil {
		if a, err := s.Kube.GetKusoAddon(cctx, ns, fqn); err == nil && a != nil {
			instanceName = a.Spec.UseInstanceAddon
		}
	}

	// Drop the per-project DB + role on the shared server. Needs the admin
	// DSN, which we can only build if we recovered the instance name.
	if instanceName == "" {
		slog.Default().Warn("instance-addon cleanup: could not resolve shared instance (CR gone?); per-project DB/role may be orphaned",
			"project", project, "addon", addonShort)
	} else {
		adminDSN, err := s.instanceAdminDSN(cctx, instanceName)
		if err == nil {
			err = s.dropInstanceAddonDB(cctx, adminDSN, project, addonShort)
		}
		if err != nil {
			// The conn Secret stays: it is what leads an operator (and
			// kuso's orphan check) to the database.
			return fmt.Errorf("the database of %s on the shared server %s was not dropped: %w", fqn, instanceName, err)
		}
	}
	return s.deleteCloneConnSecret(cctx, ns, fqn)
}

// cleanupAddSideEffects rolls back the durable side effects Add
// provisions BEFORE the CR write (mirrored external conn secret,
// instance-shared database + role + conn secret) when the CR create
// itself fails. Best-effort: every failure is logged so an operator has
// an orphan trail, and nothing here masks the original create error.
// Runs on a cancel-shielded context so an aborted request still cleans
// up after itself. The instance database is dropped only when this Add
// created it (createdInstanceDB); a re-add that reattached a kept DB
// must leave it, since it holds the project's data.
func (s *Service) cleanupAddSideEffects(ctx context.Context, ns, fqn, project string, req CreateAddonRequest, createdInstanceDB bool) {
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	// A create error doesn't prove the CR write didn't land: a client-side
	// context deadline (or a transport error) can fire AFTER the apiserver
	// already persisted the object. Destroying the instance DB / conn secret
	// under a live CR would silently corrupt a committed addon. So re-GET
	// first — only clean up when the CR is confirmed absent. On a GET error
	// we can't confirm absence either, so we skip (leave an orphan trail
	// rather than risk data loss); the createAddon error is still returned.
	if s.Kube != nil {
		if _, gerr := s.Kube.GetKusoAddon(cctx, ns, fqn); gerr == nil {
			slog.Default().Warn("addon create returned an error but the CR is present; skipping side-effect cleanup to avoid destroying a committed addon",
				"project", project, "addon", req.Name)
			return
		} else if !apierrors.IsNotFound(gerr) {
			slog.Default().Warn("addon create failed; could not confirm CR absence, skipping side-effect cleanup (possible orphan)",
				"project", project, "addon", req.Name, "err", gerr)
			return
		}
	}
	hasExternal := req.External != nil && req.External.SecretName != ""
	if (hasExternal || req.UseInstanceAddon != "") && s.Kube != nil && s.Kube.Clientset != nil {
		if err := s.Kube.Clientset.CoreV1().Secrets(ns).Delete(cctx, connSecretName(fqn), metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			slog.Default().Warn("addon create failed; conn-secret cleanup failed (orphaned)",
				"project", project, "addon", req.Name, "secret", connSecretName(fqn), "err", err)
		}
	}
	if req.UseInstanceAddon != "" && createdInstanceDB {
		adminDSN, err := s.instanceAdminDSN(cctx, req.UseInstanceAddon)
		if err == nil {
			err = s.dropInstanceAddonDB(cctx, adminDSN, project, req.Name)
		}
		if err != nil {
			slog.Default().Warn("addon create failed; instance-DB cleanup failed (orphaned on shared server)",
				"project", project, "addon", req.Name, "err", err)
		}
	}
}

// UpdateAddonRequest is the partial-update body. Pointer fields
// distinguish "leave alone" (nil) from "set to zero". The kuso UI
// uses this for the addon Settings tab — version bump, size change,
// HA toggle, storage resize, backup schedule.
type UpdateAddonRequest struct {
	Version     *string            `json:"version,omitempty"`
	Size        *string            `json:"size,omitempty"`
	HA          *bool              `json:"ha,omitempty"`
	StorageSize *string            `json:"storageSize,omitempty"`
	Database    *string            `json:"database,omitempty"`
	Backup      *UpdateBackupPatch `json:"backup,omitempty"`
	// Pooler toggles the opt-in PgBouncer pooler. Nil = leave alone.
	Pooler *AddonPoolerPatch `json:"pooler,omitempty"`
	// TLS flips in-cluster wire TLS on a kind=postgres addon
	// ("disable" | "require"). Safe on a live addon: only the pod
	// template + conn secret re-render, the data PVC is untouched.
	// Subscribed envs must restart to pick up the new sslmode (envFrom
	// resolves at container start). Nil = leave alone.
	TLS *string `json:"tls,omitempty"`
	// SyncReplication: see CreateAddonRequest. Nil = leave alone.
	SyncReplication *string `json:"syncReplication,omitempty"`
	// WebUI opens or closes the addon's own console. kuso.yml only.
	WebUI *bool `json:"-"`
}

// DefaultBackupRetentionDays mirrors the CRD default and the chart's
// fallback. RetentionDays 0 is "keep forever", never "unset".
const DefaultBackupRetentionDays = 14

// UpdateBackupPatch carries the per-addon backup schedule + retention.
// Pointer fields so callers can update one knob at a time. Setting
// Schedule = "" disables the cronjob (chart drops the resource); it's
// the canonical way to turn off scheduled backups via API.
type UpdateBackupPatch struct {
	Schedule      *string `json:"schedule,omitempty"`
	RetentionDays *int    `json:"retentionDays,omitempty"`
	// Bucket overrides the instance-wide backup bucket for this addon.
	// "" clears the override (back to the instance bucket). Credentials
	// and endpoint still come from the kuso-backup-s3 Secret.
	Bucket *string `json:"bucket,omitempty"`
	Exempt *bool   `json:"exempt,omitempty"`
}

// s3BucketName matches the subset of S3 bucket naming that every
// S3-compatible backend accepts: lowercase letters, digits, dots and
// hyphens, 3..63 chars, starting and ending alphanumeric. Rejecting
// here means a typo surfaces on the API call instead of as a failing
// CronJob hours later.
var s3BucketName = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)

// AddonPoolerPatch toggles the opt-in PgBouncer pooler. Enabled is a
// pointer so a nil AddonPoolerPatch and a {Enabled: nil} are both
// "leave alone"; callers send {Enabled: &true/&false} to set it.
type AddonPoolerPatch struct {
	Enabled *bool `json:"enabled,omitempty"`
	// Pointer semantics as above: nil = leave alone, set = apply.
	ExternalBackend *bool   `json:"externalBackend,omitempty"`
	Host            *string `json:"host,omitempty"`
	Port            *int32  `json:"port,omitempty"`
	PoolSize        *int32  `json:"poolSize,omitempty"`
}

// Update applies the partial UpdateAddonRequest to a KusoAddon CR.
// Unset fields stay as they are. Helm-operator picks up the spec
// change on its next reconcile (or via watch) and re-renders.
func (s *Service) Update(ctx context.Context, project, name string, req UpdateAddonRequest) (*kube.KusoAddon, error) {
	ns := s.nsFor(ctx, project)
	fqn := addonCRName(project, name)
	// RMW with retry-on-409: helm-operator continuously patches
	// .status on the KusoAddon CR every reconcile. A plain
	// GET-mutate-PUT loses the user's edit whenever a status patch
	// lands between the GET and PUT (the previous update() path
	// bumped RV on our stale snapshot and resent, silently
	// overwriting the operator's status block). Same fix shape as
	// F-03 on the service side.
	// An addon no pod of which ever ran has no data directory to clash with,
	// so its version may still change.
	unstarted, err := s.unstartedPods(ctx, ns, project, name, req)
	if err != nil {
		return nil, err
	}
	// Only a change that restarts the database must wait its turn: a GitOps
	// re-apply sends every field, most of them as they are.
	if cur, cerr := s.Kube.GetKusoAddon(ctx, ns, fqn); cerr == nil && addonOwnedByProject(cur, project) && len(unstarted) == 0 && req.restarts(cur) {
		_, done, berr := s.beginOp(ctx, ns, fqn, addonop.Resize, addonop.StartTTL)
		if berr != nil {
			return nil, berr
		}
		defer done()
	}
	updated, err := s.Kube.UpdateKusoAddonWithRetry(ctx, ns, fqn, s.updateMutation(ctx, ns, project, name, req, unstarted))
	if err != nil {
		// updateWithRetry wraps NotFound as the underlying err; unwrap
		// to give the caller a clean sentinel for the 404 path.
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("%w: addon %s/%s", ErrNotFound, project, name)
		}
		return nil, fmt.Errorf("update addon: %w", err)
	}
	if len(unstarted) > 0 {
		if err := s.deletePods(ctx, ns, unstarted); err != nil {
			return nil, err
		}
	}
	// POOLER_* keys of an external addon's conn Secret are computed only
	// at mirror time, so a pooler toggle must re-mirror or
	// ${{ x.POOLER_URL }} stays empty (enable) or points at the deleted
	// pooler Service (disable).
	if req.Pooler != nil && updated.Spec.External != nil && updated.Spec.External.SecretName != "" {
		if err := s.mirrorExternalSecret(ctx, ns, project, fqn, updated.Spec.External, updated.Spec.Pooler); err != nil {
			return nil, fmt.Errorf("addon updated but re-mirroring its conn secret failed (run resync-external): %w", err)
		}
	}
	// Record a revision so the History tab can render + revert addon
	// config changes. Best-effort (the kube write already succeeded).
	// The snapshot is the full mutable config AFTER this change, wrapped
	// as {"patch": ...} so RevertAddon peels it like the service shape:
	// replaying only the fields this edit touched would leave later
	// changes in place on "revert to rev N".
	if s.RecordRevision != nil {
		if snap, merr := json.Marshal(map[string]any{"patch": revisionState(updated.Spec)}); merr == nil {
			s.RecordRevision(ctx, project, "addon", ShortName(project, name), "patch", snap)
		}
	}
	return updated, nil
}

// restarts reports whether the update re-renders cur's own pods.
func (req UpdateAddonRequest) restarts(cur *kube.KusoAddon) bool {
	differs := func(p *string, v string) bool { return p != nil && *p != v }
	// An HA postgres always serves TLS; only its connection URLs change.
	return differs(req.Size, cur.Spec.Size) || differs(req.StorageSize, cur.Spec.StorageSize) || differs(req.TLS, cur.Spec.TLS) && !cur.Spec.HA
}

// revisionState expresses an addon's mutable config as an Update patch
// that, replayed, restores exactly that config.
func revisionState(spec kube.KusoAddonSpec) UpdateAddonRequest {
	size, tls, sync := spec.Size, spec.TLS, spec.SyncReplication
	backup := kube.KusoBackup{RetentionDays: DefaultBackupRetentionDays}
	if spec.Backup != nil {
		backup = *spec.Backup
	}
	pooler := kube.KusoAddonPooler{}
	if spec.Pooler != nil {
		pooler = *spec.Pooler
	}
	return UpdateAddonRequest{
		Size:            &size,
		SyncReplication: &sync,
		TLS:             &tls,
		Backup: &UpdateBackupPatch{
			Schedule:      &backup.Schedule,
			RetentionDays: &backup.RetentionDays,
			Bucket:        &backup.Bucket,
			Exempt:        &backup.Exempt,
		},
		Pooler: &AddonPoolerPatch{
			Enabled:         &pooler.Enabled,
			ExternalBackend: &pooler.ExternalBackend,
			Host:            &pooler.Host,
			Port:            &pooler.Port,
			PoolSize:        &pooler.PoolSize,
		},
	}
}

// RevertAddon replays a stored addon-patch snapshot through Update. The
// snapshot is the {"patch": <UpdateAddonRequest>} shape RecordRevision
// stored. Used by the revisions revert handler.
func (s *Service) RevertAddon(ctx context.Context, project, name string, patch json.RawMessage) error {
	var req UpdateAddonRequest
	if err := json.Unmarshal(patch, &req); err != nil {
		return fmt.Errorf("%w: decode addon revert patch: %v", ErrInvalid, err)
	}
	_, err := s.Update(ctx, project, name, req)
	return err
}

// SetPlacement replaces the addon's placement block. Pass nil to
// clear it (schedule anywhere). Validates that at least one cluster
// node matches the labels — calling code translates that into a
// 422 so the UI can refuse to save when the selector pins to nothing.
func (s *Service) SetPlacement(ctx context.Context, project, name string, p *kube.KusoPlacement) error {
	ns := s.nsFor(ctx, project)
	fqn := addonCRName(project, name)
	if p != nil && len(p.Labels) == 0 && len(p.Nodes) == 0 {
		// Treat the empty struct the same as nil — store no placement.
		p = nil
	}
	// Placement validation is independent of the CR (it asks "does any
	// node match these labels"), so do it once outside the retry loop.
	if err := s.validatePlacement(ctx, p); err != nil {
		return err
	}
	if cur, err := s.Kube.GetKusoAddon(ctx, ns, fqn); err == nil && addonOwnedByProject(cur, project) && !reflect.DeepEqual(cur.Spec.Placement, p) {
		if p != nil {
			if err := s.placementKeepsData(ctx, ns, cur, func(n *corev1.Node) bool { return placement.Matches(p, n.Name, n.Labels) }); err != nil {
				return err
			}
		}
		_, done, err := s.beginOp(ctx, ns, fqn, addonop.Resize, addonop.StartTTL)
		if err != nil {
			return err
		}
		defer done()
	}
	_, err := s.Kube.UpdateKusoAddonWithRetry(ctx, ns, fqn, func(addon *kube.KusoAddon) error {
		// Same ownership guard as Update — see addonOwnedByProject.
		if !addonOwnedByProject(addon, project) {
			return fmt.Errorf("%w: addon %s/%s", ErrNotFound, project, name)
		}
		addon.Spec.Placement = p
		return nil
	})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return fmt.Errorf("%w: addon %s/%s", ErrNotFound, project, name)
		}
		return fmt.Errorf("update addon: %w", err)
	}
	return nil
}

// validatePlacement is the addon-side mirror of the projects-package
// check. We reimplement instead of importing projects because that
// package is a peer (and would create a chunky cycle).
func (s *Service) validatePlacement(ctx context.Context, p *kube.KusoPlacement) error {
	if p == nil || (len(p.Labels) == 0 && len(p.Nodes) == 0) {
		return nil
	}
	if s.Kube == nil || s.Kube.Clientset == nil {
		return nil
	}
	// Informer cache when warm; live LIST otherwise. Same pattern
	// as projects.validatePlacement.
	// MatchesSchedulable: a node nodewatch cordoned (NotReady) or that
	// isn't Ready can't take the addon pod, so pinning to it only
	// satisfies validation.
	if cached, ok := s.Kube.Cache.ListNodes(); ok {
		for _, n := range cached {
			if placement.MatchesSchedulable(p, n) {
				return nil
			}
		}
		return fmt.Errorf("%w: no schedulable cluster node matches placement (labels=%v nodes=%v)", ErrInvalid, p.Labels, p.Nodes)
	}
	nodes, err := s.Kube.Clientset.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return fmt.Errorf("validate placement: list nodes: %w", err)
	}
	for i := range nodes.Items {
		n := &nodes.Items[i]
		if placement.MatchesSchedulable(p, n) {
			return nil
		}
	}
	return fmt.Errorf("%w: no schedulable cluster node matches placement (labels=%v nodes=%v)", ErrInvalid, p.Labels, p.Nodes)
}

// DeleteOptions tunes DeleteWith. PurgeData also removes the data PVCs
// and conn Secret a native addon otherwise keeps; Force deletes an addon
// that variables still reference (CheckUnreferenced).
type DeleteOptions struct {
	PurgeData bool
	Force     bool
}

// Delete removes a KusoAddon CR and refreshes every env's
// envFromSecrets list. The addon's data is retained.
func (s *Service) Delete(ctx context.Context, project, name string) error {
	return s.DeleteWith(ctx, project, name, DeleteOptions{})
}

// DeleteWith is Delete with options.
func (s *Service) DeleteWith(ctx context.Context, project, name string, opts DeleteOptions) error {
	ns := s.nsFor(ctx, project)
	fqn := addonCRName(project, name)
	cr, err := s.Kube.GetKusoAddon(ctx, ns, fqn)
	if err != nil {
		if apierrors.IsNotFound(err) {
			if opts.PurgeData {
				if !opts.Force {
					if err := s.CheckUnreferenced(ctx, project, name); err != nil {
						return err
					}
				}
				return s.purgeRetainedAddonData(ctx, ns, project, fqn)
			}
			return ErrNotFound
		}
		return err
	}
	// Ownership guard — see addonOwnedByProject. Without it a member
	// of project foo could delete foo-bar's addon "pg" by passing the
	// pre-qualified name "foo-bar-pg".
	if !addonOwnedByProject(cr, project) {
		return fmt.Errorf("%w: addon %s/%s", ErrNotFound, project, name)
	}
	if !opts.Force {
		if err := s.CheckUnreferenced(ctx, project, name); err != nil {
			return err
		}
	}
	// A clone goes with its env whatever it is doing, and leaves nothing.
	if !shouldDropInstanceDB(cr.Labels) {
		op := addonop.Delete
		if opts.PurgeData {
			op = addonop.Purge
		}
		var done func()
		if ctx, done, err = s.beginOp(ctx, ns, fqn, op, addonop.StartTTL); err != nil {
			return err
		}
		defer done()
	}
	// Ephemeral clone DB cleanup. An instance-pg clone lives as a
	// database on the SHARED server, so deleting the CR alone orphans it
	// there forever: nothing references it, nothing lists it, and it
	// keeps consuming space. Drop the DB + role BEFORE the CR delete,
	// while we still have its spec.
	//
	// shouldDropInstanceDB decides. It covers per-PR previews AND named
	// env clones (staging/qa from an env-group) — the second case used to
	// be missed, which leaked 16 databases (~155MB) on the production
	// cluster before anyone noticed. A project's OWN addon still retains
	// its data, matching native-addon PVC retain semantics: an accidental
	// delete must not nuke a production database.
	// keepConn: the instance database survived, so its conn Secret stays as
	// the trail the orphan_conn_secret health check keys on.
	keepConn := false
	switch {
	case opts.PurgeData:
		// Before anything else goes: while the CR is there the delete can
		// simply be tried again.
		if err := s.DropInstanceDatabase(ctx, ns, project, cr); err != nil {
			return fmt.Errorf("%w: nothing was deleted, because the database on the shared server could not be dropped (delete without purging the data to keep it): %w", ErrPurge, err)
		}
	case shouldDropInstanceDB(cr.Labels):
		if err := s.DropInstanceDatabase(ctx, ns, project, cr); err != nil {
			// Non-fatal: the CR delete still proceeds so the preview
			// teardown isn't wedged. An operator can reclaim the DB manually.
			keepConn = true
			slog.Default().Warn("addon delete: instance-pg DB NOT dropped (orphaned on shared server; conn secret kept)",
				"project", project, "addon", name, "instance", cr.Spec.UseInstanceAddon, "err", err)
		}
	default:
		if cr.Spec.HA && cr.Spec.Kind == "postgres" {
			if err := HibernateHAPostgres(ctx, s.Kube, ns, fqn); err != nil {
				return err
			}
		}
		s.keepSecrets(ctx, ns, cr)
		s.KeepData(ctx, ns, project, cr)
	}
	owed, err := s.oweMounts(ctx, project, ShortName(project, fqn))
	if err != nil {
		return err
	}
	if err := s.Kube.Dynamic.Resource(kube.GVRAddons).Namespace(ns).
		Delete(ctx, fqn, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
		s.clearMounts(ctx, project, owed)
		return fmt.Errorf("delete addon: %w", err)
	}
	// External addon: the only thing kuso ever held was credentials, so
	// nothing must linger. A native addon keeps its conn secret on purpose
	// (resource-policy: keep, so a delete+re-add over the surviving PVC
	// reuses the password); an external one has no PVC and no data. The
	// mirrored <addon>-conn is always kuso's to remove. The source Secret is
	// removed only when kuso created it from --set (label external-source=
	// true) — one the user adopted with --secret is theirs and stays.
	if cr.Spec.External != nil && cr.Spec.External.SecretName != "" {
		s.deleteExternalSecrets(ctx, ns, fqn, cr.Spec.External.SecretName)
	}
	// A dropped clone leaves no data for its conn Secret to describe, so
	// keep the two in step. The chart annotates the Secret
	// resource-policy: keep to pair with the RETAINED data PVC — a
	// delete+re-add must reuse the original password or the surviving
	// database rejects it. That reasoning does not apply once the
	// database itself is gone: the Secret is then a dangling credential
	// for nothing, and it is exactly what made today's orphans invisible
	// (16 leaked databases each still had a *-conn Secret, so a naive
	// "is anything referencing it" check said yes).
	//
	// The same holds for a NATIVE env clone (a preview's or env group's
	// own StatefulSet): it is meant to go with its env, so its data PVCs
	// go too. Only instance clones used to lose their Secret, so every
	// closed PR left <addon>-pr-N-conn credentials behind. A project's
	// own addon (no clone labels) still keeps both.
	if shouldDropInstanceDB(cr.Labels) {
		if cr.Spec.UseInstanceAddon == "" {
			if err := s.deleteCloneDataPVCs(ctx, ns, fqn); err != nil {
				slog.Default().Warn("clone addon delete: leftover data", "addon", fqn, "namespace", ns, "err", err)
			}
			s.purgeHAPostgres(ctx, ns, fqn)
		}
		if !keepConn {
			if err := s.deleteCloneConnSecret(ctx, ns, fqn); err != nil {
				slog.Default().Warn("clone addon delete: leftover conn secret", "addon", fqn, "namespace", ns, "err", err)
			}
		}
	}
	// Data-safety trail: deleting the addon does NOT delete its data —
	// the StatefulSet's volumeClaimTemplates PVCs are RETAINED. That's
	// inherent to k8s (an STS never garbage-collects its VCT-spawned
	// PVCs, and helm uninstall doesn't own them), not an annotation —
	// the VCT carries none, or addon upgrades would immutable-trap. That's deliberate (an
	// accidental delete shouldn't nuke a production DB), but it's a
	// silent orphan: nothing else records which project owned it, and
	// re-adding an addon with the same name will REUSE the old PVC's
	// stale data. Log it loudly so an operator has a trail to either
	// reclaim the space or know the data will come back on re-add.
	var purgeErr error
	if opts.PurgeData {
		purgeErr = s.PurgeNativeData(ctx, ns, fqn)
	} else if pvcs, _ := s.retainedPVCsForAddon(ctx, ns, fqn); len(pvcs) > 0 {
		slog.Default().Warn("addon deleted; data PVC(s) RETAINED (resource-policy=keep) — re-adding this name is refused until they are purged",
			"project", project, "addon", name, "fqn", fqn, "pvcs", pvcs)
	}
	// Un-subscribe every service in the project from this addon
	// (B3.2 from v0.17.0 audit). Without this, a stale subscription
	// survives addon deletion and auto-re-attaches if the same name
	// is re-added later. Best-effort: a partial failure here doesn't
	// roll back the delete.
	// By the CR's short name: name may be the pre-qualified FQN, which
	// matches neither shape a service records its subscription in.
	// Exclude the just-deleted addon's conn secret: the addon List() in
	// refreshEnvSecrets is served from the eventually-consistent watch
	// cache, which frequently still returns the addon we just deleted.
	// Without this exclude its conn would be re-injected into every env
	// and, once the chart's conn secret is GC'd, the next pod restart
	// fails CreateContainerConfigError on the dangling secret ref.
	//
	// Key on fqn, NOT the short name. connSecretName takes an addon CR
	// name, and every consumer of this map builds its lookup key from
	// the CR name too — orderedConnSecrets and addAddonConn both call
	// connSecretName(a.Name) where a.Name is "<project>-<addon>". Passing
	// the short name here produced "pg-conn" while the lookups asked for
	// "gadgets-pg-conn", so the exclude silently never matched and this
	// guard did nothing at all. Every caller reaches Delete with a short
	// name, so it was defeated on every code path.
	//
	// An env-scoped clone was only ever mounted by envs in its own scope, so
	// only those need rewriting (Add skips the refresh for clones entirely).
	var unsubErr error
	if err := s.settleMounts(ctx, project, owed, func(ctx context.Context) error {
		return errors.Join(
			s.unsubscribeFromAddon(ctx, ns, project, ShortName(project, fqn)),
			s.refreshEnvSecretsScoped(ctx, project, cr.Labels[kube.LabelEnv], nil, map[string]bool{connSecretName(fqn): true}))
	}); err != nil {
		unsubErr = fmt.Errorf("addon deleted, but not yet removed from every env: %w", err)
	}
	if purgeErr != nil {
		return errors.Join(fmt.Errorf("%w: the addon is deleted and part of its data is still there; purge it again: %w", ErrPurgeIncomplete, purgeErr), unsubErr)
	}
	return unsubErr
}

// retainedPVCsForAddon returns the names of PVCs that will survive the
// addon's deletion (StatefulSet data PVCs carry resource-policy=keep).
// A list error is returned, not swallowed: Add relies on this to refuse a
// re-add that would mount stale data, so failing open on an apiserver
// blip let exactly that through.
func (s *Service) retainedPVCsForAddon(ctx context.Context, ns, fqn string) ([]string, error) {
	// Clientset is nil in unit tests that only wire the dynamic client
	// (and on kube-less installs).
	if s.Kube == nil || s.Kube.Clientset == nil {
		return nil, nil
	}
	list, err := s.Kube.Clientset.CoreV1().PersistentVolumeClaims(ns).List(ctx, metav1.ListOptions{
		LabelSelector: addonPVCSelector(fqn),
	})
	if err != nil {
		return nil, fmt.Errorf("list data PVCs of %s: %w", fqn, err)
	}
	out := make([]string, 0, len(list.Items))
	for i := range list.Items {
		if list.Items[i].DeletionTimestamp != nil {
			continue
		}
		out = append(out, list.Items[i].Name)
	}
	// An HA addon's replica PVCs belong to its kept CNPG Cluster and carry
	// none of the kusoaddon labels, so report the Cluster itself.
	cluster, err := haClusterName(ctx, s.Kube, ns, fqn)
	if apierrors.IsForbidden(err) {
		// Instance whose kuso-server ClusterRole predates the CNPG read
		// rule: don't wedge every addon create on it.
		slog.Default().Warn("retained-data check: cannot read CNPG clusters (RBAC not applied)", "addon", fqn, "err", err)
		err = nil
	}
	if err != nil {
		return nil, err
	}
	if cluster != "" {
		out = append(out, "cluster/"+cluster)
	}
	return out, nil
}

// previewCloneSuffix is the longest suffix a PR preview adds to an
// addon's CR name ("<addon>-pr-NNNNN").
const previewCloneSuffix = "-pr-99999"

// checkReleaseName refuses an addon CR name helm can't install (helm
// release names are capped at 53 characters; a base addon also needs room
// for its PR-preview clone's suffix) or that a service or cron already
// uses as its helm release in this namespace. Either way the CR would be
// accepted and never render.
func (s *Service) checkReleaseName(ctx context.Context, ns, fqn string, isClone bool) error {
	budget := fqn
	if !isClone {
		budget += previewCloneSuffix
	}
	if err := kube.ValidateReleaseName(budget); err != nil {
		if isClone {
			return fmt.Errorf("%w: %w", ErrInvalid, err)
		}
		return fmt.Errorf("%w: addon name %q is too long: plus a preview clone's %q suffix it must fit %d characters, project prefix included", ErrInvalid, fqn, "-pr-N", kube.MaxReleaseNameLen)
	}
	if _, err := s.Kube.GetKusoService(ctx, ns, fqn); err == nil {
		return fmt.Errorf("%w: %s is already used by a service in this project", ErrConflict, fqn)
	} else if !apierrors.IsNotFound(err) {
		return fmt.Errorf("preflight service name: %w", err)
	}
	if _, err := s.Kube.GetKusoCron(ctx, ns, fqn); err == nil {
		return fmt.Errorf("%w: %s is already used by a cron in this project", ErrConflict, fqn)
	} else if !apierrors.IsNotFound(err) {
		return fmt.Errorf("preflight cron name: %w", err)
	}
	if _, err := s.Kube.GetKusoEnvironment(ctx, ns, fqn); err == nil {
		return fmt.Errorf("%w: %s is already used by an environment in this project", ErrConflict, fqn)
	} else if !apierrors.IsNotFound(err) {
		return fmt.Errorf("preflight environment name: %w", err)
	}
	if held, err := s.Kube.ProjectHoldsRelease(ctx, ns, s.Namespace, fqn); err != nil {
		return fmt.Errorf("preflight project name: %w", err)
	} else if held {
		return fmt.Errorf("%w: %s is already used by a project", ErrConflict, fqn)
	}
	return nil
}

// addonPVCSelector matches an addon's data PVCs. The name=kusoaddon term
// matters: instance alone also matched an env's volume PVCs when an addon
// was named <service>-<env>, so a purge delete could take those.
func addonPVCSelector(fqn string) string {
	return kube.LabelSelector(map[string]string{
		"app.kubernetes.io/name":     "kusoaddon",
		"app.kubernetes.io/instance": fqn,
	})
}

// unsubscribeFromAddon walks every KusoService in the project and
// drops the addon short name from spec.SubscribedAddons. Idempotent
// — services that weren't subscribed are left alone. Mirrored on the
// child env CRs so the helm chart sees a consistent view.
//
// Lives in the addons package to keep the delete path self-contained;
// see B3.2 audit note. A future refactor could route through
// projects.UnsubscribeAddon to centralise the per-service lock. Every
// write is attempted; the failures come back joined.
func (s *Service) unsubscribeFromAddon(ctx context.Context, ns, project, addonShort string) (err error) {
	// Match short ("pg") AND fully-qualified ("gadgets-pg") shape so a
	// service that recorded its subscription as the FQN gets cleaned up too.
	isThis := func(sub string) bool { return sub == addonShort || sub == project+"-"+addonShort }
	raw, err := s.Kube.Dynamic.Resource(kube.GVRServices).Namespace(ns).
		List(ctx, metav1.ListOptions{LabelSelector: kube.LabelSelector(map[string]string{kube.LabelProject: project})})
	if err != nil {
		return fmt.Errorf("list services: %w", err)
	}
	var errs []error
	for i := range raw.Items {
		svcU := &raw.Items[i]
		current, found, _ := unstructured.NestedStringSlice(svcU.Object, "spec", "subscribedAddons")
		if !found || !slices.ContainsFunc(current, isThis) {
			continue
		}
		// Read-modify-write with conflict retry: a merge-patch of the
		// whole list raced a concurrent subscribe and could drop it.
		if _, uerr := s.Kube.UpdateKusoServiceWithRetry(ctx, ns, svcU.GetName(), func(live *kube.KusoService) error {
			if live.Spec.SubscribedAddons != nil {
				live.Spec.SubscribedAddons = slices.DeleteFunc(slices.Clone(live.Spec.SubscribedAddons), isThis)
			}
			return nil
		}); uerr != nil {
			errs = append(errs, fmt.Errorf("service %s: %w", svcU.GetName(), uerr))
		}
	}
	// The env CRs carry a mirror of the subscription that the env refresh
	// filters on. Left stale, re-adding the same name re-mounted the new
	// addon on every env whose service had since stopped subscribing.
	envs, err := s.Kube.ListKusoEnvironmentsByLabels(ctx, ns, map[string]string{kube.LabelProject: project})
	if err != nil {
		return errors.Join(append(errs, fmt.Errorf("list envs: %w", err))...)
	}
	for i := range envs {
		if !slices.ContainsFunc(envs[i].Spec.SubscribedAddons, isThis) {
			continue
		}
		if _, uerr := s.Kube.UpdateKusoEnvironmentWithRetry(ctx, ns, envs[i].Name, func(live *kube.KusoEnvironment) error {
			if live.Spec.SubscribedAddons == nil {
				return nil
			}
			live.Spec.SubscribedAddons = slices.DeleteFunc(slices.Clone(live.Spec.SubscribedAddons), isThis)
			return nil
		}); uerr != nil {
			errs = append(errs, fmt.Errorf("env %s: %w", envs[i].Name, uerr))
		}
	}
	return errors.Join(errs...)
}

// serviceSubscriptions returns each project service's non-nil
// spec.subscribedAddons keyed by service CR name. The service is the source
// of truth; env CRs only mirror it. A list failure returns nil so the
// refresh falls back to the env mirrors, as before.
func (s *Service) serviceSubscriptions(ctx context.Context, ns, project string) (out map[string][]string) {
	// Same fake-dynamic-client guard as unsubscribeFromAddon: tests that
	// don't register the KusoServiceList kind panic on List.
	defer func() {
		if r := recover(); r != nil {
			out = nil
		}
	}()
	svcs, err := s.Kube.ListKusoServicesByLabels(ctx, ns, map[string]string{kube.LabelProject: project})
	if err != nil {
		slog.Default().Warn("addon refresh: list services failed; using env subscription mirrors", "project", project, "err", err)
		return nil
	}
	out = make(map[string][]string, len(svcs))
	for i := range svcs {
		if svcs[i].Spec.SubscribedAddons != nil {
			out[svcs[i].Name] = svcs[i].Spec.SubscribedAddons
		}
	}
	return out
}

// effectiveSubscription narrows an env's mirrored subscription to what its
// service subscribes to. It can only narrow: a nil service list (legacy
// mount-all) keeps the env mirror, so a stale mirror never widens mounts.
func effectiveSubscription(envSubs, svcSubs []string, project string) []string {
	if svcSubs == nil {
		return envSubs
	}
	if envSubs == nil {
		return svcSubs
	}
	short := func(n string) string { return ShortName(project, n) }
	out := make([]string, 0, len(envSubs))
	for _, sub := range envSubs {
		if slices.ContainsFunc(svcSubs, func(x string) bool { return short(x) == short(sub) }) {
			out = append(out, sub)
		}
	}
	return out
}

// RefreshEnvSecrets recomputes the project's addon-conn secret list and
// rewrites every env's envFromSecrets. Public entrypoint with a stable
// signature — callers that have no just-created addon to account for
// (e.g. the delete path) use this directly.
func (s *Service) RefreshEnvSecrets(ctx context.Context, project string) error {
	return s.refreshEnvSecrets(ctx, project)
}

// RefreshEnvScope is RefreshEnvSecrets for the envs in one scope.
func (s *Service) RefreshEnvScope(ctx context.Context, project, scope string) error {
	return s.refreshEnvSecretsScoped(ctx, project, scope, nil, nil)
}

// refreshEnvSecrets is the core of RefreshEnvSecrets. extraConnSecrets
// names conn secrets that MUST be included even if the addon
// label-list does not return them yet.
//
// Why extraConnSecrets exists: addons.Add creates the KusoAddon CR and
// then refreshes env secrets immediately. The addon List() here is a
// label-selector query served from the eventually-consistent watch
// cache, so the just-created addon is frequently not yet visible —
// without an explicit hand-off its conn secret would be silently
// omitted from every service's envFromSecrets. The Add path passes the
// new addon's conn-secret name here to close that read-after-write
// race deterministically.
func (s *Service) refreshEnvSecrets(ctx context.Context, project string, extraConnSecrets ...string) error {
	return s.refreshEnvSecretsFiltered(ctx, project, extraConnSecrets, nil)
}

// refreshEnvSecretsFiltered is the core rebuild. extraConnSecrets names
// conn secrets to force-include even if the addon label-list hasn't
// caught up yet (the Add read-after-write hand-off). excludeConnSecrets
// names conn secrets to force-OMIT even if the stale label-list still
// returns them — the symmetric hand-off for the Delete path: the addon
// List() below is served from the eventually-consistent watch cache, so
// a just-deleted addon frequently still appears and its conn would be
// re-injected into every env, leaving pods with an env-var ref to a
// soon-to-vanish secret (CreateContainerConfigError on the next restart).
func (s *Service) refreshEnvSecretsFiltered(ctx context.Context, project string, extraConnSecrets []string, excludeConnSecrets map[string]bool) error {
	return s.refreshEnvSecretsScoped(ctx, project, "", extraConnSecrets, excludeConnSecrets)
}

// connSets is what a refresh derives from the project's addons.
type connSets struct {
	addonList         []kube.KusoAddon
	baseSecrets       []string
	projectAddonConns []string
	restored          map[string]bool
	// binned: env name -> the conns of addons in the bin it mounted.
	binned map[string][]string
}

func (s *Service) connSets(ctx context.Context, project string, extraConnSecrets []string, excludeConnSecrets map[string]bool) (*connSets, error) {
	// The unfiltered list: addons below strips env-scoped clones (they must
	// not mount project-wide), but each env still needs to find the clone
	// minted FOR IT. Matched by env label further down.
	addonList, err := s.listLive(ctx, project)
	if err != nil {
		return nil, err
	}
	// One on its way out is gone for every env.
	addonList = slices.DeleteFunc(addonList, func(a kube.KusoAddon) bool { return a.DeletionTimestamp != nil })
	addons := make([]kube.KusoAddon, 0, len(addonList))
	for _, a := range addonList {
		if a.Labels[kube.LabelEnv] == "" && !detachedInBin(&a) {
			addons = append(addons, a)
		}
	}
	// Build baseSecrets, de-duplicated: addon conn secrets, then the
	// project/instance-shared secrets, then any explicitly-passed
	// extras. seen guards against listing a conn secret twice when the
	// label-list DID return an addon that is also in extraConnSecrets.
	seen := make(map[string]bool)
	baseSecrets := make([]string, 0, len(addons)+len(extraConnSecrets)+2)
	addSecret := func(name string) {
		if name == "" || seen[name] || excludeConnSecrets[name] {
			return
		}
		seen[name] = true
		baseSecrets = append(baseSecrets, name)
	}
	for _, conn := range orderedConnSecrets(addons, excludeConnSecrets) {
		addSecret(conn)
	}
	// Always carry the project-shared + instance-shared secrets. The
	// merge-patch below REPLACES spec.envFromSecrets wholesale, so any
	// entry not in this slice is dropped — omitting the shared secrets
	// here is the bug that silently stripped auth tokens, Stripe keys
	// and Discord bot tokens from every service's pods after an addon
	// add/remove.
	for _, name := range kube.SharedSecretNames(project) {
		addSecret(name)
	}
	// Explicitly-passed conn secrets — the read-after-write hand-off.
	for _, name := range extraConnSecrets {
		addSecret(name)
	}
	// Pre-compute the addon-conn allow-list per service so we can apply
	// the v0.16.23 subscription guarantee even on addon-add/-delete
	// paths (B3.1 from the v0.17.0 audit). Pre-fix this function
	// blanket-mounted every addon's conn-secret on every env regardless
	// of spec.SubscribedAddons; the subscription filter only ran on the
	// next propagateChangedToEnvs (i.e. silently violated until the
	// next user save).
	projectAddonConns := make([]string, 0, len(addons)+len(extraConnSecrets))
	seenAddonConn := make(map[string]bool, len(addons)+len(extraConnSecrets))
	addAddonConn := func(conn string) {
		if conn == "" || seenAddonConn[conn] || excludeConnSecrets[conn] {
			return
		}
		seenAddonConn[conn] = true
		projectAddonConns = append(projectAddonConns, conn)
	}
	for _, a := range addons {
		// excludeConnSecrets skips a just-deleted addon that the stale
		// cache still lists.
		addAddonConn(connSecretName(a.Name))
	}
	// extraConnSecrets MUST also count as project addon conns, not just
	// as baseSecrets entries. They are addon conns by definition — the
	// callers pass exactly connSecretName(<addon>) — and the addon List
	// above is watch-cache served, so a brand-new addon is routinely
	// absent from it. Omitting them here opened a real leak:
	// filterAddonConnsBySubscription passes through any secret it does
	// not recognise as a project addon conn (on the theory that it's a
	// per-service or user-named secret). So a just-created conn sat in
	// baseSecrets, failed the projectAddonSet lookup, took the
	// "not an addon, leave it alone" branch, and was mounted on EVERY
	// env in the project regardless of subscription.
	//
	// That is the gadgets incident of 2026-07-25: adding
	// `storage-staging` put gadgets-storage-staging-conn on all four
	// PRODUCTION envs. s3 conns all export the same key names
	// (S3_BUCKET/S3_ENDPOINT/AWS_*) and kube envFrom is
	// last-source-wins, so production pods resolved to staging's bucket
	// and gadgets-api-production crashlooped. The `kuso project addon
	// list` view read correctly (unsubscribed) while the pod had it
	// mounted — that divergence is the diagnostic tell.
	//
	// The Add() call site above already documents this exact failure for
	// env-scoped preview clones and dodges it with an early return.
	// Feeding the extras in here fixes the general case instead.
	for _, conn := range extraConnSecrets {
		addAddonConn(conn)
	}
	return &connSets{addonList: addonList, baseSecrets: baseSecrets, projectAddonConns: projectAddonConns, restored: restoredConns(addons), binned: binnedMounts(addonList)}, nil
}

// refreshEnvSecretsScoped is refreshEnvSecretsFiltered limited to the envs
// whose env label is onlyScope ("" = every env in the project).
func (s *Service) refreshEnvSecretsScoped(ctx context.Context, project, onlyScope string, extraConnSecrets []string, excludeConnSecrets map[string]bool) error {
	// Serialise refreshes per project and read the addon set live, not from
	// the informer cache: each refresh rewrites envFromSecrets wholesale, so
	// two concurrent adds that each saw a stale list (missing the other's
	// addon) dropped each other's conn from every env. The mutex only saves
	// conflict retries; what holds across replicas is that a pass counts only
	// if the addons it read are still the addons when it is over.
	mu, _ := s.refreshMu.LoadOrStore(project, &sync.Mutex{})
	mu.(*sync.Mutex).Lock()
	defer mu.(*sync.Mutex).Unlock()
	sets, err := s.connSets(ctx, project, extraConnSecrets, excludeConnSecrets)
	if err != nil {
		return err
	}
	for range 5 {
		if err := s.refreshPass(ctx, project, onlyScope, sets, excludeConnSecrets); err != nil {
			return err
		}
		after, err := s.connSets(ctx, project, extraConnSecrets, excludeConnSecrets)
		if err != nil {
			return err
		}
		if sameAddons(sets.addonList, after.addonList) {
			if s.MountsChanged != nil {
				return s.MountsChanged(ctx, project)
			}
			return nil
		}
		sets = after
	}
	return errors.New("the project's addons keep changing")
}

// refreshPass brings every env of the project level with the addons in sets.
func (s *Service) refreshPass(ctx context.Context, project, onlyScope string, sets *connSets, excludeConnSecrets map[string]bool) error {
	ns := s.nsFor(ctx, project)
	envs, err := s.Kube.ListKusoEnvironmentsLive(ctx, ns, map[string]string{
		kube.LabelProject: project,
	})
	if err != nil {
		return fmt.Errorf("list envs: %w", err)
	}
	svcSubs := s.serviceSubscriptions(ctx, ns, project)
	addonList, projectAddonConns, restored := sets.addonList, sets.projectAddonConns, sets.restored
	var errs []error
	for i := range envs {
		env := &envs[i]
		if onlyScope != "" && env.Labels[kube.LabelEnv] != onlyScope {
			continue
		}
		mount := func(live *kube.KusoEnvironment) error {
			perEnv := slices.Clone(sets.baseSecrets)
			svcName := live.Spec.Service
			if svcName == "" && live.Labels[kube.LabelService] != "" {
				svcName = project + "-" + live.Labels[kube.LabelService]
			}
			subs := effectiveSubscription(live.Spec.SubscribedAddons, svcSubs[svcName], project)
			if len(subs) < len(live.Spec.SubscribedAddons) {
				// The list snapshot lacks something the env mirrors: either the
				// mirror is stale, or the service subscribed since the list.
				if svc, err := s.Kube.GetKusoService(ctx, ns, svcName); err == nil {
					subs = effectiveSubscription(live.Spec.SubscribedAddons, svc.Spec.SubscribedAddons, project)
				}
			}
			// Carry forward this env's OWN env-scoped addon conns.
			//
			// baseSecrets is project-scoped by construction (see
			// listProjectScoped), so an env's private clone conn —
			// "<project>-<addon>-<scope>-conn", minted by
			// previewdb.EnsureEnvAddons for a preview/staging env — is
			// deliberately absent from it. Rebuilding envFromSecrets from
			// baseSecrets alone therefore DROPS the clone, and the
			// production conn takes its place: the env silently starts
			// talking to the production database.
			//
			// The dispatcher already honours this invariant when it
			// re-renders a preview env (it carries EnvFromSecrets over
			// from the live object); this is the same guarantee for the
			// addon add/delete path, which walks every env in the project.
			//
			// The clone REPLACES its source: an env that has its own
			// copy of "db" must mount <project>-db-<scope>-conn and NOT
			// <project>-db-conn. Mounting both is the actual data-loss
			// shape — kube envFrom is last-source-wins on duplicate keys
			// (DATABASE_URL, S3_BUCKET, …), so whichever lands last wins
			// and the env can silently resolve to production.
			if envScope := live.Labels[kube.LabelEnv]; envScope != "" && envScope != "production" {
				// Resolve the env's clones from the ADDON LABELS, not from a
				// name-suffix guess over the previous list. Two reasons:
				//
				//  1. Preview clones don't follow the "-<scope>-conn" shape.
				//     EnsurePRAddons keeps the historical "<base>-pr-N" NAME
				//     (DeletePRAddons and the canvas regex depend on it) while
				//     the env SCOPE is "preview-pr-N", so the suffix test never
				//     matched them. Named envs (staging/qa) happened to work
				//     because their name and scope agree.
				//
				//  2. Reading the previous list only PRESERVES a clone that is
				//     already mounted; it can never restore one. The GitHub
				//     dispatcher rebuilds a preview's EnvFromSecrets from the
				//     BASE env, so dropping an addon conn from production
				//     propagates the omission into the preview — and with
				//     nothing able to re-add it, the preview boots with no
				//     DATABASE_URL. That is the gadgets pr-52 incident.
				//
				// The env-label match is the authoritative relationship: the
				// clone was minted FOR this env and carries its scope.
				for i := range addonList {
					a := &addonList[i]
					if a.Labels[kube.LabelEnv] != envScope {
						continue
					}
					conn := connSecretName(a.Name)
					if conn == "" || excludeConnSecrets[conn] {
						continue
					}
					src := cloneSourceConnFor(a, project, envScope)
					// A clone is mounted only where its SOURCE is subscribed.
					// When the source can't be resolved, never ADD it — only
					// keep it if the env already mounts it.
					if subs != nil {
						if src == "" {
							if !slices.Contains(live.Spec.EnvFromSecrets, conn) {
								continue
							}
						} else if !subscribesToConn(subs, project, src) {
							continue
						}
					}
					// A restored copy's clone carries no RestoreFrom, so its
					// source decides.
					if subs == nil && restored[src] && !slices.Contains(live.Spec.EnvFromSecrets, conn) {
						continue
					}
					if !slices.Contains(perEnv, conn) {
						perEnv = append(perEnv, conn)
					}
					// The clone REPLACES its source: mounting both is
					// last-source-wins on shared keys (DATABASE_URL, S3_BUCKET)
					// and can silently resolve the env to production.
					if src != "" {
						perEnv = slices.DeleteFunc(perEnv, func(n string) bool { return n == src })
					}
				}
			}
			// Mount-all never picks up a restored copy by itself.
			if subs == nil {
				perEnv = slices.DeleteFunc(perEnv, func(n string) bool {
					return restored[n] && !slices.Contains(live.Spec.EnvFromSecrets, n)
				})
				// A bucket mounted through its read-only Secret is mounted.
				mounted := slices.Clone(live.Spec.EnvFromSecrets)
				for rw, ro := range ReadOnlyS3Swaps(addonList) {
					if slices.Contains(mounted, ro) {
						mounted = append(mounted, rw)
					}
				}
				// An addon in the bin still holds its place: another one of its
				// kind must not take over its variables while it is away.
				held := sets.binned[live.Name]
				perEnv = GuardAutoMounts(append(mounted, held...), append(perEnv, held...), addonList)
				perEnv = slices.DeleteFunc(perEnv, func(n string) bool { return slices.Contains(held, n) })
			}
			// Apply the per-service addon subscription filter when the
			// env CR carries one. nil = legacy mount-all.
			if subs != nil {
				perEnv = filterAddonConnsBySubscription(perEnv, projectAddonConns, subs, project)
			}
			perEnv = DropExcludedAddonConns(perEnv, live.Annotations)
			preview := IsPreviewEnv(live)
			var withheld []string
			perEnv, withheld = WithholdProductionConns(perEnv, live.Spec.EnvFromSecrets, addonList, live.Labels[kube.LabelEnv], preview, OwnsAddons(live.Annotations))
			if len(withheld) > 0 {
				slog.Default().Warn("addon refresh: production addon conns withheld from an isolated env (no clone for it)",
					"project", project, "env", live.Name, "withheld", withheld)
			}
			if !preview && SharedS3ReadOnly(live.Annotations) {
				perEnv = SwapToReadOnlyS3(perEnv, ReadOnlyS3Swaps(addonList), SubscriptionAllows(subs, project))
			}
			// Respect the shared-secret subscription (mirrors projects.
			// pruneSharedSecretsFromEnvFrom): a non-nil sharedEnvKeys env
			// gets its subscribed keys as per-key valueFrom entries, so
			// blanket-mounting the shared secrets here would hand every
			// unsubscribed key (JWT/payment secrets, the instance-PG
			// admin DSN) to the pod anyway — which is exactly what this
			// refresh did on every addon event until the gadgets leak.
			// nil = legacy mount-all, unchanged.
			// Previews never mount them whole either (ISO-2).
			if live.Spec.SharedEnvKeys != nil || preview {
				withoutShared := perEnv[:0]
				for _, name := range perEnv {
					if !slices.Contains(kube.SharedSecretNames(project), name) {
						withoutShared = append(withoutShared, name)
					}
				}
				perEnv = withoutShared
			}
			owned, err := s.Kube.WithOwnedSecrets(ctx, ns, project, live)
			if err != nil {
				return err
			}
			perEnv = append(perEnv, kube.EnvManagedSecrets(project, owned)...)
			// perEnv is the desired SET; the ORDER comes from the env's live
			// list. This refresh rebuilt the list alphabetically while the
			// subscribe path appended, so the first addon event after a
			// subscribe rewrote the same set in a new order — and the pod
			// template hashes envFrom in order, so every pod in the project
			// rolled for nothing. See kube.PreserveEnvFromOrder.
			perEnv = kube.PreserveEnvFromOrder(live.Spec.EnvFromSecrets, perEnv)
			// The env's own clones go LAST: envFrom is last-source-wins and every
			// postgres addon publishes the same keys, so an alphabetical list let
			// "psdb" beat "db-staging" and pointed staging's DIRECT_URL at
			// production. See kube.CloneConnsLast.
			live.Spec.EnvFromSecrets = kube.CloneConnsLast(perEnv, live.Labels[kube.LabelEnv],
				kube.ServiceSecretName(live.Labels[kube.LabelProject], live.Labels[kube.LabelService]))
			return nil
		}
		// The list is live: an env that is right in it needs no write, and
		// whoever changes it from here on reads the addons itself.
		probe := *env
		probe.Spec.EnvFromSecrets = slices.Clone(env.Spec.EnvFromSecrets)
		if err := mount(&probe); err == nil && slices.Equal(probe.Spec.EnvFromSecrets, env.Spec.EnvFromSecrets) {
			continue
		}
		// Use the retry-on-conflict RMW path so concurrent writes from
		// the projects package (SetEnv / SetSharedEnvKeys / Patch
		// Service / SetSubscribedAddons) don't race us — pre-v0.17.1
		// the merge-patch here lost subscription state if another
		// write landed between our List and Patch.
		_, err := s.Kube.UpdateKusoEnvironmentWithRetry(ctx, ns, env.Name, mount)
		if err != nil && !apierrors.IsNotFound(err) {
			// Keep going: stopping at the first failing env left every
			// later env with a stale envFrom list.
			errs = append(errs, fmt.Errorf("update env %s: %w", env.Name, err))
		}
	}
	return errors.Join(errs...)
}

// orderedConnSecrets maps addon CRs to their conn-secret names in
// name-sorted order, dropping excluded ones. The sort is load-bearing:
// the addon list is served from the informer cache (map iteration
// order), so without it two refreshes can emit the same SET of secrets
// in a different ORDER. That order lands in spec.envFromSecrets, the
// operator sees a spec change, re-renders every env's Deployment, and
// the whole project rolling-restarts over a no-op.
func orderedConnSecrets(addonCRs []kube.KusoAddon, exclude map[string]bool) []string {
	out := make([]string, 0, len(addonCRs))
	for _, a := range addonCRs {
		conn := connSecretName(a.Name)
		if exclude[conn] {
			continue
		}
		out = append(out, conn)
	}
	slices.Sort(out)
	return out
}

// cloneSourceConn returns the conn secret of the project-level addon a clone
// replaces, or "" when the name doesn't encode one.
//
// Clones are named either "<source>-<scope>" (named envs: db-staging in scope
// staging) or "<source>-pr-<N>" (previews, whose scope is "preview-pr-<N>" —
// the name and the scope deliberately differ). Both shapes are stripped so the
// caller can drop the source conn the clone shadows.
func cloneSourceConn(cloneName, envScope string) string {
	for _, suffix := range []string{
		"-" + envScope,
		"-" + strings.TrimPrefix(envScope, "preview-"),
	} {
		if suffix == "-" {
			continue
		}
		if base := strings.TrimSuffix(cloneName, suffix); base != cloneName {
			return connSecretName(base)
		}
	}
	return ""
}

// cloneSourceConnFor resolves an env-scoped clone's source conn secret,
// preferring what was recorded on the CR at clone time (preview-source label,
// env-group-source-addon annotation) over name derivation, which a renamed or
// replaced source defeats.
func cloneSourceConnFor(a *kube.KusoAddon, project, envScope string) string {
	if short := a.Labels["kuso.sislelabs.com/preview-source"]; short != "" {
		return connSecretName(CRName(project, short))
	}
	if fqn := a.Annotations["kuso.sislelabs.com/env-group-source-addon"]; fqn != "" {
		return connSecretName(fqn)
	}
	return cloneSourceConn(a.Name, envScope)
}

// subscribesToConn reports whether a subscription list covers a project
// addon conn secret, with the same short/FQ allow rule as
// filterAddonConnsBySubscription.
func subscribesToConn(subscribedAddons []string, project, conn string) bool {
	for _, name := range subscribedAddons {
		if conn == name+"-conn" || (project != "" && conn == project+"-"+name+"-conn") {
			return true
		}
	}
	return false
}

// filterAddonConnsBySubscription mirrors filterEnvFromForSubscription
// from the projects package — duplicated here (small helper, no
// inter-package cycle) so addons.refreshEnvSecrets can apply the
// per-service subscription without taking a dep on internal/projects.
// Keep the two implementations in sync.
//
// Allow-set accepts both short ("pg") and FQ ("gadgets-pg") forms of
// addon names. Non-addon entries pass through unchanged (per-service
// secrets, shared secrets, user-named secrets that happen to end in
// "-conn" but aren't project addons).
func filterAddonConnsBySubscription(envFromSecrets, projectAddonConns, subscribedAddons []string, project string) []string {
	allow := make(map[string]bool, len(subscribedAddons))
	for _, name := range subscribedAddons {
		allow[name+"-conn"] = true
		if project != "" {
			allow[project+"-"+name+"-conn"] = true
		}
	}
	projectAddonSet := make(map[string]bool, len(projectAddonConns))
	for _, name := range projectAddonConns {
		projectAddonSet[name] = true
	}
	out := make([]string, 0, len(envFromSecrets))
	for _, sec := range envFromSecrets {
		if !projectAddonSet[sec] {
			out = append(out, sec)
			continue
		}
		// Env-scoped clones never reach here: projectAddonConns is
		// project-scoped, so a clone takes the pass-through above. A name
		// that merely extends a subscribed one ("storage-archive" for
		// "storage") is a different project addon and must be dropped.
		if allow[sec] {
			out = append(out, sec)
		}
	}
	return out
}

// createAddon is the typed-write wrapper for addons.
func createAddon(ctx context.Context, s *Service, ns string, a *kube.KusoAddon) (*kube.KusoAddon, error) {
	// New addons start hardened; existing ones are never flipped by the
	// server because that would restart the database.
	a.Spec.PodHardening = true
	kube.StampAddonEnvScope(a)
	m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(a)
	if err != nil {
		return nil, fmt.Errorf("encode addon: %w", err)
	}
	u := &unstructured.Unstructured{Object: m}
	u.SetGroupVersionKind(kube.GVRAddons.GroupVersion().WithKind("KusoAddon"))
	created, err := s.Kube.Dynamic.Resource(kube.GVRAddons).Namespace(ns).
		Create(ctx, u, metav1.CreateOptions{})
	if err != nil {
		return nil, fmt.Errorf("create addon: %w", err)
	}
	var out kube.KusoAddon
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(created.Object, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// connectionURLKeys are the per-kind primary DSN keys a service reads. At
// least one must be present for the addon to be usable — a Secret holding
// only host/user/password leaves every consumer without a connection string.
var connectionURLKeys = []string{
	"DATABASE_URL", "REDIS_URL", "VALKEY_URL", "MONGO_URL", "MONGODB_URI",
	"AMQP_URL", "RABBITMQ_URL", "NATS_URL", "CLICKHOUSE_URL", "KAFKA_BROKERS",
	"S3_ENDPOINT",
}

func hasConnectionURL(creds map[string]string) bool {
	for _, k := range connectionURLKeys {
		if v, ok := creds[k]; ok && v != "" {
			return true
		}
	}
	return false
}

// createExternalSecret writes the caller-supplied credentials as the addon's
// source Secret, named after the addon so it's obvious what owns it. Returns
// the name for spec.external.secretName, which resync-external later reads.
//
// Idempotent: re-adding an addon with the same name overwrites the Secret
// rather than failing, so a retried create doesn't wedge on a leftover.
func (s *Service) createExternalSecret(ctx context.Context, ns, project, addonFQN string, creds map[string]string) (string, error) {
	name := addonFQN + "-external"
	data := make(map[string][]byte, len(creds))
	for k, v := range creds {
		data[k] = []byte(v)
	}
	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: ns,
			Labels: map[string]string{
				kube.LabelProject:                    project,
				"kuso.sislelabs.com/external-source": "true",
				"kuso.sislelabs.com/addon":           addonFQN,
			},
		},
		Data: data,
	}
	if existing, err := s.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, name, metav1.GetOptions{}); err == nil {
		// Only overwrite a Secret kuso minted for this addon. Relabelling a
		// user's own Secret would also make a later addon delete remove it.
		if existing.Labels["kuso.sislelabs.com/external-source"] != "true" ||
			existing.Labels["kuso.sislelabs.com/addon"] != addonFQN {
			return "", fmt.Errorf("%w: secret %s/%s already exists and was not created by kuso — "+
				"rename it, or adopt it with external.secretName instead", ErrConflict, ns, name)
		}
		existing.Data = data
		if existing.Labels == nil {
			existing.Labels = map[string]string{}
		}
		for k, v := range sec.Labels {
			existing.Labels[k] = v
		}
		if _, err := s.Kube.Clientset.CoreV1().Secrets(ns).Update(ctx, existing, metav1.UpdateOptions{}); err != nil {
			return "", fmt.Errorf("update source secret: %w", err)
		}
		return name, nil
	} else if !apierrors.IsNotFound(err) {
		return "", fmt.Errorf("preflight source secret: %w", err)
	}
	if _, err := s.Kube.CreateProjectSecret(ctx, ns, sec); err != nil {
		return "", fmt.Errorf("create source secret: %w", err)
	}
	return name, nil
}

// mirrorExternalSecret copies the user-provided Secret's data into a
// new <addon>-conn Secret so that envFromSecrets sees the same shape
// as a native addon. SecretKeys is an optional allowlist; empty =
// every key. Idempotent — reuses an existing conn secret if present.
//
// We mirror (rather than reference) on purpose: the conn secret name
// is a kuso convention, while the source secret name is whatever the
// user already had. Mirroring keeps RefreshEnvSecrets one path.
// poolerConnKeys returns the POOLER_* entries for an addon whose pooler is
// enabled, or nil.
//
// The in-cluster chart renders these into the conn secret (postgres.yaml), but
// that block is gated on (not .Values.external), so external addons published
// none — an app could not write ${{ <addon>.POOLER_URL }} even with a pooler
// running and serving traffic, leaving an inline DSN (password in plaintext env)
// as the only way to reach it.
//
// The pooler is kuso's own Service regardless of where the backend lives, so
// its address derives from the addon name; the credentials come from the
// mirrored secret. sslmode=disable because PgBouncer serves plaintext on :6432
// — a require/verify DSN fails TLS negotiation against it, same as the
// in-cluster POOLER_URL.
func poolerConnKeys(addonFQN string, pooler *kube.KusoAddonPooler, data map[string][]byte) map[string][]byte {
	if pooler == nil || !pooler.Enabled {
		return nil
	}
	user := string(data["POSTGRES_USER"])
	pass := string(data["POSTGRES_PASSWORD"])
	// The app's DATABASE_URL names the database it uses; POSTGRES_DB is often
	// missing from a provider's Secret.
	db := string(data["POSTGRES_DB"])
	if u, err := url.Parse(string(data["DATABASE_URL"])); err == nil && strings.Trim(u.Path, "/") != "" {
		db = strings.Trim(u.Path, "/")
	}
	if user == "" || pass == "" {
		// Without credentials the URL would be unusable; the host/port keys
		// alone are still worth publishing.
		return map[string][]byte{
			"POOLER_HOST": []byte(addonFQN + "-pooler"),
			"POOLER_PORT": []byte("6432"),
		}
	}
	if db == "" {
		db = "postgres"
	}
	return map[string][]byte{
		"POOLER_HOST": []byte(addonFQN + "-pooler"),
		"POOLER_PORT": []byte("6432"),
		"POOLER_URL": []byte(fmt.Sprintf("postgres://%s:%s@%s-pooler:6432/%s?sslmode=disable",
			url.PathEscape(user), url.QueryEscape(pass), addonFQN, url.PathEscape(db))),
	}
}

// externalSource reads the Secret an external addon mirrors.
func (s *Service) externalSource(ctx context.Context, ns, addonFQN string, ext *kube.KusoAddonExternal) (*corev1.Secret, error) {
	src, err := s.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, ext.SecretName, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("source secret %s/%s: %w", ns, ext.SecretName, err)
	}
	// The namespace also holds platform Secrets and other projects'
	// credentials; only a Secret labelled for this exact addon may be copied.
	if src.Labels["kuso.sislelabs.com/addon"] != addonFQN {
		return nil, fmt.Errorf("%w: secret %q is not labelled kuso.sislelabs.com/addon=%s — only a Secret created for this addon can be adopted",
			ErrInvalid, ext.SecretName, addonFQN)
	}
	return src, nil
}

func externalSourceError(err error, ext *kube.KusoAddonExternal, ns string) error {
	if apierrors.IsNotFound(err) {
		return fmt.Errorf("%w: external secret %q not found in namespace %s", ErrInvalid, ext.SecretName, ns)
	}
	return fmt.Errorf("mirror external secret: %w", err)
}

func (s *Service) externalConnData(ctx context.Context, ns, addonFQN string, ext *kube.KusoAddonExternal, pooler *kube.KusoAddonPooler) (map[string][]byte, error) {
	src, err := s.externalSource(ctx, ns, addonFQN, ext)
	if err != nil {
		return nil, err
	}
	data := map[string][]byte{}
	if len(ext.SecretKeys) == 0 {
		for k, v := range src.Data {
			data[k] = v
		}
	} else {
		for _, k := range ext.SecretKeys {
			if v, ok := src.Data[k]; ok {
				data[k] = v
			}
		}
	}
	// DIRECT_URL is the un-pooled, session-safe DSN — the contract apps use for
	// work PgBouncer's transaction pooling breaks: migrations (golang-migrate's
	// session advisory lock), CREATE INDEX CONCURRENTLY, session state held
	// across transactions. In-cluster postgres always publishes it; external
	// addons published nothing, so a release hook using it silently fell back
	// to the pooled URL. The user's DATABASE_URL already IS the direct
	// endpoint, so mirror it — unless they supplied their own (providers that
	// expose a separate unpooled host).
	if len(data["DIRECT_URL"]) == 0 && len(data["DATABASE_URL"]) > 0 {
		data["DIRECT_URL"] = data["DATABASE_URL"]
	}
	if err := fillPoolerLogin(pooler, data); err != nil {
		return nil, err
	}
	// Publish the pooler's address alongside the mirrored credentials so
	// ${{ <addon>.POOLER_URL }} resolves, matching what the in-cluster chart
	// renders for a native addon.
	for k, v := range poolerConnKeys(addonFQN, pooler, data) {
		data[k] = v
	}
	return data, nil
}

func (s *Service) mirrorExternalSecret(ctx context.Context, ns, project, addonFQN string, ext *kube.KusoAddonExternal, pooler *kube.KusoAddonPooler) error {
	data, err := s.externalConnData(ctx, ns, addonFQN, ext, pooler)
	if err != nil {
		return err
	}
	connName := connSecretName(addonFQN)
	dst := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      connName,
			Namespace: ns,
			Labels: map[string]string{
				kube.LabelProject:                    project,
				"kuso.sislelabs.com/addon-conn":      "true",
				"kuso.sislelabs.com/external":        "true",
				"kuso.sislelabs.com/external-source": ext.SecretName,
			},
		},
		Data: data,
	}
	if existing, err := s.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, connName, metav1.GetOptions{}); err == nil {
		existing.Data = data
		if existing.Labels == nil {
			existing.Labels = map[string]string{}
		}
		for k, v := range dst.Labels {
			existing.Labels[k] = v
		}
		if _, err := s.Kube.Clientset.CoreV1().Secrets(ns).Update(ctx, existing, metav1.UpdateOptions{}); err != nil {
			return fmt.Errorf("update conn secret: %w", err)
		}
		return nil
	} else if !apierrors.IsNotFound(err) {
		return fmt.Errorf("preflight conn secret: %w", err)
	}
	if _, err := s.Kube.CreateProjectSecret(ctx, ns, dst); err != nil {
		return fmt.Errorf("create conn secret: %w", err)
	}
	return nil
}

// ResyncExternal re-mirrors the conn secret for an external addon.
// Useful when the source Secret rotated (managed Postgres password
// rotation, S3 creds rolled). Returns ErrNotFound if the addon
// doesn't exist or isn't external.
func (s *Service) ResyncExternal(ctx context.Context, project, name string, credentials map[string]string) error {
	ns := s.nsFor(ctx, project)
	fqn := addonCRName(project, name)
	addon, err := s.Kube.GetKusoAddon(ctx, ns, fqn)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return fmt.Errorf("%w: addon %s/%s", ErrNotFound, project, name)
		}
		return fmt.Errorf("get addon: %w", err)
	}
	// Ownership guard — see addonOwnedByProject.
	if !addonOwnedByProject(addon, project) {
		return fmt.Errorf("%w: addon %s/%s", ErrNotFound, project, name)
	}
	if addon.Spec.External == nil || addon.Spec.External.SecretName == "" {
		return fmt.Errorf("%w: addon %s/%s is not external", ErrInvalid, project, name)
	}
	if len(credentials) > 0 {
		if err := s.updateExternalSecret(ctx, ns, fqn, addon.Spec.External.SecretName, credentials); err != nil {
			return err
		}
	}
	before := s.connSecretData(ctx, ns, connSecretName(fqn))
	if err := s.mirrorExternalSecret(ctx, ns, project, fqn, addon.Spec.External, addon.Spec.Pooler); err != nil {
		return err
	}
	// envFrom resolves at container start: running pods keep the old
	// credentials until restarted, which fails once the old ones are
	// revoked.
	if !connDataEqual(before, s.connSecretData(ctx, ns, connSecretName(fqn))) {
		s.restartPooler(ctx, ns, fqn)
		s.restartConnConsumers(ctx, ns, connSecretName(fqn))
	}
	return nil
}

// updateExternalSecret merges rotated credentials into the addon's source
// Secret. Only a Secret kuso created (external-source=true) is written — one
// the user adopted with --secret is theirs, and rewriting it behind their
// back would be the wrong kind of helpful.
//
// Merge, not replace: a password rotation touches DATABASE_URL and
// POSTGRES_PASSWORD, and the caller shouldn't have to re-supply every other
// key to avoid losing it.
func (s *Service) updateExternalSecret(ctx context.Context, ns, addonFQN, secretName string, credentials map[string]string) error {
	src, err := s.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, secretName, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("%w: source secret %s: %w", ErrInvalid, secretName, err)
	}
	if src.Labels["kuso.sislelabs.com/addon"] != addonFQN {
		return fmt.Errorf("%w: secret %q does not belong to addon %s", ErrInvalid, secretName, addonFQN)
	}
	if src.Labels["kuso.sislelabs.com/external-source"] != "true" {
		return fmt.Errorf("%w: secret %q was supplied by you, not created by kuso — update it yourself, then run resync-external without --set", ErrInvalid, secretName)
	}
	if src.Data == nil {
		src.Data = map[string][]byte{}
	}
	for k, v := range credentials {
		src.Data[k] = []byte(v)
	}
	if _, err := s.Kube.Clientset.CoreV1().Secrets(ns).Update(ctx, src, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("update source secret: %w", err)
	}
	return nil
}

// deleteExternalSecrets removes the credential Secrets an external addon
// leaves behind. Best-effort: the CR is already gone, and a leftover Secret
// is a hygiene problem, not a reason to fail the delete.
func (s *Service) deleteExternalSecrets(ctx context.Context, ns, addonFQN, sourceName string) {
	del := func(name string) {
		if err := s.Kube.Clientset.CoreV1().Secrets(ns).Delete(ctx, name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			slog.Default().Warn("external addon delete: leftover credential secret", "secret", name, "err", err)
		}
	}
	del(connSecretName(addonFQN))
	src, err := s.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, sourceName, metav1.GetOptions{})
	if err != nil {
		return
	}
	if src.Labels["kuso.sislelabs.com/external-source"] == "true" && src.Labels["kuso.sislelabs.com/addon"] == addonFQN {
		del(sourceName)
	}
}

// shouldDropInstanceDB reports whether an instance-pg addon's logical
// database should be dropped when its CR is deleted.
//
// TRUE for clones — a per-PR preview, or a named env-group env
// (staging/qa). Their data is disposable: re-creating the env rebuilds
// it from the source addon. Leaving it behind is a pure leak, because
// the database outlives every reference to it.
//
// FALSE for a project's own addon, including one labelled
// env=production. Those RETAIN on delete, matching the native-addon PVC
// retain semantics — an accidental delete must not destroy production
// data, and re-adding the same addon name deliberately reuses it.
func shouldDropInstanceDB(labels map[string]string) bool {
	if labels == nil {
		return false
	}
	if labels["kuso.sislelabs.com/preview-pr"] != "" {
		return true
	}
	// A non-production env label marks the addon as belonging to one
	// specific cloned env, i.e. it is a clone.
	if env := labels[kube.LabelEnv]; env != "" && env != "production" {
		return true
	}
	return false
}

// deleteCloneDataPVCs removes a native clone's StatefulSet data PVCs.
// Only call it for env-scoped clones (shouldDropInstanceDB) and purges: a
// project's own addon keeps its data on delete.
func (s *Service) deleteCloneDataPVCs(ctx context.Context, ns, addonFQN string) error {
	if s.Kube == nil || s.Kube.Clientset == nil {
		return nil
	}
	pvcs, err := s.Kube.Clientset.CoreV1().PersistentVolumeClaims(ns).List(ctx, metav1.ListOptions{
		LabelSelector: addonPVCSelector(addonFQN),
	})
	if err != nil {
		return fmt.Errorf("list data volumes of %s: %w", addonFQN, err)
	}
	var errs []error
	for i := range pvcs.Items {
		if err := s.Kube.Clientset.CoreV1().PersistentVolumeClaims(ns).Delete(ctx, pvcs.Items[i].Name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			errs = append(errs, fmt.Errorf("delete volume %s: %w", pvcs.Items[i].Name, err))
		}
	}
	return errors.Join(append(errs, s.deleteS3CredentialSecrets(ctx, ns, addonFQN))...)
}

// PurgeNativeData removes what a native addon keeps. The conn Secret goes
// last: while data is left, its project label says whose that is, which is
// what lets the purge be tried again.
func (s *Service) PurgeNativeData(ctx context.Context, ns, fqn string) error {
	if err := errors.Join(s.deleteCloneDataPVCs(ctx, ns, fqn), PurgeHAPostgres(ctx, s.Kube, ns, fqn)); err != nil {
		return err
	}
	return s.deleteCloneConnSecret(ctx, ns, fqn)
}

// DropInstanceDatabase drops the database and role an instance-shared addon
// has on the shared server. Nothing to do for any other addon.
func (s *Service) DropInstanceDatabase(ctx context.Context, ns, project string, cr *kube.KusoAddon) error {
	if cr.Spec.UseInstanceAddon == "" {
		return nil
	}
	adminDSN, err := s.instanceAdminDSN(ctx, cr.Spec.UseInstanceAddon)
	if err != nil {
		return err
	}
	name, err := s.resolveInstanceAddonName(ctx, ns, cr, project)
	if err != nil {
		return err
	}
	return s.dropInstanceAddonDB(ctx, adminDSN, project, name)
}

// KeepData prepares an addon about to be deleted with its data kept for a
// later reattach, and stops its credential from being used meanwhile.
// Best-effort; it must not block the delete.
func (s *Service) KeepData(ctx context.Context, ns, project string, cr *kube.KusoAddon) {
	if shouldDropInstanceDB(cr.Labels) {
		return
	}
	if cr.Spec.UseInstanceAddon != "" {
		adminDSN, err := s.instanceAdminDSN(ctx, cr.Spec.UseInstanceAddon)
		var dbAddon string
		if err == nil {
			dbAddon, err = s.resolveInstanceAddonName(ctx, ns, cr, project)
		}
		if err == nil {
			err = s.disableInstanceRoleLogin(ctx, adminDSN, project, dbAddon)
		}
		if err != nil {
			slog.Default().Warn("addon delete: retained instance-pg role still has LOGIN",
				"project", project, "addon", cr.Name, "instance", cr.Spec.UseInstanceAddon, "err", err)
		}
	}
	s.recordRetained(ctx, ns, project, cr)
	if cr.Annotations[kube.AnnotationFrozenFor] != "" {
		// The setting lives in the kept data; a reattach would come
		// back read-only with nothing left to say why.
		if err := s.SetReadOnly(ctx, ns, cr.Name, false); err != nil {
			slog.Default().Warn("addon delete: kept database stays read-only", "addon", cr.Name, "err", err)
		}
	}
}

// deleteS3CredentialSecrets removes an s3 addon's kept -root and
// -readonly Secrets (and a database addon's -admin) once its data is gone. Left behind, a re-created
// addon of the same name reads the old root password back through the
// chart's lookup, reviving a credential of deleted data (BLOB-8). Only
// Secrets carrying the chart's role label are touched.
func (s *Service) deleteS3CredentialSecrets(ctx context.Context, ns, addonFQN string) error {
	var errs []error
	for suffix, role := range map[string]string{s3RootSuffix: "s3-root", s3ReadOnlySuffix: "s3-readonly", adminSecretSuffix: "db-admin"} {
		name := addonFQN + suffix
		sec, err := s.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			continue
		}
		if err == nil && sec.Labels[s3RoleLabel] == role {
			err = s.Kube.Clientset.CoreV1().Secrets(ns).Delete(ctx, name, metav1.DeleteOptions{})
		}
		if err != nil && !apierrors.IsNotFound(err) {
			errs = append(errs, fmt.Errorf("delete Secret %s: %w", name, err))
		}
	}
	// The Postgres server certificate and its key (tls: require). The chart
	// keeps it through an uninstall and gives it no role label.
	tlsName := addonFQN + "-tls"
	sec, err := s.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, tlsName, metav1.GetOptions{})
	if err == nil && sec.Type == corev1.SecretTypeTLS && sec.Labels["app.kubernetes.io/name"] == "kusoaddon" && sec.Labels["app.kubernetes.io/instance"] == addonFQN {
		err = s.Kube.Clientset.CoreV1().Secrets(ns).Delete(ctx, tlsName, metav1.DeleteOptions{})
	}
	if err != nil && !apierrors.IsNotFound(err) {
		errs = append(errs, fmt.Errorf("delete Secret %s: %w", tlsName, err))
	}
	return errors.Join(errs...)
}

// deleteCloneConnSecret removes an <addon>-conn Secret whose database is
// gone. The chart keeps it through an uninstall (resource-policy: keep), which
// is right while data initialised with that password is left.
func (s *Service) deleteCloneConnSecret(ctx context.Context, ns, addonFQN string) error {
	if s.Kube == nil || s.Kube.Clientset == nil {
		return nil
	}
	name := connSecretName(addonFQN)
	if err := s.Kube.Clientset.CoreV1().Secrets(ns).Delete(ctx, name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete Secret %s: %w", name, err)
	}
	return nil
}

// unstartedPods are the addon's pods when req changes the version of an
// addon no pod of which ever ran, whose data directory can't clash.
func (s *Service) unstartedPods(ctx context.Context, ns, project, name string, req UpdateAddonRequest) ([]corev1.Pod, error) {
	if req.Version == nil || s.Kube.Clientset == nil {
		return nil, nil
	}
	cr, _, pods, err := s.addonPods(ctx, project, name)
	if err != nil {
		return nil, err
	}
	if *req.Version == cr.Spec.Version {
		return nil, nil
	}
	first, err := s.neverStarted(ctx, ns, cr, pods)
	if err != nil || !first {
		return nil, err
	}
	return pods, nil
}

// updateMutation is Update's change to one addon CR: every check, and the
// new spec. It writes nothing, so PreviewUpdate runs it on a copy.
func (s *Service) updateMutation(ctx context.Context, ns, project, name string, req UpdateAddonRequest, unstarted []corev1.Pod) func(*kube.KusoAddon) error {
	return func(addon *kube.KusoAddon) error {
		// Ownership guard: a pre-qualified name can resolve to a sibling
		// project's CR when project names overlap (foo vs foo-bar).
		// Checked inside the closure so it re-applies on every retry.
		if !addonOwnedByProject(addon, project) {
			return fmt.Errorf("%w: addon %s/%s", ErrNotFound, project, name)
		}
		plainPoolerBefore := plainPoolerWithTLS(addon.Spec)
		// Version is IMMUTABLE on a live addon (docs/EDIT_SAFETY.md:
		// version = "treat as new addon"). For data-dir-versioned engines
		// (postgres/mysql/mongodb) the on-disk data directory is tagged with
		// the major version — a pg 16→17 bump boots a v17 binary against a
		// v16 PVC and crash-loops ("database files are incompatible with
		// server"). We refuse ANY version change here (the simplest, safest
		// rule); a no-op patch (same value) is allowed so RevertAddon and
		// idempotent re-saves still pass. To move versions: back up, delete,
		// recreate at the new version, then restore.
		if req.Version != nil && *req.Version != addon.Spec.Version && len(unstarted) > 0 {
			if *req.Version == "" || !addonVersionRe.MatchString(*req.Version) {
				return fmt.Errorf("%w: version must be an image tag", ErrInvalid)
			}
			if err := checkEngineVersion(addon.Spec.Kind, *req.Version); err != nil {
				return err
			}
			if err := checkVariant(CreateAddonRequest{Kind: addon.Spec.Kind, Variant: addon.Spec.Variant, Version: *req.Version}, false); err != nil {
				return err
			}
			addon.Spec.Version = *req.Version
			addon.Spec.ImagePin = variantPin(addon.Spec.Variant, *req.Version)
			setNeverStarted(addon)
		}
		if req.Version != nil && *req.Version != addon.Spec.Version {
			return fmt.Errorf("%w: changing the version on a live addon is not supported — a new-version engine crash-loops against the old data directory; %s", ErrConflict, newVersionHint(addon, *req.Version))
		}
		if err := s.applyStorage(ctx, ns, addon, req.Size, req.StorageSize); err != nil {
			return err
		}
		// HA is IMMUTABLE on a live addon (docs/EDIT_SAFETY.md: size/ha/
		// storageSize/database are all "❌ No"). Flipping ha switches the
		// chart between the single-pod StatefulSet and the CloudNativePG
		// topology — DIFFERENT StatefulSets/PVCs. The old data PVC is
		// abandoned and an empty DB bootstraps in its place: silent data
		// loss. Refuse the toggle; a no-op patch (same value) is allowed
		// so RevertAddon and idempotent re-saves still pass. To actually
		// change HA: back up, delete, recreate at the new HA setting,
		// restore.
		if req.HA != nil && *req.HA != addon.Spec.HA {
			return fmt.Errorf("%w: changing HA on a live addon is not supported — it abandons the existing data PVC and bootstraps an empty DB; back up, recreate under a new name, then restore", ErrConflict)
		}
		if req.Database != nil && *req.Database != addon.Spec.Database {
			return fmt.Errorf("%w: changing the database name on a live addon is not supported — it orphans the existing data; back up, recreate under a new name, then restore", ErrConflict)
		}
		if req.Backup != nil {
			// Lazy-init the spec.backup struct so we can patch a single
			// field without overwriting the other one. The chart treats
			// missing fields as "use default" — Schedule "" → no cronjob,
			// RetentionDays 0 → keep forever (chart's prune step skips),
			// so a fresh block must start at the default, not Go's zero.
			if addon.Spec.Backup == nil {
				addon.Spec.Backup = &kube.KusoBackup{RetentionDays: DefaultBackupRetentionDays}
			}
			if req.Backup.Schedule != nil {
				s := strings.TrimSpace(*req.Backup.Schedule)
				// Empty disables the cronjob — that's the canonical "turn
				// off backups" path.
				if s != "" {
					var err error
					if s, err = normalizeBackupSchedule(s); err != nil {
						return err
					}
				}
				// Only a changed schedule is checked, so re-applying an
				// existing config (kuso apply) keeps working.
				if s != "" && s != addon.Spec.Backup.Schedule && !kube.AddonKindHasBackupProducer(addon.Spec.Kind) {
					return fmt.Errorf("%w: kuso has no backup producer for kind %s, so a backup schedule would never run; back it up outside kuso", ErrInvalid, addon.Spec.Kind)
				}
				addon.Spec.Backup.Schedule = s
			}
			if req.Backup.RetentionDays != nil {
				d := *req.Backup.RetentionDays
				// Cap at 3650 days (10 years) — anything larger is almost
				// certainly a typo (someone meant retention HOURS) and the
				// prune step's date arithmetic should stay sane. Negatives
				// are rejected; 0 means "keep forever" and is allowed.
				if d < 0 || d > 3650 {
					return fmt.Errorf("%w: backup retentionDays %d must be 0..3650", ErrInvalid, d)
				}
				addon.Spec.Backup.RetentionDays = d
			}
			if req.Backup.Bucket != nil {
				b := strings.TrimSpace(*req.Backup.Bucket)
				// Empty clears the override — back to the instance-wide
				// bucket. Anything else must be a plausible bucket name so
				// a typo fails here rather than as a broken upload later.
				if b != "" && !s3BucketName.MatchString(b) {
					return fmt.Errorf("%w: backup bucket %q must be 3-63 chars, lowercase alphanumeric with dots/hyphens", ErrInvalid, b)
				}
				addon.Spec.Backup.Bucket = b
			}
			if req.Backup.Exempt != nil {
				addon.Spec.Backup.Exempt = *req.Backup.Exempt
			}
		}
		if req.TLS != nil {
			// Same validation as Add: "disable"/"require", postgres-only.
			// The flip itself is live-safe (EDIT_SAFETY.md: pod template +
			// conn secret re-render; PVC untouched) — but subscribed envs
			// keep the stale sslmode until restarted.
			v := *req.TLS
			if v != "" && v != "disable" && v != "require" {
				return fmt.Errorf("%w: tls must be \"disable\" or \"require\", got %q", ErrInvalid, v)
			}
			if v == "require" && addon.Spec.Kind != "postgres" {
				return fmt.Errorf("%w: tls=require is only supported on kind=postgres addons", ErrInvalid)
			}
			// Only a change is refused, so a revision replay of an addon
			// that already carries the inert value still passes.
			if v == "require" && v != addon.Spec.TLS {
				ext := addon.Spec.External != nil && addon.Spec.External.SecretName != ""
				if msg := tlsRequireUnsupported(ext, addon.Spec.UseInstanceAddon); msg != "" {
					return fmt.Errorf("%w: %s", ErrInvalid, msg)
				}
			}
			addon.Spec.TLS = v
		}
		if req.SyncReplication != nil {
			v := *req.SyncReplication
			// A revision replay of an addon that never had it passes.
			if v != addon.Spec.SyncReplication {
				if err := checkSyncReplication(v, addon.Spec.Kind, addon.Spec.HA); err != nil {
					return err
				}
			}
			addon.Spec.SyncReplication = v
		}
		if req.WebUI != nil {
			addon.Spec.WebUI = nil
			if *req.WebUI {
				addon.Spec.WebUI = &kube.KusoAddonWebUI{Enabled: true}
			}
		}
		if req.Pooler != nil {
			// Lazy-init so toggling the pooler doesn't disturb other
			// spec fields. The chart treats a nil pooler block and
			// {enabled:false} identically (no pooler rendered).
			if addon.Spec.Pooler == nil {
				addon.Spec.Pooler = &kube.KusoAddonPooler{}
			}
			before := *addon.Spec.Pooler
			req.Pooler.apply(addon.Spec.Pooler)
			if *addon.Spec.Pooler != before {
				if err := validatePooler(*addon.Spec.Pooler); err != nil {
					return err
				}
				if ext := addon.Spec.External; ext != nil && ext.SecretName != "" && addon.Spec.Pooler.Enabled {
					if _, err := s.externalConnData(ctx, ns, addon.Name, ext, addon.Spec.Pooler); err != nil {
						return externalSourceError(err, ext, ns)
					}
				}
			}
		}
		// An addon that already has both keeps taking other changes.
		if !plainPoolerBefore && plainPoolerWithTLS(addon.Spec) {
			return fmt.Errorf("%w: %s", ErrInvalid, errPlainPooler)
		}
		return nil
	}
}

// AddonChange is one spec field an update changes.
type AddonChange struct {
	Field string `json:"field"`
	From  any    `json:"from"`
	To    any    `json:"to"`
}

// UpdatePreview is what Update would do, without doing it.
type UpdatePreview struct {
	DryRun  bool          `json:"dryRun"`
	Changes []AddonChange `json:"changes"`
	// Restarts: the addon's pods are replaced, so clients reconnect.
	Restarts bool `json:"restarts"`
}

// PreviewUpdate runs Update's checks against the live addon and reports the
// fields it would change, writing nothing.
func (s *Service) PreviewUpdate(ctx context.Context, project, name string, req UpdateAddonRequest) (*UpdatePreview, error) {
	ns := s.nsFor(ctx, project)
	cur, err := s.GetOwned(ctx, project, name)
	if err != nil {
		return nil, err
	}
	unstarted, err := s.unstartedPods(ctx, ns, project, name, req)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(cur)
	if err != nil {
		return nil, err
	}
	var next kube.KusoAddon
	if err := json.Unmarshal(raw, &next); err != nil {
		return nil, err
	}
	if err := s.updateMutation(ctx, ns, project, name, req, unstarted)(&next); err != nil {
		return nil, err
	}
	out := &UpdatePreview{DryRun: true, Changes: specChanges(cur.Spec, next.Spec), Restarts: req.restarts(cur) || len(unstarted) > 0}
	return out, nil
}

// specChanges lists the top-level spec fields that differ.
func specChanges(a, b kube.KusoAddonSpec) []AddonChange {
	toMap := func(v kube.KusoAddonSpec) map[string]any {
		var m map[string]any
		raw, _ := json.Marshal(v)
		_ = json.Unmarshal(raw, &m)
		return m
	}
	from, to := toMap(a), toMap(b)
	keys := map[string]bool{}
	for k := range from {
		keys[k] = true
	}
	for k := range to {
		keys[k] = true
	}
	out := []AddonChange{}
	for _, k := range slices.Sorted(maps.Keys(keys)) {
		if !reflect.DeepEqual(from[k], to[k]) {
			out = append(out, AddonChange{Field: k, From: from[k], To: to[k]})
		}
	}
	return out
}
