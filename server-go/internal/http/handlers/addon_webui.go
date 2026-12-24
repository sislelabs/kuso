package handlers

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"regexp"
	"strings"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/addons"
	"kuso/server/internal/auth"
	"kuso/server/internal/db"
)

// AddonWebUIHandler reverse-proxies the addon's built-in HTTP console
// (mailpit's mail viewer, NATS monitor, ...) through the kuso server.
// No new ingress; access is gated by the caller's kuso session +
// project Viewer role (Editor for non-GET/HEAD/OPTIONS). Kinds without
// a known UI port return 404.
//
// Why proxy instead of issuing an ingress per UI:
//   - Single sign-on: the user is already authenticated to kuso, no
//     extra password to manage or rotate.
//   - No DNS records, no LE cert per UI, no rate-limit cost.
//   - Kuso server already runs behind TLS, so the UI inherits that
//     posture without a separate ingress class config.
//
// Tradeoff: the kuso server holds the streaming connections in
// memory. Fine for administrative UIs used briefly; we'd revisit if
// someone tried to ship a high-traffic console this way.
type AddonWebUIHandler struct {
	Svc    *addons.Service
	DB     *db.DB
	Logger *slog.Logger
}

// addonWebUIPort returns the in-cluster HTTP port a given addon kind
// exposes its built-in web console on, or 0 if the kind has no
// known UI. Kept as a single source of truth so the handler + the
// dashboard's "is UI available?" check stay aligned.
//
// Why a static table: addons of the same kind always pin the same
// port via their helm chart (Service.spec.ports), so there's no
// per-instance variance to discover. A future kind with a configurable
// port would need a richer mechanism (read the Service ports), but
// every kind we ship today is fixed.
func addonWebUIPort(kind string) int32 {
	switch kind {
	case "mailpit":
		return 8025
	case "nats":
		return 8222
	case "rabbitmq":
		return 15672
	}
	return 0
}

// Mount registers the proxy under /api/projects/{p}/addons/{a}/webui/*.
// Every HTTP method is forwarded; WebSocket upgrades pass through
// because httputil.ReverseProxy hands the hijacked connection back to
// the upstream Service unmodified.
func (h *AddonWebUIHandler) Mount(r chi.Router) {
	r.Handle("/api/projects/{project}/addons/{addon}/webui", http.HandlerFunc(h.Proxy))
	r.Handle("/api/projects/{project}/addons/{addon}/webui/*", http.HandlerFunc(h.Proxy))
}

