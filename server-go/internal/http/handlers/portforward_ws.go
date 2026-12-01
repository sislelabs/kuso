package handlers

// portforward_ws.go hosts the addon port-forward WebSocket: a single
// raw TCP stream tunnelled from the operator's CLI through the kuso
// server to an addon pod, so a developer can run psql / TablePlus /
// any local tool against a cluster-internal database without the
// addon being publicly reachable.
//
//	GET /ws/projects/{project}/addons/{addon}/portforward[?target=&port=]
//
// Without a target the tunnel goes to the addon's own Service on its first
// port. target names one of the addon's other Services ("<addon>-pooler")
// or pods ("<addon>-0.<addon>") as its conn Secret spells them, and port a
// port it declares.
//
// The kuso server fronts the kube `pods/portforward` subresource so
// the browser/CLI never needs cluster credentials. Each WS connection
// proxies exactly ONE TCP connection — the client opens N WS
// connections for N concurrent psql tabs. That maps 1:1 to how
// kubectl port-forward multiplexes underneath and keeps this handler
// short.
//
// Wire protocol: raw binary frames in both directions. WS binary →
// pod stdin (the TCP byte stream). Pod stdout → WS binary.
//
// Who may open one is decided by addonTunnels, on connect and while the
// stream is open.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/gorilla/websocket"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/transport/spdy"
	"k8s.io/streaming/pkg/httpstream"

	"kuso/server/internal/addons"
	"kuso/server/internal/audit"
	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	"kuso/server/internal/kube"
)

// PortForwardWSHandler serves the addon TCP-tunnel WebSocket.
type PortForwardWSHandler struct {
	Svc    *addons.Service // namespace + addon CR resolution
	Kube   *kube.Client    // SPDY portforward transport
	Issuer *auth.Issuer
	DB     *db.DB
	Audit  *audit.Service
	Logger *slog.Logger
	// Production is projects.Service.ProductionAddons. Nil leaves tunnels to
	// admins.
	Production func(ctx context.Context, project string) (map[string]bool, error)

	// Per-user concurrency cap. A misbehaving CLI must not open
	// unbounded port-forward streams against the kube apiserver.
	mu     sync.Mutex
	active map[string]int
}

// One stream is one TCP connection, so this has to fit an app's connection
// pools (`kuso dev`), not just a few psql tabs.
const maxPortForwardsPerUser = 64

// Mount registers the route on the public router (the WS handler
// rolls its own JWT + access gate, like the logs/terminal WS).
func (h *PortForwardWSHandler) Mount(r chi.Router) {
	if h.Production != nil {
		h.Production = cachedProductionAddons(h.Production)
	}
	r.Get("/ws/projects/{project}/addons/{addon}/portforward", h.PortForward)
}

