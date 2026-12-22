package addons

// publictcp.go owns the opt-in public TCP endpoint for an addon:
// reads the cluster's configured port pool, allocates the next free
// port, and stamps spec.publicTCP.{enabled,port} on the addon CR so
// the helm chart can render the matching Traefik IngressRouteTCP.
//
// The pool is configured via the KUSO_TCP_PROXY_PORTS env var on the
// kuso-server Deployment (a range like "30000-30019"). When unset,
// EnablePublicTCP fails with a clear "not configured" error and the
// admin knows to widen the Traefik install. Free-port detection scans
// every KusoAddon cluster-wide for an existing spec.publicTCP.port —
// no separate database table; the CR itself is the source of truth.
// A ConfigMap per port, created before the CR is written, keeps two replicas
// from handing out the same one (claimPublicTCPPort).

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	"kuso/server/internal/kube"
)

// publicTCPMu saves two enables on this replica from walking over each
// other's claims. claimPublicTCPPort is what holds across replicas.
var publicTCPMu sync.Mutex

// PublicTCPPool returns the inclusive [lo, hi] range configured for
// the cluster. (0, 0, false) when the env var is unset / malformed —
// callers MUST surface that as "TCP proxy not configured on this
// cluster" rather than allocating off a fallback.
func PublicTCPPool() (lo, hi int32, ok bool) {
	raw := strings.TrimSpace(os.Getenv("KUSO_TCP_PROXY_PORTS"))
	if raw == "" {
		return 0, 0, false
	}
	parts := strings.SplitN(raw, "-", 2)
	if len(parts) != 2 {
		return 0, 0, false
	}
	a, err1 := strconv.Atoi(strings.TrimSpace(parts[0]))
	b, err2 := strconv.Atoi(strings.TrimSpace(parts[1]))
	if err1 != nil || err2 != nil || a <= 0 || b <= 0 || a > 65535 || b > 65535 || a > b {
		return 0, 0, false
	}
	return int32(a), int32(b), true
}

// ErrPublicTCPNotConfigured is returned when KUSO_TCP_PROXY_PORTS is
// unset/malformed — the operator hasn't reconfigured Traefik to host
// the entrypoint pool. Wraps ErrInvalid so the HTTP layer returns 400.
var ErrPublicTCPNotConfigured = fmt.Errorf("%w: public TCP proxy is not configured on this cluster (KUSO_TCP_PROXY_PORTS unset)", ErrInvalid)

// ErrPublicTCPPoolExhausted is returned when every port in the pool
// is already allocated.
var ErrPublicTCPPoolExhausted = fmt.Errorf("%w: every port in the public TCP pool is allocated; widen KUSO_TCP_PROXY_PORTS", ErrConflict)

// ErrPublicTCPS3Plaintext refuses a new public TCP port on an s3 addon:
// MinIO serves plain HTTP there, so object bodies, presigned URLs and the
// root user's signed requests would cross the internet in cleartext
// (BLOB-R3). Traefik's TCP router passes the bytes through untouched.
var ErrPublicTCPS3Plaintext = fmt.Errorf("%w: public TCP isn't available for s3: MinIO serves plain HTTP, so every object and the root user's requests would cross the internet unencrypted; reach it from a service in the project, or put a TLS-terminating proxy service in front of it and give that service a domain", ErrInvalid)

// PublicTCPWarning is the caveat returned with an existing exposure the
// current rules would refuse, "" when there is none.
func PublicTCPWarning(kind string) string {
	if kind == "s3" {
		return "this s3 addon is exposed over plain HTTP on a public port; disable it (kuso project addon public-tcp disable) once clients no longer need it"
	}
	return ""
}

// publicTCPKinds are the kinds the kusoaddon chart's public-tcp.yaml can
// route to (single-node topology). Keep in step with that template.
// redpanda is deliberately absent: it has no auth, auto-creates topics, and
// advertises only the in-cluster listener, so exposing it would publish an
// anonymous writable Kafka that off-cluster clients can't even use.
var publicTCPKinds = map[string]bool{
	"postgres": true, "redis": true, "valkey": true, "mongodb": true,
	"mysql": true, "rabbitmq": true, "clickhouse": true, "nats": true,
	"meilisearch": true, "s3": true,
}