// Proxy is the actual reverse-proxy entrypoint. Resolves the addon's
// in-cluster Service URL, strips the routing prefix, and lets
// httputil.ReverseProxy do the streaming. Errors during resolve
// surface as 4xx/5xx; transport errors during proxying are written
// by the proxy's own ErrorHandler.
func (h *AddonWebUIHandler) Proxy(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := projectCtx(r)
	defer cancel()

	project := chi.URLParam(r, "project")
	addon := chi.URLParam(r, "addon")

	// Permission: reading the mail catcher / NATS monitor is a viewer
	// operation, but the proxy forwards every method, and the upstream
	// UIs mutate on non-safe ones (mailpit DELETE wipes the inbox,
	// RabbitMQ POST/PUT/DELETE manage queues), so those need Editor.
	// requireProjectAccess re-resolves the caller's effective role from
	// the DB and is the real gate.
	if !requireProjectAccess(ctx, w, h.DB, project, addonWebUIMinRole(r.Method)) {
		return
	}

	// Resolve the addon CR — we need the kind to map to a UI port
	// and to confirm webUI is enabled on this instance.
	//
	// Ownership: MUST go through GetOwned, never a raw AddonFQN/CRName
	// fetch. CRName tolerates pre-qualified input, so with overlapping
	// project names ("foo" vs "foo-bar") a foo-authorized viewer passing
	// addon="foo-bar-pg" would resolve foo-bar's CR and get proxied into
	// its web console (see the bug-class comment on addonOwnedByProject).
	// GetOwned verifies the fetched CR's spec.project and returns the
	// same ErrNotFound as a missing addon, so existence isn't leaked.
	cr, err := h.Svc.GetOwned(ctx, project, addon)
	if err != nil {
		if errors.Is(err, addons.ErrNotFound) {
			writeErr(w, http.StatusNotFound, err.Error())
			return
		}
		writeErr(w, http.StatusBadGateway, "resolve addon: "+err.Error())
		return
	}
	ns := h.Svc.NamespaceFor(ctx, project)
	// The upstream Service is named after the CR we actually resolved —
	// not a string re-derivation of the URL params.
	fqn := cr.Name
	if cr.Spec.WebUI == nil || !cr.Spec.WebUI.Enabled {
		writeErr(w, http.StatusNotFound, "webUI is not enabled on this addon")
		return
	}
	port := addonWebUIPort(cr.Spec.Kind)
	if port == 0 {
		writeErr(w, http.StatusNotFound, fmt.Sprintf("kind %q has no known web UI port", cr.Spec.Kind))
		return
	}

	// In-cluster target. The addon's Service is named the same as
	// the CR fqn and lives in the project's exec namespace. We talk
	// HTTP to the cluster-DNS name directly — no ingress, no TLS,
	// because we're inside the same cluster as the addon Service.
	target := &url.URL{
		Scheme: "http",
		Host:   fmt.Sprintf("%s.%s.svc.cluster.local:%d", fqn, ns, port),
	}

	// Strip the prefix so the upstream sees the URL it expects
	// ("/" for mailpit's SPA, not "/api/projects/X/addons/Y/webui/").
	// httputil.ReverseProxy doesn't strip path prefixes; we have to
	// rewrite r.URL.Path before handing it off.
	prefix := fmt.Sprintf("/api/projects/%s/addons/%s/webui", project, addon)
	r.URL.Path = strings.TrimPrefix(r.URL.Path, prefix)
	if r.URL.Path == "" {
		// SPAs commonly redirect "" → "/" on first load; without
		// this the upstream sees an empty path and 404s.
		r.URL.Path = "/"
	}
	// The escaped path wins where it differs: RabbitMQ's default vhost is %2F.
	// A prefix it spells otherwise leaves it stale, and Go then ignores it.
	r.URL.RawPath = strings.TrimPrefix(r.URL.RawPath, prefix)

	proxy := newAddonWebUIProxy(target, prefix, consoleOrigin(r))
	proxy.ErrorHandler = func(rw http.ResponseWriter, _ *http.Request, perr error) {
		h.Logger.Warn("addon webui proxy error",
			"project", project, "addon", addon, "target", target.Host, "err", perr)
		writeErr(rw, http.StatusBadGateway, "upstream addon unavailable")
	}
	proxy.ServeHTTP(w, r)
}

// newAddonWebUIProxy builds the reverse proxy to an addon console with
// the caller's kuso credentials stripped from every outbound request.
// prefix is the kuso-side path the console is mounted under.
func newAddonWebUIProxy(target *url.URL, prefix, origin string) *httputil.ReverseProxy {
	proxy := &httputil.ReverseProxy{Rewrite: func(pr *httputil.ProxyRequest) {
		pr.SetURL(target)
		pr.Out.Host = pr.In.Host
		pr.SetXForwarded() // Rewrite drops client-sent X-Forwarded-*
		stripKusoCredentials(pr.Out.Header)
	}}
	proxy.ModifyResponse = func(res *http.Response) error {
		confineConsoleResponse(res, prefix, origin)
		return nil
	}
	return proxy
}

// webUIContentSandbox runs a document in an opaque origin with no scripts,
// so attacker-influenced HTML can't call /api with the viewer's session.
const webUIContentSandbox = "sandbox allow-popups allow-popups-to-escape-sandbox allow-downloads"

