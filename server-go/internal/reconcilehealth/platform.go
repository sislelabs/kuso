package reconcilehealth

import (
	"context"
	"os"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/buildkit"
	"kuso/server/internal/buildkittls"
	"kuso/server/internal/envisolation"
	"kuso/server/internal/health"
	"kuso/server/internal/nodejoin"
	"kuso/server/internal/platformdrift"
	"kuso/server/internal/reqlog"
	"kuso/server/internal/version"
)

// Platform posture: settings whose safe value isn't switched on by an
// upgrade, because flipping them on a live install could break builds,
// joins or paging. They are reported here, never paged.
const (
	KindBuildkitTLSOff   Kind = "buildkitd_tls_off"
	KindK3sServerToken   Kind = "k3s_server_token"
	KindHeartbeatUnset   Kind = "heartbeat_unset"
	KindNodeIPsReachable Kind = "node_ips_reachable"
	// KindPlatformManifest: a platform object still runs an older manifest
	// than this release ships, waits for an answer or failed to update
	// (warning), or keeps local values (info).
	KindPlatformManifest Kind = "platform_manifest"
	// KindPlatformDown: a component of kuso itself isn't serving.
	KindPlatformDown Kind = "platform_down"
	// KindAccessLogOff: deploy checks and the request log have no traffic to read.
	KindAccessLogOff        Kind = "access_log_off"
	platformType                 = "platform"
	heartbeatEnv                 = "KUSO_HEARTBEAT_URL" // read by internal/health/heartbeat.go
	k3sTokenSecretName           = "kuso-k3s-token"
	buildkitdDeploymentName      = "kuso-buildkitd"
)

// platformIssues reads ns (the home namespace) and this process's env.
// A read error skips that check rather than reporting a guess.
func (s *Scanner) platformIssues(ctx context.Context, ns string) []Issue {
	out := s.platformDown(ctx, ns)
	if iss, ok := s.buildkitTLSIssue(ctx, ns); ok {
		out = append(out, iss)
	}
	out = append(out, k3sTokenIssues(ns)...)
	if iss, ok := s.nodeIPIssue(ctx, ns); ok {
		out = append(out, iss)
	}
	out = append(out, s.manifestIssues(ctx, ns)...)
	if iss, ok := s.operatorMemoryIssue(ctx); ok {
		out = append(out, iss)
	}
	if iss, ok := s.accessLogIssue(ctx); ok {
		out = append(out, iss)
	}
	if strings.TrimSpace(os.Getenv(heartbeatEnv)) == "" {
		out = append(out, Issue{
			Resource: "kuso-server", Namespace: ns, Type: platformType,
			Kind: KindHeartbeatUnset, Severity: SeverityInfo,
			Summary: "No external heartbeat is configured",
			Detail: "Every in-cluster alert needs kuso-server and its database. If the control-plane Postgres goes down " +
				"and kuso-server restarts during the outage, nothing pages. An external dead-man's switch notices the pings stop.",
			Fix:        "Create a check on healthchecks.io (or similar) and set KUSO_HEARTBEAT_URL on kuso-server",
			RunbookCmd: "kubectl -n kuso set env deploy/kuso-server KUSO_HEARTBEAT_URL=https://hc-ping.com/<uuid>",
		})
	}
	return out
}

// accessLogIssue says once what would otherwise read as "not enough traffic
// to judge" on every deploy. KUSO_REQUEST_LOG=off is a choice, not a problem.
func (s *Scanner) accessLogIssue(ctx context.Context) (Issue, bool) {
	if !reqlog.LoadConfig().Enabled {
		return Issue{}, false
	}
	pods, err := reqlog.Pods(ctx, s.Kube)
	if err != nil || len(pods) == 0 {
		return Issue{}, false
	}
	st, err := reqlog.Detect(ctx, s.Kube)
	if err != nil || !st.Found || st.Enabled {
		return Issue{}, false
	}
	return Issue{
		Resource: "traefik", Namespace: pods[0].Namespace, Type: platformType,
		Kind: KindAccessLogOff, Severity: SeverityInfo,
		Summary: "Traefik access log is off, so deploy checks can't see traffic",
		Detail: "A deploy is judged only by restarts, new errors in the logs and the service's own checks: " +
			"a rise in 5xx answers or slow requests goes unnoticed. The Requests tab stays empty too.",
		Fix: "Turn the log on (it restarts the Traefik pods once): https://github.com/sislelabs/kuso/blob/main/docs/REQUEST_LOG.md",
	}, true
}

// platformEffects says what stops while a component is down.
var platformEffects = map[string]string{
	"Traefik":                "No app, and not kuso itself, can be reached from outside.",
	"registry":               "Builds fail, and a pod that moves to another node can't pull its image.",
	"buildkitd":              "Builds wait.",
	"activator":              "Sleeping services can't be woken. Services that can sleep are sent past it to their pods after a minute.",
	"kuso-operator":          "Deploys and settings are accepted but not applied.",
	"CoreDNS":                "Apps can't resolve their databases or each other.",
	"pgbouncer":              "kuso-server can't reach its database.",
	"control-plane Postgres": "kuso-server can't reach its database.",
	"Prometheus":             "No metrics; idle services aren't put to sleep.",
	"cert-manager":           "Certificates aren't issued or renewed.",
	"cert-manager-webhook":   "Certificates aren't issued or renewed.",
	"CNPG operator":          "Highly available databases don't fail over.",
}