// checkPublicTCPSupported refuses addons the chart can't expose, so the
// user gets a 400 instead of a port that never routes. With HA only
// postgres (via CNPG's -rw Service) and nats are routable: redis-ha's
// <name> reaches any of its pods (exposing <name>-primary is not built).
// External and instance-shared addons have
// no in-cluster pod of their own.
func checkPublicTCPSupported(spec *kube.KusoAddonSpec) error {
	switch {
	case spec.External != nil && spec.External.SecretName != "":
		return fmt.Errorf("%w: public TCP isn't available for an external addon; connect to the provider directly", ErrInvalid)
	case spec.UseInstanceAddon != "":
		return fmt.Errorf("%w: public TCP isn't available for an addon on the shared instance database", ErrInvalid)
	case !publicTCPKinds[spec.Kind]:
		return fmt.Errorf("%w: public TCP isn't supported for kind=%s", ErrInvalid, spec.Kind)
	case spec.HA && spec.Kind != "postgres" && spec.Kind != "nats":
		return fmt.Errorf("%w: public TCP isn't supported for HA %s (no primary-tracking Service to route to)", ErrInvalid, spec.Kind)
	}
	return nil
}

// maxPublicTCPSourceRanges matches the CRD's maxItems on
// spec.publicTCP.sourceRanges.
const maxPublicTCPSourceRanges = 64

// maxPublicTCPConnections bounds spec.publicTCP.maxConnections. Traefik's
// inFlightConn takes any int64; the cap only catches typos.
const maxPublicTCPConnections = 100000

// PublicTCPOptions are the optional access restrictions on a public TCP
// endpoint. A nil field leaves the addon's current value alone; a
// non-nil empty SourceRanges or a zero MaxConnections clears it.
type PublicTCPOptions struct {
	SourceRanges   *[]string `json:"sourceRanges,omitempty"`
	MaxConnections *int32    `json:"maxConnections,omitempty"`
}

func (o PublicTCPOptions) empty() bool {
	return o.SourceRanges == nil && o.MaxConnections == nil
}

