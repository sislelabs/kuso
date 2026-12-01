// Package secretflow decides, in one place, whether a change by a caller who
// may not read a project's secrets would let them: change what code runs
// with those secrets, send one somewhere they choose, or move one to where
// they can read it.
//
// The handlers refuse what they can see in a request. This package judges
// the outcome instead: guard.go wraps the kube clients, so every write made
// on such a caller's request is compared as the workloads it produces, before
// and after, whichever route or service made it.
package secretflow

import (
	"fmt"
	"net"
	"net/url"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"

	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
)

// Layer is one source of a variable. Layers that another one hides count
// too: unsetting the one on top uncovers them.
type Layer struct {
	Name string
	// Value is the literal, or what Secret holds under Key ("" when it
	// doesn't exist yet).
	Value       string
	Secret, Key string
	// Mount: every key of Secret becomes a variable (envFrom).
	Mount bool
}

// File is a file mounted from the spec, or from a Secret key.
type File struct {
	Path, Content, Secret, Key string
}

// Workload is the effective runtime of one environment, or of a service over
// all of its environments.
type Workload struct {
	Name   string
	Layers []Layer
	Public []string
	Files  []File
	// Code holds what picks the code, by field; a field left out or empty
	// is the default.
	Code map[string]string
	// Volumes is the mount path of each disk.
	Volumes map[string]string
}

// Change is a Workload before and after, and what is known of the request.
type Change struct {
	Before, After Workload
	// Trusted reports a layer whose value is an address within the project
	// or comes from a database kuso provisioned.
	Trusted func(Layer) bool
	// Supplied reports a Secret key this request wrote with a value of the
	// caller's own.
	Supplied func(secret, key string) bool
	// Stored: the values written are ones kuso kept, not the caller's.
	Stored bool
	// Writes is the Secret being written, "" for a write of a spec.
	Writes string
}