func (s *Scanner) platformDown(ctx context.Context, ns string) []Issue {
	seen := ""
	if s.Settings != nil {
		// Unreadable: what was here before is unknown, so only what is here
		// now is judged.
		seen, _ = s.Settings.GetSetting(ctx, health.PlatformSeenSetting)
	}
	var out []Issue
	for _, p := range health.PlatformProblems(ctx, s.Kube, ns, seen) {
		out = append(out, Issue{
			Resource: p.Name, Namespace: p.Namespace, Type: platformType, Kind: KindPlatformDown, Severity: SeverityCritical,
			Summary: p.Component + " is down: " + p.Reason,
			Detail:  platformEffects[p.Component],
		})
	}
	return out
}

func (s *Scanner) manifestIssues(ctx context.Context, ns string) []Issue {
	items, err := platformdrift.Check(ctx, s.Kube, ns)
	if err != nil {
		return nil
	}
	var out []Issue
	for _, it := range items {
		iss := Issue{
			Resource: it.Name, Namespace: ns, Type: platformType, Kind: KindPlatformManifest,
			Detail: "Differs in: " + strings.Join(it.Fields, ", "),
			Fix: "Review the diff, then apply deploy/" + it.File + " as cluster-admin. " +
				"kubectl apply also resets fields the manifest sets that were edited on this cluster.",
			RunbookCmd: "kubectl diff -f https://raw.githubusercontent.com/sislelabs/kuso/" + version.Version() + "/deploy/" + it.File,
		}
		id := it.Kind + "/" + it.Name
		switch it.State {
		case platformdrift.StateOutdated:
			iss.Severity = SeverityWarning
			iss.Summary = it.Kind + " " + it.Name + " is older than this kuso release and has to be applied by hand"
			if it.Detail != "" {
				iss.Detail = it.Detail + ". " + iss.Detail
			}
		case platformdrift.StateEdited:
			iss.Severity = SeverityInfo
			iss.Summary = it.Kind + " " + it.Name + " keeps this cluster's values where this release has others"
			iss.Fix, iss.RunbookCmd = "Nothing to do. To take the release's values, apply deploy/"+it.File+" as cluster-admin.", ""
		case platformdrift.StatePending, platformdrift.StateHeld, platformdrift.StateWaiting:
			iss.Severity = SeverityInfo
			iss.Summary = it.Kind + " " + it.Name + " is about to be updated to this release"
			if it.State != platformdrift.StatePending {
				iss.Summary = it.Kind + " " + it.Name + " " + it.Detail
			}
			iss.Fix, iss.RunbookCmd = "", ""
		case platformdrift.StateConflict:
			iss.Severity = SeverityWarning
			iss.Summary = it.Kind + " " + it.Name + " was changed on this cluster and by this release, so kuso left it alone"
			iss.Detail = conflictDetail(it.Conflicts)
			if it.Detail != "" {
				iss.Detail = strings.ToUpper(it.Detail[:1]) + it.Detail[1:] + ".\n" + iss.Detail
			}
			iss.Fix = "Keep your values or take the release's. Only the fields above are affected; everything else this release changed is updated either way. A config file counts as one field."
			iss.Resolve = &Resolve{Object: id, Answers: []platformdrift.Answer{platformdrift.KeepMine, platformdrift.TakeRelease}}
			iss.RunbookCmd = "kuso upgrade resolve " + id + " --keep-mine   # or --take-release"
		case platformdrift.StateFailed:
			iss.Severity = SeverityWarning
			iss.Summary = "Updating " + it.Kind + " " + it.Name + " to this release failed"
			iss.Detail = it.Detail
			iss.Fix = "Fix the cause and try again, or stay on the older version until a release changes it. The platform pieces after it wait until then."
			iss.Resolve = &Resolve{Object: id, Answers: []platformdrift.Answer{platformdrift.Retry, platformdrift.KeepMine}}
			iss.RunbookCmd = "kuso upgrade resolve " + id + " --retry   # or --keep-mine"
		default:
			continue
		}
		out = append(out, iss)
	}
	return out
}

func conflictDetail(cs []platformdrift.Conflict) string {
	var lines []string
	for _, c := range cs {
		l := c.Field + "\n  yours:   " + c.Yours + "\n  release: " + c.Release
		if c.Was != "" {
			l += "\n  was:     " + c.Was
		}
		lines = append(lines, l)
	}
	return strings.Join(lines, "\n")
}