// PortForward upgrades to a WebSocket and tunnels one TCP connection
// through to the addon's primary pod on its Service's target port.
func (h *PortForwardWSHandler) PortForward(w http.ResponseWriter, r *http.Request) {
	claims, respHeader, ok := authenticateWS(w, r, h.Issuer)
	if !ok {
		return
	}
	r = r.WithContext(auth.ContextWithClaims(r.Context(), claims))
	project := chi.URLParam(r, "project")
	addon := chi.URLParam(r, "addon")
	homeNS := ""
	if h.Svc != nil {
		homeNS = h.Svc.Namespace
	}
	tunnels := &addonTunnels{Kube: h.Kube, Namespace: homeNS, DB: h.DB, Production: h.Production}
	actx, acancel := context.WithTimeout(r.Context(), 10*time.Second)
	err := checkEnvScope(actx, claims, project, addonEnvTargets(h.Kube, homeNS, project, addon))
	if err != nil {
		err = fmt.Errorf("%w: %w", errTunnelRefused, err)
	} else {
		err = tunnels.check(actx, project, addon)
	}
	acancel()
	if err != nil {
		writeErr(w, http.StatusForbidden, err.Error())
		return
	}

	if !h.acquireSlot(claims.UserID) {
		writeErr(w, http.StatusTooManyRequests, "too many concurrent port-forward sessions")
		return
	}
	defer h.releaseSlot(claims.UserID)

	// Resolve the addon's Service: pick the Ready pod + targetPort.
	rctx, rcancel := context.WithTimeout(r.Context(), 10*time.Second)
	want := addonTarget{Host: r.URL.Query().Get("target")}
	if p := r.URL.Query().Get("port"); p != "" {
		n, perr := strconv.ParseUint(p, 10, 16)
		if perr != nil || n == 0 {
			rcancel()
			writeErr(w, http.StatusBadRequest, "port must be 1-65535")
			return
		}
		want.Port = int32(n)
	}
	want.OwnPodsOnly = !auth.CallerIsInstanceAdmin(claims)
	ns, podName, port, ownerProject, err := h.resolveAddonTarget(rctx, project, addon, want)
	rcancel()
	if err != nil {
		// An addon that doesn't exist under this project — including a
		// pre-qualified name that resolves a SIBLING project's CR (the
		// GetOwned ownership check) — is a 404, same as any missing
		// resource, so existence isn't leaked.
		if errors.Is(err, addons.ErrNotFound) {
			writeErr(w, http.StatusNotFound, err.Error())
			return
		}
		if errors.Is(err, errAddonTarget) {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		// 503: a present-but-unhealthy addon is "not available right
		// now", not a 4xx client error.
		writeErr(w, http.StatusServiceUnavailable, "addon target not available: "+err.Error())
		return
	}

	conn, err := upgrader.Upgrade(w, r, respHeader)
	if err != nil {
		return // upgrader wrote its own error
	}
	defer conn.Close()

	if h.Audit != nil {
		h.Audit.Log(r.Context(), audit.Entry{
			User:     claims.UserID,
			Severity: "warn",
			Action:   "addon.portforward",
			// Audit the RESOLVED CR's owner project, not the caller-
			// supplied URL param — this is the most privileged data-access
			// path in the product and its trail must not be forgeable by
			// naming games in the URL.
			Pipeline: ownerProject,
			App:      addon,
			Resource: "kuspod",
			Message:  fmt.Sprintf("port-forward opened to pod %s on :%d", podName, port),
		})
	}

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	conn.SetCloseHandler(func(code int, text string) error {
		cancel()
		return nil
	})

	watchWSAccess(ctx, cancel, conn, h.Issuer, claims, func(ctx context.Context, _ *auth.Claims) bool {
		return tunnels.check(ctx, project, addon) == nil
	})

	// Open the kube port-forward stream pair (data + error) for ONE
	// TCP connection. The kuso WS carries that data stream end-to-end.
	dataStream, errorStream, closeStreams, err := h.openPortForwardStreams(ctx, ns, podName, port)
	if err != nil {
		msg := "[kuso] portforward setup failed: " + err.Error()
		// A cluster installed before pods/portforward was added to the
		// kuso-server-managed-ns ClusterRole 403s here. It can't self-heal (the
		// server can't escalate its own RBAC), so point the operator at the
		// one-time cluster-admin fix instead of leaving a cryptic kube error.
		if strings.Contains(err.Error(), "pods/portforward") && strings.Contains(err.Error(), "forbidden") {
			msg += "\n[kuso] this cluster's RBAC predates pods/portforward. A cluster-admin must re-apply the manifest once:\n" +
				"[kuso]   kubectl apply -f https://github.com/sislelabs/kuso/releases/latest/download/... (deploy/server-go.yaml)\n" +
				"[kuso] or: kubectl -n kuso patch clusterrole kuso-server-managed-ns --type=json \\\n" +
				"[kuso]      -p='[{\"op\":\"add\",\"path\":\"/rules/-\",\"value\":{\"apiGroups\":[\"\"],\"resources\":[\"pods/portforward\"],\"verbs\":[\"create\"]}}]'"
		}
		_ = conn.WriteMessage(websocket.TextMessage, []byte(msg))
		return
	}
	defer closeStreams()

	// Drain the kube error stream into the logger (and force-close
	// the session on a non-empty error) — kubelet reports a stream
	// error here, not on the data stream.
	go func() {
		buf, rerr := io.ReadAll(errorStream)
		if rerr != nil && !errors.Is(rerr, io.EOF) {
			h.Logger.Warn("portforward error stream", "addon", addon, "err", rerr)
		}
		if len(buf) > 0 {
			h.Logger.Warn("portforward kube error", "addon", addon, "msg", string(buf))
			cancel()
		}
	}()

	// Bidirectional bridge: WS ↔ port-forward data stream.
	bridge(ctx, conn, dataStream, h.Logger)

	conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
	_ = conn.WriteControl(
		websocket.CloseMessage,
		websocket.FormatCloseMessage(websocket.CloseNormalClosure, "session closed"),
		time.Now().Add(2*time.Second),
	)
}

// addonTarget picks one of an addon's endpoints; the zero value is its own
// Service's first port.
type addonTarget struct {
	Host string
	Port int32
	// OwnPodsOnly refuses a pod that isn't labelled as the addon's: an addon
	// can share its name with a Service kuso itself or another app runs.
	OwnPodsOnly bool
}

// errAddonTarget is a target or port the addon does not own.
var errAddonTarget = errors.New("not an endpoint of this addon")

// resolveAddonTarget finds the namespace, a Ready pod, and the
// container target port for an addon endpoint. The Service for an addon
// is named after the addon CR (e.g. "distill-db"); we read its selector
// + ports and list pods matching.
//
// Ownership: the addon CR is fetched via GetOwned, which verifies the
// resolved CR's spec.project matches the URL's project. A raw
// AddonFQN/CRName lookup tolerates pre-qualified names, so with
// overlapping project names ("foo" vs "foo-bar") a caller on foo
// passing addon="foo-bar-pg" would otherwise tunnel straight into
// foo-bar's database. The returned ownerProject is the CR's actual
// owner (for the audit trail), never the caller-supplied URL param.
// Any other Service or pod must carry this addon's label for the same
// reason: "foo-pg-x" is also how another addon's Service may be named.
func (h *PortForwardWSHandler) resolveAddonTarget(ctx context.Context, project, addon string, want addonTarget) (ns, podName string, port int32, ownerProject string, err error) {
	cr, err := h.Svc.GetOwned(ctx, project, addon)
	if err != nil {
		return "", "", 0, "", err
	}
	ownerProject = cr.Spec.Project
	if ownerProject == "" {
		// Older CRs predate spec.project; GetOwned verified the project
		// label instead, so the URL project is the confirmed owner.
		ownerProject = project
	}
	ns = h.Svc.NamespaceFor(ctx, project)
	fqn := cr.Name

	svcName, pod := fqn, ""
	if want.Host != "" {
		svcName = want.Host
		if p, rest, ok := strings.Cut(want.Host, "."); ok {
			pod, svcName = p, rest
		}
	}
	services := h.Kube.Clientset.CoreV1().Services(ns)
	svc, err := services.Get(ctx, svcName, metav1.GetOptions{})
	if want.Host == "" && apierrors.IsNotFound(err) {
		// HA Postgres is a CloudNativePG cluster: only -rw, -ro and -r.
		svc, err = services.Get(ctx, fqn+"-rw", metav1.GetOptions{})
	}
	if err != nil {
		if want.Host != "" && apierrors.IsNotFound(err) {
			return "", "", 0, "", fmt.Errorf("%w: %s", errAddonTarget, want.Host)
		}
		return "", "", 0, "", fmt.Errorf("get service %s/%s: %w", ns, svcName, err)
	}
	if svc.Name != fqn && !labelledForAddon(svc.Labels, fqn) {
		return "", "", 0, "", fmt.Errorf("%w: %s", errAddonTarget, want.Host)
	}

	if pod != "" {
		p, perr := h.Kube.Clientset.CoreV1().Pods(ns).Get(ctx, pod, metav1.GetOptions{})
		if apierrors.IsNotFound(perr) || perr == nil && !labelledForAddon(p.Labels, fqn) {
			return "", "", 0, "", fmt.Errorf("%w: %s", errAddonTarget, want.Host)
		}
		if perr != nil {
			return "", "", 0, "", fmt.Errorf("get pod %s: %w", pod, perr)
		}
		if want.OwnPodsOnly && !podOfAddon(p, fqn, project) {
			return "", "", 0, "", fmt.Errorf("%w: %s", errAddonTarget, want.Host)
		}
		if p.Status.Phase != corev1.PodRunning || !isPodReady(p) {
			return "", "", 0, "", fmt.Errorf("pod %s is not Ready", pod)
		}
		for _, c := range p.Spec.Containers {
			for _, cp := range c.Ports {
				if want.Port == 0 || cp.ContainerPort == want.Port {
					return ns, p.Name, cp.ContainerPort, ownerProject, nil
				}
			}
		}
		return "", "", 0, "", fmt.Errorf("%w: pod %s has no port %d", errAddonTarget, pod, want.Port)
	}

	if len(svc.Spec.Ports) == 0 {
		return "", "", 0, "", fmt.Errorf("service %s has no ports", svc.Name)
	}
	// targetPort is what the pod listens on; that's the port-forward
	// target. When it's a name (e.g. "postgres") we need to resolve
	// it against the pod's container port.
	tp := svc.Spec.Ports[0].TargetPort
	if want.Port != 0 {
		i := slices.IndexFunc(svc.Spec.Ports, func(p corev1.ServicePort) bool { return p.Port == want.Port })
		if i < 0 {
			return "", "", 0, "", fmt.Errorf("%w: service %s has no port %d", errAddonTarget, svc.Name, want.Port)
		}
		tp = svc.Spec.Ports[i].TargetPort
	}
	if len(svc.Spec.Selector) == 0 {
		return "", "", 0, "", fmt.Errorf("service %s has no selector (headless?) — cannot resolve a pod", svc.Name)
	}
	sel := labelSelector(svc.Spec.Selector)
	pods, err := h.Kube.Clientset.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: sel})
	if err != nil {
		return "", "", 0, "", fmt.Errorf("list pods %s: %w", sel, err)
	}
	var chosen *corev1.Pod
	for i := range pods.Items {
		p := &pods.Items[i]
		if p.Status.Phase != corev1.PodRunning {
			continue
		}
		if isPodReady(p) {
			chosen = p
			break
		}
	}
	if chosen == nil {
		return "", "", 0, "", fmt.Errorf("no Ready pod for service %s", svc.Name)
	}
	if want.OwnPodsOnly && !podOfAddon(chosen, fqn, project) {
		return "", "", 0, "", fmt.Errorf("%w: %s", errAddonTarget, svc.Name)
	}
	resolved, err := resolveTargetPort(chosen, tp)
	if err != nil {
		return "", "", 0, "", err
	}
	return ns, chosen.Name, resolved, ownerProject, nil
}

