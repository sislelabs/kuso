// Package hostroute answers "which environment serves this host and path"
// the way the kusoenvironment chart's Ingresses do. The activator routes
// with it and the request log attributes requests with it.
package hostroute

import (
	"path"
	"sort"
	"strings"

	"kuso/server/internal/kube"
)

// Index maps hosts (and paths of them) to targets.
type Index[T any] struct {
	exact map[string][]entry[T]
	wild  map[string]T // "*.<suffix>" → target
}

type entry[T any] struct {
	path   string // "" = the whole host
	strip  bool
	target T
}

// Match is a resolved target. Strip is the path prefix the app must not
// see, or "".
type Match[T any] struct {
	Target T
	Strip  string
}

func New[T any]() *Index[T] {
	return &Index[T]{exact: map[string][]entry[T]{}, wild: map[string]T{}}
}

// AddEnv registers every host env serves. The first claim of a host and
// path wins.
func (x *Index[T]) AddEnv(e *kube.KusoEnvironment, t T) {
	rules := make(map[string]kube.KusoDomainRules, len(e.Spec.DomainRoutes))
	for _, r := range e.Spec.DomainRoutes {
		if h := strings.ToLower(r.Host); h != "" {
			if _, dup := rules[h]; !dup {
				rules[h] = r.KusoDomainRules
			}
		}
	}
	for _, h := range append([]string{e.Spec.Host}, e.Spec.AdditionalHosts...) {
		h = strings.ToLower(strings.TrimSpace(h))
		if h == "" {
			continue
		}
		r := rules[h]
		x.addExact(h, entry[T]{path: r.Path, strip: r.StripPath, target: t})
		if strings.HasPrefix(h, "*.") {
			x.addWild(h, t)
		}
	}
	for _, w := range e.Spec.WildcardDomains {
		x.addWild(w.Host, t)
	}
}

func (x *Index[T]) addExact(host string, n entry[T]) {
	for _, cur := range x.exact[host] {
		if cur.path == n.path {
			return
		}
	}
	es := append(x.exact[host], n)
	sort.SliceStable(es, func(i, j int) bool { return len(es[i].path) > len(es[j].path) })
	x.exact[host] = es
}

func (x *Index[T]) addWild(host string, t T) {
	host = strings.ToLower(strings.TrimSpace(host))
	if host == "" {
		return
	}
	if _, taken := x.wild[host]; !taken {
		x.wild[host] = t
	}
}

// Lookup resolves host and URL path: the longest path claimed on the exact
// host, then a wildcard. Wildcards have one-label semantics
// ("*.example.com" covers "a.example.com", not "example.com" or
// "a.b.example.com").
func (x *Index[T]) Lookup(host, urlPath string) (Match[T], bool) {
	host = strings.ToLower(host)
	if es := x.exact[host]; len(es) > 0 {
		// Dot segments are resolved first, so "/api/../admin" is not under
		// "/api".
		clean := path.Clean("/" + urlPath)
		for _, e := range es {
			if e.path == "" || clean == e.path || strings.HasPrefix(clean, e.path+"/") {
				m := Match[T]{Target: e.target}
				if e.strip {
					m.Strip = e.path
				}
				return m, true
			}
		}
	}
	if dot := strings.IndexByte(host, '.'); dot > 0 {
		if t, ok := x.wild["*"+host[dot:]]; ok {
			return Match[T]{Target: t}, true
		}
	}
	return Match[T]{}, false
}