// Normalize validates the options and rewrites each CIDR to its
// canonical network form, dropping duplicates.
func (o PublicTCPOptions) Normalize() (PublicTCPOptions, error) {
	if o.MaxConnections != nil && (*o.MaxConnections < 0 || *o.MaxConnections > maxPublicTCPConnections) {
		return o, fmt.Errorf("%w: maxConnections must be between 0 and %d", ErrInvalid, maxPublicTCPConnections)
	}
	if o.SourceRanges == nil {
		return o, nil
	}
	in := *o.SourceRanges
	if len(in) > maxPublicTCPSourceRanges {
		return o, fmt.Errorf("%w: at most %d sourceRanges, got %d", ErrInvalid, maxPublicTCPSourceRanges, len(in))
	}
	out := make([]string, 0, len(in))
	seen := map[string]bool{}
	for _, raw := range in {
		_, n, err := net.ParseCIDR(strings.TrimSpace(raw))
		if err != nil {
			return o, fmt.Errorf("%w: sourceRanges: %q is not a CIDR (e.g. 203.0.113.7/32)", ErrInvalid, raw)
		}
		c := n.String()
		if !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	o.SourceRanges = &out
	return o, nil
}

func (o PublicTCPOptions) applyTo(pt *kube.KusoAddonPublicTCP) {
	if o.SourceRanges != nil {
		pt.SourceRanges = nil
		if len(*o.SourceRanges) > 0 {
			pt.SourceRanges = append([]string(nil), (*o.SourceRanges)...)
		}
	}
	if o.MaxConnections != nil {
		pt.MaxConnections = *o.MaxConnections
	}
}

// CheckPublicTCP reports what EnablePublicTCP would refuse for an addon with
// this spec, without writing.
func CheckPublicTCP(spec *kube.KusoAddonSpec, opts PublicTCPOptions) error {
	if _, _, ok := PublicTCPPool(); !ok {
		return ErrPublicTCPNotConfigured
	}
	if _, err := opts.Normalize(); err != nil {
		return err
	}
	if err := checkPublicTCPSupported(spec); err != nil {
		return err
	}
	// An s3 exposure made before this check keeps its port
	// (reconcilehealth flags it), a new one is refused.
	if pt := spec.PublicTCP; spec.Kind == "s3" && (pt == nil || !pt.Enabled || pt.Port <= 0) {
		return ErrPublicTCPS3Plaintext
	}
	return nil
}

// EnablePublicTCP flips spec.publicTCP.{enabled:true,port:<allocated>}
// on the addon, allocating the next free port from the configured
// pool, and applies opts in the same write so a restricted endpoint is
// never briefly open to every source. Returns the resulting block.
// Idempotent: if the addon already has an allocated port it is kept and
// only opts are applied.
func (s *Service) EnablePublicTCP(ctx context.Context, project, name string, opts PublicTCPOptions) (*kube.KusoAddonPublicTCP, error) {
	lo, hi, _ := PublicTCPPool()
	opts, err := opts.Normalize()
	if err != nil {
		return nil, err
	}

	publicTCPMu.Lock()
	defer publicTCPMu.Unlock()

	// Idempotent: read the addon first; if already enabled with a
	// port, return that port and skip the allocator entirely.
	ns := s.nsFor(ctx, project)
	fqn := addonCRName(project, name)
	cur, err := s.Kube.GetKusoAddon(ctx, ns, fqn)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("%w: addon %s/%s", ErrNotFound, project, name)
		}
		return nil, fmt.Errorf("get addon: %w", err)
	}
	// Self-guard ownership: a pre-qualified name can resolve to a sibling
	// project's CR when project names overlap. Guard inside the Service
	// method so the guarantee doesn't depend on the handler precheck.
	if !addonOwnedByProject(cur, project) {
		return nil, fmt.Errorf("%w: addon %s/%s", ErrNotFound, project, name)
	}
	if err := CheckPublicTCP(&cur.Spec, opts); err != nil {
		return nil, err
	}
	if cur.Spec.PublicTCP != nil && cur.Spec.PublicTCP.Enabled && cur.Spec.PublicTCP.Port > 0 {
		if opts.empty() {
			return cur.Spec.PublicTCP, nil
		}
		return s.restrictPublicTCP(ctx, ns, fqn, project, name, opts)
	}

	// Build the in-use port set from every addon cluster-wide.
	inUse, err := s.usedPublicTCPPorts(ctx)
	if err != nil {
		return nil, fmt.Errorf("scan in-use ports: %w", err)
	}
	picked, err := s.claimPublicTCPPort(ctx, lo, hi, inUse, ns+"/"+fqn)
	if err != nil {
		return nil, err
	}

	updated, err := s.Kube.UpdateKusoAddonWithRetry(ctx, ns, fqn, func(a *kube.KusoAddon) error {
		// Re-check ownership on every retry — the fetched CR is re-read
		// each 409, and a pre-qualified name can resolve to a sibling
		// project's CR when project names overlap.
		if !addonOwnedByProject(a, project) {
			return fmt.Errorf("%w: addon %s/%s", ErrNotFound, project, name)
		}
		// Another replica may have enabled this same addon since the read.
		if a.Spec.PublicTCP != nil && a.Spec.PublicTCP.Enabled && a.Spec.PublicTCP.Port > 0 {
			opts.applyTo(a.Spec.PublicTCP)
			return nil
		}
		a.Spec.PublicTCP = &kube.KusoAddonPublicTCP{Enabled: true, Port: picked}
		opts.applyTo(a.Spec.PublicTCP)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("patch addon: %w", err)
	}
	return updated.Spec.PublicTCP, nil
}

const (
	publicTCPClaimPrefix = "kuso-public-tcp-port-"
	publicTCPClaimTTL    = 2 * time.Minute
)