func (s *Scanner) buildkitTLSIssue(ctx context.Context, ns string) (Issue, bool) {
	if pods, err := s.Kube.Clientset.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: buildkit.PodLabel, Limit: 1}); err != nil || len(pods.Items) == 0 {
		return Issue{}, false
	}
	sec, err := s.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, buildkittls.SecretName, metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return Issue{}, false
	}
	if err == nil && string(sec.Data["enabled"]) == "true" {
		return Issue{}, false
	}
	return Issue{
		Resource: buildkitdDeploymentName, Namespace: ns, Type: platformType,
		Kind: KindBuildkitTLSOff, Severity: SeverityWarning,
		Summary: "The shared build daemon accepts unauthenticated clients",
		Detail: "Mutual TLS on kuso-buildkitd is off. kuso-server turns it on once no build is in flight, unless an operator " +
			"switched it off or the running daemon predates the tls volume. Until then user build code, " +
			"such as a static buildCmd or a fork-PR preview build, can open its own buildkit session and write cache " +
			"another project's build later reads.",
		Fix:        "Turn on client certificates for kuso-buildkitd (restarts the daemons; running builds are interrupted)",
		RunbookCmd: "kuso api POST system/buildkit-tls -f enabled=true",
	}, true
}

func (s *Scanner) nodeIPIssue(ctx context.Context, ns string) (Issue, bool) {
	net, err := (&envisolation.Service{Kube: s.Kube, HomeNS: ns}).NetworkSettings(ctx, s.Settings)
	if err != nil || !net.Exposed {
		return Issue{}, false
	}
	detail := "App pods with internet egress and Dockerfile RUN steps can open connections to the nodes' public IPs (" +
		strings.Join(net.NodeCIDRs, ", ") + "): the Kubernetes API, the kubelet, SSH and anything else a node listens on. " +
		"The traffic starts inside the cluster, so a cloud firewall in front of the nodes does not see it. " +
		"Calls to your own domains keep working: they are rewritten to Traefik first. A pod that uses a node's IP on purpose " +
		"(SSH to the host, a database published on the host) would lose it."
	if !net.HairpinSafe {
		detail += " On this cluster Traefik has no LoadBalancer Service publishing a node IP, so check that apps can still call their own domains after switching; the command refuses without force=true."
	}
	return Issue{
		Resource: "nodes", Namespace: ns, Type: platformType,
		Kind: KindNodeIPsReachable, Severity: SeverityWarning,
		Summary: "App pods and builds can reach the nodes' public IPs", Detail: detail,
		Fix:        "Block node IPs in the egress policies of every project and the build daemon (no pod restarts)",
		RunbookCmd: "kuso instance-config network-settings set blockNodeIPs=true",
	}, true
}

func k3sTokenIssues(ns string) []Issue {
	if nodejoin.UsingServerToken() {
		return []Issue{{
			Resource: k3sTokenSecretName, Namespace: ns, Type: platformType,
			Kind: KindK3sServerToken, Severity: SeverityWarning,
			Summary:    "Joining nodes receive the k3s server token",
			Detail:     nodejoin.ServerTokenJoinWarning,
			Fix:        "Start k3s with an agent token and store it as KUSO_K3S_AGENT_TOKEN, or refuse server-token joins",
			RunbookCmd: "kubectl -n kuso set env deploy/kuso-server KUSO_NODE_JOIN_REQUIRE_AGENT_TOKEN=true",
		}}
	}
	if strings.TrimSpace(os.Getenv("KUSO_K3S_TOKEN")) != "" {
		return []Issue{{
			Resource: k3sTokenSecretName, Namespace: ns, Type: platformType,
			Kind: KindK3sServerToken, Severity: SeverityInfo,
			Summary: "The k3s server token is still stored next to the agent token",
			Detail: "Joins use KUSO_K3S_AGENT_TOKEN, so KUSO_K3S_TOKEN (which also unlocks the cluster CA keys) " +
				"is unused but still readable in the kuso-k3s-token Secret and kuso-server's env.",
			Fix:        "Remove KUSO_K3S_TOKEN from kuso-k3s-token and restart kuso-server",
			RunbookCmd: `kubectl -n kuso patch secret kuso-k3s-token --type=json -p '[{"op":"remove","path":"/data/KUSO_K3S_TOKEN"}]' && kubectl -n kuso rollout restart deploy/kuso-server`,
		}}
	}
	return nil
}

// KindControlPlaneDB: the kuso-server answering can't reach its Postgres.
const KindControlPlaneDB Kind = "control_plane_db"

// WithControlPlaneDBDown is rep with the database outage first. The scan
// can't see it: kuso-postgres may be scaled down or external, and a cached
// report predates the outage. rep is shared, so it is copied.
func WithControlPlaneDBDown(rep *Report, ns string, since time.Time) *Report {
	out := *rep
	iss := Issue{
		Resource: "kuso-server", Namespace: ns, Type: platformType, Kind: KindControlPlaneDB, Severity: SeverityCritical,
		Summary: "kuso can't reach its database",
		Detail: "Changes are refused, and lists kept in the database (builds, revisions, errors, log search) are empty or stale. " +
			"Apps keep serving, and what kuso reads from the cluster still works.",
		Fix: "check the control-plane Postgres (kuso-postgres, or the database KUSO_DB_DSN points at)",
	}
	if !since.IsZero() {
		iss.Summary += " since " + since.UTC().Format(time.RFC3339)
	}
	out.Issues = append([]Issue{iss}, rep.Issues...)
	out.Critical++
	return &out
}
