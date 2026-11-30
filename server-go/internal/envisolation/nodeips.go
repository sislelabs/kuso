package envisolation

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
)

// NodeIPBlockSetting is the Setting row holding "on"/"off". Unset falls
// back to KUSO_BLOCK_NODE_IPS, which hack/install.sh sets on fresh installs;
// older installs have neither and stay off.
const NodeIPBlockSetting = "network.blockNodeIPs"

// SettingReader is the part of *db.DB the toggle needs.
type SettingReader interface {
	GetSetting(ctx context.Context, key string) (string, error)
}

// NodeIPBlock resolves the toggle and where the value came from: "setting",
// "env" or "default".
func NodeIPBlock(ctx context.Context, st SettingReader) (on bool, source string, err error) {
	if st != nil {
		v, err := st.GetSetting(ctx, NodeIPBlockSetting)
		if err != nil {
			return false, "", fmt.Errorf("read %s: %w", NodeIPBlockSetting, err)
		}
		if v != "" {
			return truthy(v), "setting", nil
		}
	}
	if v := strings.TrimSpace(os.Getenv("KUSO_BLOCK_NODE_IPS")); v != "" {
		return truthy(v), "env", nil
	}
	return false, "default", nil
}

func truthy(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "on", "yes":
		return true
	}
	return false
}

// IngressHairpinSafe reports whether blocking cidrs keeps a pod's call to
// its own public URL working. With Traefik behind a LoadBalancer Service
// that publishes a node's IP, kube-proxy rewrites that call to a Traefik
// pod before NetworkPolicy is evaluated. A Traefik on the host network is
// reached on the node IP itself, which the block would refuse.
func IngressHairpinSafe(svcs []corev1.Service, cidrs []string) bool {
	if len(cidrs) == 0 {
		return true
	}
	for i := range svcs {
		s := &svcs[i]
		if s.Spec.Type != corev1.ServiceTypeLoadBalancer ||
			(s.Name != "traefik" && s.Labels["app.kubernetes.io/name"] != "traefik") {
			continue
		}
		for _, in := range s.Status.LoadBalancer.Ingress {
			if slices.Contains(cidrs, in.IP+"/32") {
				return true
			}
		}
	}
	return false
}

// NetworkSettings is what GET /api/admin/settings/network returns.
type NetworkSettings struct {
	BlockNodeIPs bool   `json:"blockNodeIPs"`
	Source       string `json:"source"`
	// NodeCIDRs are the public node addresses the block covers.
	NodeCIDRs []string `json:"nodeCIDRs"`
	// Exposed: nodes have public IPs and tenant pods and builds can reach
	// them, past any cloud firewall.
	Exposed     bool `json:"exposed"`
	HairpinSafe bool `json:"hairpinSafe"`
}

// NetworkSettings reads the toggle and what it covers on this cluster.
func (s *Service) NetworkSettings(ctx context.Context, st SettingReader) (*NetworkSettings, error) {
	on, source, err := NodeIPBlock(ctx, st)
	if err != nil {
		return nil, err
	}
	nodes, err := s.Kube.Clientset.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list nodes: %w", err)
	}
	ptrs := make([]*corev1.Node, 0, len(nodes.Items))
	for i := range nodes.Items {
		ptrs = append(ptrs, &nodes.Items[i])
	}
	out := &NetworkSettings{BlockNodeIPs: on, Source: source, NodeCIDRs: PublicNodeCIDRs(ptrs)}
	if out.NodeCIDRs == nil {
		out.NodeCIDRs = []string{}
	}
	out.Exposed = !on && len(out.NodeCIDRs) > 0
	out.HairpinSafe = true
	if len(out.NodeCIDRs) > 0 {
		var svcs []corev1.Service
		for _, ns := range []string{"traefik", "kube-system", s.HomeNS} {
			l, err := s.Kube.Clientset.CoreV1().Services(ns).List(ctx, metav1.ListOptions{})
			if err != nil {
				return nil, fmt.Errorf("list services in %s: %w", ns, err)
			}
			svcs = append(svcs, l.Items...)
		}
		out.HairpinSafe = IngressHairpinSafe(svcs, out.NodeCIDRs)
	}
	return out, nil
}

const (
	buildkitEgressPolicy = "kuso-buildkitd-egress"
	// nodeBlockAnnotation lists the except entries the syncer added, so a
	// later pass can take back its own and leave an admin's alone.
	nodeBlockAnnotation = "kuso.sislelabs.com/node-block-cidrs"
)

// syncBuildkitEgress keeps the node CIDRs in the public-egress exceptions of
// the BuildKit daemon's policy: Dockerfile RUN steps run in the daemon's
// network namespace. An upgrade re-applies the shipped policy without them;
// the next pass puts them back.
func (s *Syncer) syncBuildkitEgress(ctx context.Context, cidrs []string) error {
	pols := s.Kube.Clientset.NetworkingV1().NetworkPolicies(s.HomeNS)
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		np, err := pols.Get(ctx, buildkitEgressPolicy, metav1.GetOptions{})
		if err != nil {
			return err
		}
		if !applyNodeBlock(np, cidrs) {
			return nil
		}
		_, err = pols.Update(ctx, np, metav1.UpdateOptions{})
		return err
	})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

func applyNodeBlock(np *networkingv1.NetworkPolicy, cidrs []string) bool {
	var mine []string
	if v := np.Annotations[nodeBlockAnnotation]; v != "" {
		mine = strings.Split(v, ",")
	}
	changed := false
	var added []string
	for i := range np.Spec.Egress {
		for j := range np.Spec.Egress[i].To {
			b := np.Spec.Egress[i].To[j].IPBlock
			if b == nil || b.CIDR != "0.0.0.0/0" {
				continue
			}
			var next []string
			for _, c := range b.Except {
				if !slices.Contains(mine, c) || slices.Contains(cidrs, c) {
					next = append(next, c)
				}
			}
			for _, c := range cidrs {
				if !slices.Contains(next, c) {
					next = append(next, c)
					added = append(added, c)
				} else if slices.Contains(mine, c) {
					added = append(added, c)
				}
			}
			if !slices.Equal(b.Except, next) {
				b.Except = next
				changed = true
			}
		}
	}
	ann := strings.Join(added, ",")
	if np.Annotations[nodeBlockAnnotation] == ann {
		return changed
	}
	if ann == "" {
		delete(np.Annotations, nodeBlockAnnotation)
		return true
	}
	if np.Annotations == nil {
		np.Annotations = map[string]string{}
	}
	np.Annotations[nodeBlockAnnotation] = ann
	return true
}