// labelledForAddon reports whether an object belongs to the addon CR fqn:
// the chart's label, or CloudNativePG's on what it creates for an HA one.
func labelledForAddon(labels map[string]string, fqn string) bool {
	return labels["kuso.sislelabs.com/addon"] == fqn || labels["cnpg.io/cluster"] == fqn
}

// podOfAddon reports whether the addon chart (or CloudNativePG, from the
// labels the chart gave it) made the pod for this addon of project.
func podOfAddon(p *corev1.Pod, fqn, project string) bool {
	return p.Labels["kuso.sislelabs.com/addon"] == fqn && p.Labels[kube.LabelProject] == project
}

// openPortForwardStreams opens a single TCP-equivalent stream pair on
// the named pod's targetPort via the kube apiserver's
// pods/portforward subresource. Returns the data stream (bidirectional
// TCP-equivalent), the error stream (kubelet error messages — read
// separately so they can't intermix with the data path), and a
// closer that tears the whole connection down.
func (h *PortForwardWSHandler) openPortForwardStreams(ctx context.Context, ns, podName string, port int32) (data, errStream httpstream.Stream, closer func(), err error) {
	req := h.Kube.Clientset.CoreV1().RESTClient().
		Post().
		Resource("pods").
		Namespace(ns).
		Name(podName).
		SubResource("portforward")

	transport, upgrader, err := spdy.RoundTripperFor(h.Kube.Config)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("spdy transport: %w", err)
	}
	dialer := spdy.NewDialerForStreaming(upgrader, &http.Client{Transport: transport}, "POST", req.URL())

	streamConn, _, err := dialer.Dial(portforwardProtocolV1Name)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("dial portforward: %w", err)
	}

	// Port-forward stream protocol: each TCP connection is a pair of
	// (data, error) streams identified by a "requestID" header and the
	// targeted port. We open one pair here per WS — the CLI opens N
	// WSes for N psql tabs.
	headers := http.Header{}
	headers.Set("streamType", "error")
	headers.Set("port", strconv.Itoa(int(port)))
	headers.Set("requestID", "0")
	errStream, err = streamConn.CreateStream(headers)
	if err != nil {
		streamConn.Close()
		return nil, nil, nil, fmt.Errorf("create error stream: %w", err)
	}

	headers.Set("streamType", "data")
	data, err = streamConn.CreateStream(headers)
	if err != nil {
		streamConn.Close()
		return nil, nil, nil, fmt.Errorf("create data stream: %w", err)
	}

	closer = func() {
		_ = data.Close()
		_ = errStream.Close()
		_ = streamConn.Close()
		_ = ctx.Err() // silence unused
	}
	return data, errStream, closer, nil
}