// Violations returns what the change does that only a caller who may read
// the secrets is allowed to, as labels of the fields responsible.
func Violations(c Change) []string {
	seen := map[string]bool{}
	var out []string
	add := func(s string) {
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	had := map[Layer]bool{}
	for _, l := range c.Before.Layers {
		had[l] = true
	}
	var fresh []Layer
	for _, l := range c.After.Layers {
		if !had[l] {
			fresh = append(fresh, l)
		}
	}
	isFresh := func(l Layer) bool { return !had[l] }
	for _, l := range fresh {
		add(c.layer(l, isFresh))
	}
	for _, name := range c.After.Public {
		if slices.Contains(c.Before.Public, name) {
			continue
		}
		for _, l := range c.After.Layers {
			if l.Name == name && publishes(l, c.After.Public) {
				add(projects.ExecFieldPublicEnv)
			}
		}
	}
	if !sameFiles(c.Before.Files, c.After.Files) {
		add(projects.ExecFieldFiles)
	}
	for field, v := range c.After.Code {
		if v != "" && v != c.Before.Code[field] {
			add(field)
		}
	}
	for field, v := range c.Before.Code {
		// Dropping a release hook or a seed command runs nothing.
		if v != "" && c.After.Code[field] == "" && field != projects.ExecFieldRelease && field != fieldPreviewSeed {
			add(field)
		}
	}
	for name, at := range c.After.Volumes {
		if was, ok := c.Before.Volumes[name]; ok && path.Clean(was) != path.Clean(at) {
			add(projects.ExecFieldVolumeMount)
		}
	}
	sort.Strings(out)
	return out
}

func (c Change) layer(l Layer, fresh func(Layer) bool) string {
	field := projects.ExecEnvField(l.Name)
	if projects.IsExecEnvName(l.Name) {
		// A database kuso made publishes no such key.
		if l.Mount && c.Trusted(l) {
			return ""
		}
		return field
	}
	if l.Secret == "" && projects.HasEnvExpansion(l.Value) {
		return field + ` (a $(NAME) reference can read secrets; write $$( for a plain "$(")`
	}
	if projects.HasPublicPlaceholder(l.Value) && !(l.Mount && c.Trusted(l)) {
		return field + " (a placeholder in it publishes the variable it names)"
	}
	if publishes(l, c.After.Public) && !c.supplied(l) {
		return field + " (it would publish the secret it references)"
	}
	if c.redirects(l) {
		return field + " (a stored password or API key would be sent there)"
	}
	if s := c.joins(l, fresh); s != "" {
		return field + " (it would be sent to the address in " + s + ")"
	}
	return ""
}

// redirects reports that l says where a credential kept apart from it goes,
// and that this address isn't the project's own.
func (c Change) redirects(l Layer) bool {
	if l.Value == "" || c.Trusted(l) {
		return false
	}
	if projects.IsCredentialTarget(l.Name) {
		return !(l.Mount && c.Writes == "" && c.selfContained(l))
	}
	if projects.CarriesOwnPassword(l.Name, l.Value) {
		return false
	}
	for _, cred := range c.After.Layers {
		if !projects.CredentialSentTo(l.Name, cred.Name) || c.supplied(cred) || c.ownWith(l, cred) {
			continue
		}
		return true
	}
	return false
}

// ownWith: cred is the credential that came with l, in the same Secret. One
// the Secret being written already held came from someone else.
func (c Change) ownWith(l, cred Layer) bool {
	if l.Secret == "" || l.Secret == c.Writes && l.Secret == cred.Secret {
		return false
	}
	return l.Secret == cred.Secret || l.Mount && cred.Mount && c.covers(l.Secret, cred.Name)
}

// covers: the mounted Secret brings name itself.
func (c Change) covers(secret, name string) bool {
	return slices.ContainsFunc(c.After.Layers, func(o Layer) bool { return o.Mount && o.Secret == secret && o.Name == name })
}

// selfContained: the Secret l is mounted from brings the credential that
// goes with l, and no other one can end up at its address.
func (c Change) selfContained(l Layer) bool {
	own := false
	for _, cred := range c.After.Layers {
		if !projects.CredentialSentTo(l.Name, cred.Name) {
			continue
		}
		if !c.ownWith(l, cred) {
			return false
		}
		own = true
	}
	return own
}

// joins reports that l is a stored credential put next to an address someone
// else's value may be: the reverse order of redirects.
func (c Change) joins(l Layer, fresh func(Layer) bool) string {
	if c.supplied(l) || c.Trusted(l) && l.Mount {
		return ""
	}
	for _, at := range c.After.Layers {
		if fresh(at) || at.Value == "" || c.Trusted(at) || !projects.CredentialSentTo(at.Name, l.Name) ||
			projects.CarriesOwnPassword(at.Name, at.Value) || c.ownWith(at, l) {
			continue
		}
		return at.Name
	}
	return ""
}

// supplied reports a layer whose value the caller gave in this request.
func (c Change) supplied(l Layer) bool {
	if c.Stored {
		return false
	}
	if l.Secret == "" {
		return !slices.Contains(c.Before.Layers, l)
	}
	if l.Secret == c.Writes {
		return !slices.Contains(c.Before.Layers, l)
	}
	return c.Supplied != nil && c.Supplied(l.Secret, l.Key)
}

// publishes: l is a stored credential under a name baked into the browser
// bundle.
func publishes(l Layer, public []string) bool {
	return l.Secret != "" && projects.PublishesCredential(l.Name, l.Secret, l.Key, public)
}

func sameFiles(a, b []File) bool {
	key := func(f File) string { return fmt.Sprintf("%q", []string{f.Path, f.Content, f.Secret, f.Key}) }
	as, bs := make([]string, len(a)), make([]string, len(b))
	for i := range a {
		as[i] = key(a[i])
	}
	for i := range b {
		bs[i] = key(b[i])
	}
	sort.Strings(as)
	sort.Strings(bs)
	return slices.Equal(as, bs)
}

// host is the hostname in a bare host, host:port, list of those, or URL; ""
// when it can't be told.
func host(v string) string {
	v = strings.TrimSpace(v)
	if strings.ContainsAny(v, ", \t\n\\@#?") {
		return ""
	}
	if strings.Contains(v, "://") {
		u, err := url.Parse(v)
		if err != nil {
			return ""
		}
		return strings.ToLower(u.Hostname())
	}
	if strings.Contains(v, "/") {
		return ""
	}
	if h, port, err := net.SplitHostPort(v); err == nil {
		if _, err := strconv.ParseUint(port, 10, 16); err != nil {
			return ""
		}
		v = h
	}
	return strings.ToLower(v)
}

func effectiveRepo(r, proj *kube.KusoRepoRef) (repoURL, branch, dir string) {
	var a, b kube.KusoRepoRef
	if r != nil {
		a = *r
	}
	if proj != nil {
		b = *proj
	}
	if a.URL == "" {
		a.URL = b.URL
	}
	if a.DefaultBranch == "" {
		a.DefaultBranch = b.DefaultBranch
	}
	if a.DefaultBranch == "" {
		a.DefaultBranch = "main"
	}
	dir = strings.Trim(strings.TrimPrefix(strings.TrimSpace(a.Path), "./"), "/")
	if dir == "." {
		dir = ""
	}
	return kube.RepoIdentity(a.URL), a.DefaultBranch, dir
}
