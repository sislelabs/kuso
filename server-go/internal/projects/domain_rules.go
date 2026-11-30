package projects

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"kuso/server/internal/kube"
	"kuso/server/internal/platformharden"
)

const (
	maxDomainPath        = 200
	maxDomainHeaders     = 20
	maxDomainHeaderValue = 2048
)

// Path and header values end up in a Traefik rule and Middleware, so both
// are matched against what is allowed instead of escaped.
var (
	domainPathRE   = regexp.MustCompile(`^(/[A-Za-z0-9._~-]+)+$`)
	domainHeaderRE = regexp.MustCompile(`^[A-Za-z0-9-]{1,128}$`)
)

// headerNamesDenied are response headers that frame the message, carry
// credentials, or that the proxy itself owns.
var headerNamesDenied = map[string]bool{
	"connection": true, "content-encoding": true, "content-length": true, "date": true,
	"host": true, "keep-alive": true, "location": true, "set-cookie": true, "te": true,
	"trailer": true, "transfer-encoding": true, "upgrade": true, "www-authenticate": true,
}

// normalizeDomainRules validates a domain's rules and returns them in
// stored form: no trailing slash, "/" as empty, hosts lowercased.
func normalizeDomainRules(host string, r kube.KusoDomainRules) (kube.KusoDomainRules, error) {
	bad := func(format string, a ...any) (kube.KusoDomainRules, error) {
		return kube.KusoDomainRules{}, fmt.Errorf("%w: domain %q: %s", ErrInvalid, host, fmt.Sprintf(format, a...))
	}
	r.Path = strings.TrimSuffix(strings.TrimSpace(r.Path), "/")
	r.RedirectTo = strings.ToLower(strings.TrimSpace(r.RedirectTo))
	if len(r.Headers) == 0 {
		r.Headers = nil
	}
	if r.IsZero() {
		return r, nil
	}
	if strings.HasPrefix(host, "*.") {
		return bad("path, stripPath, redirectTo and headers need an exact host, not a wildcard")
	}
	if r.Path != "" {
		if len(r.Path) > maxDomainPath || !domainPathRE.MatchString(r.Path) {
			return bad("path %q must start with / and use only letters, digits and . _ ~ - (max %d characters)", r.Path, maxDomainPath)
		}
		for _, seg := range strings.Split(r.Path, "/") {
			if seg == "." || seg == ".." {
				return bad("path %q must not contain . or .. segments", r.Path)
			}
		}
		if r.Path == "/.well-known" || strings.HasPrefix(r.Path+"/", "/.well-known/acme-challenge/") {
			return bad("path %q is reserved for certificate issuance", r.Path)
		}
	}
	if r.StripPath && r.Path == "" {
		return bad("stripPath needs a path")
	}
	if r.RedirectTo != "" {
		switch {
		case !validHostname(r.RedirectTo):
			return bad("redirectTo %q is not a valid hostname (a hostname only: path and query are kept)", r.RedirectTo)
		case r.RedirectTo == host:
			return bad("redirectTo points at the domain itself")
		case r.Path != "":
			return bad("redirectTo redirects the whole host and can't be combined with a path")
		}
	}
	if len(r.Headers) > maxDomainHeaders {
		return bad("at most %d headers", maxDomainHeaders)
	}
	seen := map[string]bool{}
	for name, value := range r.Headers {
		lower := strings.ToLower(name)
		switch {
		case !domainHeaderRE.MatchString(name):
			return bad("%q is not a valid header name", name)
		case headerNamesDenied[lower] || strings.HasPrefix(lower, "proxy-") || strings.HasPrefix(lower, "x-kuso-"):
			return bad("header %q can't be set here", name)
		case seen[lower]:
			return bad("header %q listed twice", name)
		case strings.TrimSpace(value) == "" || len(value) > maxDomainHeaderValue || !printableASCII(value):
			return bad("header %q needs a value of 1-%d printable ASCII characters", name, maxDomainHeaderValue)
		}
		seen[lower] = true
	}
	return r, nil
}

func printableASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

func serviceDomains(ds []kube.KusoDomain) []ServiceDomain {
	out := make([]ServiceDomain, len(ds))
	for i, d := range ds {
		out[i] = ServiceDomain(d)
	}
	return out
}

// checkRedirectChains refuses a redirect to a host that itself redirects:
// two of them can loop.
func checkRedirectChains(ds []ServiceDomain) error {
	redirects := map[string]bool{}
	for _, d := range ds {
		if d.RedirectTo != "" {
			redirects[d.Host] = true
		}
	}
	for _, d := range ds {
		if d.RedirectTo != "" && redirects[d.RedirectTo] {
			return fmt.Errorf("%w: domain %q redirects to %q, which is itself a redirect", ErrInvalid, d.Host, d.RedirectTo)
		}
	}
	return nil
}

// requireDomainMiddlewares refuses rules the chart can only serve with
// Traefik Middlewares when the instance has none: a redirect or a path
// strip that silently isn't applied routes traffic to the wrong place.
func (s *Service) requireDomainMiddlewares(ctx context.Context, rules ...kube.KusoDomainRules) error {
	if !slices.ContainsFunc(rules, func(r kube.KusoDomainRules) bool {
		return r.StripPath || r.RedirectTo != "" || len(r.Headers) > 0
	}) {
		return nil
	}
	on := false
	if s.Kube.Clientset != nil {
		var err error
		if on, err = platformharden.IngressMiddlewaresOn(ctx, s.Kube); err != nil {
			return fmt.Errorf("check ingress middlewares: %w", err)
		}
	}
	if !on {
		return fmt.Errorf("%w: stripPath, redirectTo and headers need Traefik middlewares, which are off on this instance; apply deploy/operator.yaml from the release to turn them on", ErrConflict)
	}
	return nil
}

// domainRoutesOf is the env-CR form of the rules in a service's domains.
func domainRoutesOf(ds []kube.KusoDomain) []kube.KusoDomainRoute {
	var out []kube.KusoDomainRoute
	for _, d := range ds {
		if !d.KusoDomainRules.IsZero() && !strings.HasPrefix(d.Host, "*.") {
			out = append(out, kube.KusoDomainRoute{Host: strings.ToLower(d.Host), KusoDomainRules: d.KusoDomainRules})
		}
	}
	return out
}

func routeOf(env *kube.KusoEnvironment, host string) kube.KusoDomainRules {
	for _, r := range env.Spec.DomainRoutes {
		if strings.EqualFold(r.Host, host) {
			return r.KusoDomainRules
		}
	}
	return kube.KusoDomainRules{}
}

// setRoute writes host's rules on env; zero rules remove the entry.
func setRoute(env *kube.KusoEnvironment, host string, rules kube.KusoDomainRules) {
	out := make([]kube.KusoDomainRoute, 0, len(env.Spec.DomainRoutes)+1)
	placed := rules.IsZero()
	for _, r := range env.Spec.DomainRoutes {
		if !strings.EqualFold(r.Host, host) {
			out = append(out, r)
			continue
		}
		if !placed {
			out = append(out, kube.KusoDomainRoute{Host: host, KusoDomainRules: rules})
			placed = true
		}
	}
	if !placed {
		out = append(out, kube.KusoDomainRoute{Host: host, KusoDomainRules: rules})
	}
	if len(out) == 0 {
		out = nil
	}
	env.Spec.DomainRoutes = out
}

// hostClaim is a host, or one path of it, an environment serves.
type hostClaim struct{ host, path string }

func rootClaims(hosts []string) []hostClaim {
	out := make([]hostClaim, len(hosts))
	for i, h := range hosts {
		out[i] = hostClaim{host: h}
	}
	return out
}

// envOrNil is the env CR, or nil when it doesn't exist.
func (s *Service) envOrNil(ctx context.Context, ns, name string) (*kube.KusoEnvironment, error) {
	env, err := s.Kube.GetKusoEnvironment(ctx, ns, name)
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get env: %w", err)
	}
	return env, nil
}