// portforwardProtocolV1Name is kube's port-forward subprotocol id.
const portforwardProtocolV1Name = "portforward.k8s.io"

// bridge proxies bytes between the WebSocket and the kube data
// stream until either side closes.
func bridge(ctx context.Context, ws *websocket.Conn, ds io.ReadWriteCloser, logger *slog.Logger) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	ws.SetReadLimit(wsPortForwardMaxInbound)
	ka := startWSKeepalive(ctx, ws)
	done := make(chan struct{}, 2)

	// pod → ws
	go func() {
		defer func() { done <- struct{}{} }()
		buf := make([]byte, 32*1024)
		for {
			n, err := ds.Read(buf)
			if n > 0 {
				if werr := ws.SetWriteDeadline(time.Now().Add(wsWriteTimeout)); werr != nil {
					return
				}
				if werr := ws.WriteMessage(websocket.BinaryMessage, buf[:n]); werr != nil {
					return
				}
			}
			if err != nil {
				if !errors.Is(err, io.EOF) && ctx.Err() == nil {
					logger.Debug("portforward read", "err", err)
				}
				return
			}
		}
	}()

	// ws → pod
	go func() {
		defer func() { done <- struct{}{} }()
		for {
			_, msg, err := ka.read()
			if err != nil {
				return
			}
			if len(msg) == 0 {
				continue
			}
			if _, werr := ds.Write(msg); werr != nil {
				return
			}
		}
	}()

	select {
	case <-ctx.Done():
	case <-done:
	}
}