// confineConsoleResponse limits what an addon console can do to the kuso
// origin it is served from. Its cookies are pinned under prefix with no
// Domain, and kuso.* names are dropped so it can't overwrite the session.
// Documents that carry data rather than the console's own app shell
// (mailpit's /view/<id>.html mail bodies, message parts under /api/) are
// sandboxed. The shell keeps scripts and same-origin storage, which the
// consoles need, under consoleShellPolicy.
func confineConsoleResponse(res *http.Response, prefix, origin string) {
	if raw := res.Header.Values("Set-Cookie"); len(raw) > 0 {
		res.Header.Del("Set-Cookie")
		for _, line := range raw {
			c, err := http.ParseSetCookie(line)
			if err != nil || isKusoCookie(c.Name) {
				continue
			}
			c.Domain = ""
			c.Path = prefix + "/" + strings.TrimPrefix(c.Path, "/")
			res.Header.Add("Set-Cookie", c.String())
		}
	}
	// These reach past the mount, to the whole dashboard origin (S-4).
	for _, name := range []string{
		"Service-Worker-Allowed", "Clear-Site-Data", "Report-To", "Reporting-Endpoints", "NEL",
		"Strict-Transport-Security", "Alt-Svc", "Accept-CH", "Critical-CH", "Origin-Agent-Cluster", "Set-Login",
	} {
		res.Header.Del(name)
	}
	// RefuseConsoleOriginatedAPI keys off the Referer; don't let the
	// console's own policy turn it off for every request it makes.
	res.Header.Set("Referrer-Policy", "same-origin")
	if res.Request == nil {
		return
	}
	p := res.Request.URL.Path
	confineLocation(res.Header, p, prefix, origin)
	last := p[strings.LastIndex(p, "/")+1:]
	if strings.HasPrefix(p, "/api/") || (strings.HasPrefix(p, "/view/") && strings.Contains(last, ".")) {
		res.Header.Set("Content-Security-Policy", webUIContentSandbox)
	} else if pol := consoleShellPolicy(origin, prefix); pol != "" {
		res.Header.Add("Content-Security-Policy", pol)
	}
}