// claimPublicTCPPort picks a free port and claims it in a ConfigMap. The CR
// write is per addon, so it can't stop two replicas giving one port to two
// addons, and Traefik would then route one's clients to the other. A claim
// whose addon doesn't hold the port after a while is free again.
func (s *Service) claimPublicTCPPort(ctx context.Context, lo, hi int32, inUse map[int32]bool, addon string) (int32, error) {
	if s.Kube.Clientset == nil {
		return 0, errors.New("no kube client")
	}
	cms := s.Kube.Clientset.CoreV1().ConfigMaps(s.Namespace)
	for p := lo; p <= hi; p++ {
		if inUse[p] {
			continue
		}
		claim := &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{
				Name: publicTCPClaimPrefix + strconv.Itoa(int(p)), Namespace: s.Namespace,
				Labels: map[string]string{"app.kubernetes.io/managed-by": "kuso-server"},
			},
			Data: map[string]string{"addon": addon, "at": time.Now().UTC().Format(time.RFC3339)},
		}
		_, err := cms.Create(ctx, claim, metav1.CreateOptions{})
		if err == nil {
			return p, nil
		}
		if !apierrors.IsAlreadyExists(err) {
			return 0, fmt.Errorf("claim port %d: %w", p, err)
		}
		cur, err := cms.Get(ctx, claim.Name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return 0, fmt.Errorf("read claim of port %d: %w", p, err)
		}
		if at, err := time.Parse(time.RFC3339, cur.Data["at"]); err == nil && cur.Data["addon"] != addon && time.Since(at) < publicTCPClaimTTL {
			continue
		}
		claim.ResourceVersion = cur.ResourceVersion
		_, err = cms.Update(ctx, claim, metav1.UpdateOptions{})
		if apierrors.IsConflict(err) || apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return 0, fmt.Errorf("claim port %d: %w", p, err)
		}
		return p, nil
	}
	return 0, ErrPublicTCPPoolExhausted
}

// restrictPublicTCP applies opts to an addon whose port is already
// allocated.
func (s *Service) restrictPublicTCP(ctx context.Context, ns, fqn, project, name string, opts PublicTCPOptions) (*kube.KusoAddonPublicTCP, error) {
	updated, err := s.Kube.UpdateKusoAddonWithRetry(ctx, ns, fqn, func(a *kube.KusoAddon) error {
		if !addonOwnedByProject(a, project) {
			return fmt.Errorf("%w: addon %s/%s", ErrNotFound, project, name)
		}
		pt := a.Spec.PublicTCP
		if pt == nil || !pt.Enabled || pt.Port <= 0 {
			return fmt.Errorf("%w: public TCP on addon %s/%s was disabled concurrently; enable it again", ErrConflict, project, name)
		}
		opts.applyTo(pt)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("patch addon: %w", err)
	}
	return updated.Spec.PublicTCP, nil
}

// DisablePublicTCP clears the public-TCP block on the addon, freeing
// its port back to the pool. Idempotent: a no-op when already off.
func (s *Service) DisablePublicTCP(ctx context.Context, project, name string) error {
	ns := s.nsFor(ctx, project)
	fqn := addonCRName(project, name)
	_, err := s.Kube.UpdateKusoAddonWithRetry(ctx, ns, fqn, func(a *kube.KusoAddon) error {
		// Self-guard ownership inside the closure so it re-checks on every
		// 409 retry — a pre-qualified name can resolve to a sibling
		// project's CR when project names overlap.
		if !addonOwnedByProject(a, project) {
			return fmt.Errorf("%w: addon %s/%s", ErrNotFound, project, name)
		}
		// Clear both fields so the chart unrenders the IngressRouteTCP
		// AND the next EnablePublicTCP allocates fresh (a stale port
		// left behind would otherwise sit in usedPublicTCPPorts).
		a.Spec.PublicTCP = nil
		return nil
	})
	if err != nil && !errors.Is(err, ErrNotFound) {
		return fmt.Errorf("patch addon: %w", err)
	}
	return nil
}

// usedPublicTCPPorts returns the set of ports already allocated to
// addons cluster-wide. A multi-tenant deployment would scope this to
// the caller's namespace; kuso is single-tenant so a global scan is
// correct AND the allocator must avoid the *whole* cluster's range.
//
// The list goes to the apiserver, never the informer cache: the cache
// lags the port the previous allocation just wrote, so two enables in
// quick succession both picked the same lowest free port.
func (s *Service) usedPublicTCPPorts(ctx context.Context) (map[int32]bool, error) {
	used := map[int32]bool{}
	err := s.Kube.EachLive(ctx, kube.GVRAddons, "", func(u *unstructured.Unstructured) error {
		var a kube.KusoAddon
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(u.Object, &a); err != nil {
			return fmt.Errorf("decode addon %s: %w", u.GetName(), err)
		}
		if pt := a.Spec.PublicTCP; pt != nil && pt.Port > 0 {
			used[pt.Port] = true
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return used, nil
}