// resolveTargetPort turns a Service.targetPort (which can be an int
// or a port-name like "postgres") into the int port the pod listens
// on. Mirrors the kube lookup kubectl port-forward does.
func resolveTargetPort(pod *corev1.Pod, tp intstr.IntOrString) (int32, error) {
	if tp.Type == intstr.Int {
		return tp.IntVal, nil
	}
	name := tp.StrVal
	for _, c := range pod.Spec.Containers {
		for _, p := range c.Ports {
			if p.Name == name {
				return p.ContainerPort, nil
			}
		}
	}
	return 0, fmt.Errorf("targetPort %q not found in pod %s containers", name, pod.Name)
}

// labelSelector turns a Service.Selector map into a comma-separated
// key=value string suitable for ListOptions.LabelSelector.
func labelSelector(sel map[string]string) string {
	out := ""
	for k, v := range sel {
		if out != "" {
			out += ","
		}
		out += k + "=" + v
	}
	return out
}

// isPodReady reports whether the pod has a Ready condition set to
// True. A pod can be Running but not Ready (still passing startup
// probes) — port-forwarding to it would hit a refused connection.
func isPodReady(p *corev1.Pod) bool {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

func (h *PortForwardWSHandler) acquireSlot(userID string) bool {
	if userID == "" {
		userID = "_anon"
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.active == nil {
		h.active = map[string]int{}
	}
	if h.active[userID] >= maxPortForwardsPerUser {
		return false
	}
	h.active[userID]++
	return true
}

func (h *PortForwardWSHandler) releaseSlot(userID string) {
	if userID == "" {
		userID = "_anon"
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.active != nil && h.active[userID] > 0 {
		h.active[userID]--
	}
}