// confineLocation keeps a console's redirects inside its mount (S6-2). CSP
// stops matching paths once a fetch is redirected, so a redirect from the
// mount to /api would carry the session cookie to the kuso API. The upstream
// sees paths without the mount, so its own absolute paths are mapped into
// it; redirects to another site are left alone.
func confineLocation(h http.Header, upstreamPath, prefix, origin string) {
	loc := h.Get("Location")
	if loc == "" {
		return
	}
	mount := prefix + "/"
	u, err := url.Parse(loc)
	if err != nil {
		h.Set("Location", mount)
		return
	}
	base := &url.URL{Path: prefix + upstreamPath}
	if o, err := url.Parse(origin); err == nil {
		base.Scheme, base.Host = o.Scheme, o.Host
	}
	// Cookies are kept per host, whatever the port or scheme, so any URL on
	// the kuso host is the kuso origin here.
	host := func(x *url.URL) string { return strings.TrimSuffix(strings.ToLower(x.Hostname()), ".") }
	if u.Host != "" && host(u) != host(base) {
		return
	}
	r := base.ResolveReference(u)
	// Browsers also read a backslash as a slash and %2e as a dot.
	norm := strings.NewReplacer(`\`, "/", "%5c", "/", "%2e", ".").Replace(strings.ToLower(r.EscapedPath()))
	for _, seg := range strings.Split(norm, "/") {
		if seg == "." || seg == ".." {
			h.Set("Location", mount)
			return
		}
	}
	path := r.EscapedPath()
	if path != prefix && !strings.HasPrefix(path, mount) {
		path = prefix + "/" + strings.TrimLeft(path, `/\`)
	}
	out := &url.URL{RawPath: path, RawQuery: r.RawQuery, Fragment: r.Fragment}
	out.Path, _ = url.PathUnescape(path)
	h.Set("Location", out.String())
}

// consoleShellPolicy confines a console's own pages (SEC-6). They share
// the kuso origin, so the session cookie rides any request they make,
// and the Referer that RefuseConsoleOriginatedAPI checks can be
// suppressed or chosen by a script. The policy keeps a console's fetches,
// WebSockets, frames, workers and form posts inside its own mount, and
// the sandbox (scripts and same-origin storage kept, popups not) stops it
// opening a same-origin window onto the dashboard or /api and reading it.
// KUSO_CONSOLE_CONFINE=off turns it off if a console needs more.
func consoleShellPolicy(origin, prefix string) string {
	if origin == "" || strings.EqualFold(os.Getenv("KUSO_CONSOLE_CONFINE"), "off") {
		return ""
	}
	mount := origin + prefix + "/"
	return "connect-src " + mount + "; frame-src " + mount + "; worker-src " + mount +
		"; form-action " + mount + "; sandbox allow-scripts allow-same-origin allow-forms allow-modals allow-downloads"
}

// consoleOrigin is the scheme and host the browser used to reach kuso.
func consoleOrigin(r *http.Request) string {
	if r.Host == "" {
		return ""
	}
	scheme := "http"
	if auth.RequestIsHTTPS(r) {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

// consolePrefixRE matches the kuso-side mount of an addon console.
var consolePrefixRE = regexp.MustCompile(`^/api/projects/[^/]+/addons/[^/]+/webui(?:/|$)`)

// IsConsolePath reports whether a request goes to an addon console rather
// than to kuso.
func IsConsolePath(path string) bool { return consolePrefixRE.MatchString(path) }

func consolePrefix(path string) string {
	return strings.TrimSuffix(consolePrefixRE.FindString(path), "/")
}

// RefuseConsoleOriginatedAPI rejects /api requests that a page served
// from an addon console sends anywhere other than its own console mount.
// Consoles share the kuso origin (and so the session cookie), so a
// script-injection bug in RabbitMQ's or Mailpit's UI could otherwise
// call any kuso API as the viewer. The dashboard never issues requests
// from a console URL, so this costs nothing legitimate. It keys off the
// Referer, which a deliberate script can suppress; it closes ordinary
// payloads, not a targeted one. Only a separate console origin closes
// it fully.
func RefuseConsoleOriginatedAPI(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ref := r.Header.Get("Referer"); ref != "" && strings.HasPrefix(r.URL.Path, "/api/") {
			if u, err := url.Parse(ref); err == nil && (u.Host == "" || strings.EqualFold(u.Host, r.Host)) {
				if from := consolePrefix(u.Path); from != "" && consolePrefix(r.URL.Path) != from {
					writeErr(w, http.StatusForbidden, "requests from an addon console may only reach that console")
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

// addonWebUIMinRole is Viewer for safe methods and Editor otherwise.
func addonWebUIMinRole(method string) db.ProjectRole {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return db.ProjectRoleViewer
	}
	return db.ProjectRoleEditor
}

// isKusoCookie reports whether a cookie name is kuso's own: the session
// under either name, the OAuth state and invite token, or any other
// kuso.* or kuso_* cookie.
func isKusoCookie(name string) bool {
	n := strings.ToLower(name)
	for _, prefix := range []string{"__host-", "__secure-"} {
		n = strings.TrimPrefix(n, prefix)
	}
	return strings.HasPrefix(n, "kuso.") || strings.HasPrefix(n, "kuso_")
}

// stripKusoCredentials removes the caller's kuso session from a request
// headed to an addon pod, so a compromised addon image can't replay it
// against /api. Drops Bearer Authorization (the kuso JWT; non-Bearer
// schemes such as RabbitMQ's Basic auth are the addon's own creds and
// pass through), kuso.* cookies, and the `kuso.bearer, <jwt>` pair in
// Sec-WebSocket-Protocol.
func stripKusoCredentials(h http.Header) {
	if a := h.Get("Authorization"); len(a) >= 7 && strings.EqualFold(a[:7], "bearer ") {
		h.Del("Authorization")
	}

	if cookies := h.Values("Cookie"); len(cookies) > 0 {
		kept := []string{}
		for _, line := range cookies {
			for _, part := range strings.Split(line, ";") {
				part = strings.TrimSpace(part)
				if part == "" {
					continue
				}
				name, _, _ := strings.Cut(part, "=")
				if isKusoCookie(strings.TrimSpace(name)) {
					continue
				}
				kept = append(kept, part)
			}
		}
		h.Del("Cookie")
		if len(kept) > 0 {
			h.Set("Cookie", strings.Join(kept, "; "))
		}
	}

	if protos := h.Values("Sec-WebSocket-Protocol"); len(protos) > 0 {
		var all []string
		for _, line := range protos {
			for _, p := range strings.Split(line, ",") {
				if p = strings.TrimSpace(p); p != "" {
					all = append(all, p)
				}
			}
		}
		kept := []string{}
		for i := 0; i < len(all); i++ {
			if all[i] == "kuso.bearer" {
				i++ // the JWT rides in the next slot
				continue
			}
			if strings.HasPrefix(all[i], "eyJ") && strings.Count(all[i], ".") == 2 {
				continue
			}
			kept = append(kept, all[i])
		}
		h.Del("Sec-WebSocket-Protocol")
		if len(kept) > 0 {
			h.Set("Sec-WebSocket-Protocol", strings.Join(kept, ", "))
		}
	}
}
