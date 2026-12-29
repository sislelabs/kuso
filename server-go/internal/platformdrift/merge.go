package platformdrift

import (
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"sort"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
)

// baseTrust says what the merge base is worth.
type baseTrust int

const (
	// baseNone: nothing recorded what was applied, so a difference may be an
	// edit or an older manifest.
	baseNone baseTrust = iota
	// baseApplied is what kubectl applied last. install.sh sizes a manifest
	// before applying it and an operator may apply an edited copy, so a
	// sizing or placement value in it can be somebody's choice.
	baseApplied
	// baseShipped is a manifest exactly as a release shipped it.
	baseShipped
)

// Conflict is a field both this cluster and the release changed.
type Conflict struct {
	Field   string `json:"field"`
	Yours   string `json:"yours"`
	Release string `json:"release"`
	Was     string `json:"was,omitempty"`
}

// merger is one three-way merge of a manifest into a live object. It starts
// from the live object, so whatever it has no opinion on stays.
type merger struct {
	trust baseTrust
	// take: the release's value wins a conflict. keep: the live one does.
	take, keep bool
	// undo puts a recorded state back: tuning has no special meaning then,
	// and a field changed since stays as it is.
	undo bool

	conflicts []Conflict
	// kept lists fields this release changed whose live value stays.
	kept []string
}

type none struct{}

var absent any = none{}

func field(v any, k string) any {
	m, ok := v.(map[string]any)
	if !ok {
		return absent
	}
	if c, ok := m[k]; ok {
		return c
	}
	return absent
}

func (g *merger) merge(path string, base, live, shipped any) any {
	if base == absent && shipped == absent || unchanged(path, shipped, live) {
		return live
	}
	if !g.undo {
		if perCluster.MatchString(path) {
			return live
		}
		if tuningRoot.MatchString(path) {
			return g.tuning(path, base, live, shipped)
		}
	}
	if !atomic.MatchString(path) {
		lm, lok := live.(map[string]any)
		sm, sok := shipped.(map[string]any)
		if lok && sok {
			return g.maps(path, base, lm, sm)
		}
		if out, ok := g.lists(path, base, live, shipped); ok {
			return out
		}
	}
	switch {
	case g.trust != baseNone && unchanged(path, base, live):
		return shipped
	case g.trust != baseNone && unchanged(path, base, shipped):
		return live
	case g.take:
		return shipped
	case g.keep, g.undo:
		g.kept = append(g.kept, trim(path))
		return live
	}
	g.conflicts = append(g.conflicts, newConflict(path, g.trust, base, live, shipped))
	return live
}

// tuning is sizing, placement, schedules and probes: this cluster's value
// wins and never conflicts.
func (g *merger) tuning(path string, base, live, shipped any) any {
	known := g.trust == baseShipped || g.trust == baseApplied && (live == absent || probe.MatchString(path))
	if known && unchanged(path, base, live) {
		return shipped
	}
	if g.trust == baseNone || !unchanged(path, base, shipped) {
		g.kept = append(g.kept, trim(path))
	}
	return live
}

func (g *merger) maps(path string, base any, live, shipped map[string]any) any {
	out := make(map[string]any, len(live))
	for k, v := range live {
		out[k] = v
	}
	keys := map[string]bool{}
	for k := range shipped {
		keys[k] = true
	}
	if bm, ok := base.(map[string]any); ok {
		for k := range bm {
			keys[k] = true
		}
	}
	for _, k := range sorted(keys) {
		// A schedule somebody chose was chosen in the zone it runs in now.
		// Sorted, so the schedule is merged already.
		if path == ".spec" && k == "timeZone" && !g.undo && !unchanged(".spec.schedule", field(shipped, "schedule"), field(out, "schedule")) {
			continue
		}
		v := g.merge(path+"."+k, field(base, k), field(live, k), field(shipped, k))
		if v == absent {
			delete(out, k)
		} else {
			out[k] = v
		}
	}
	return out
}

// lists merges lists whose items have a name, item by item. False when the
// list can only be taken as a whole.
func (g *merger) lists(path string, base, live, shipped any) (any, bool) {
	key := ""
	if m := listName.FindStringSubmatch(path); m != nil {
		key = mergeKeys[m[1]]
	}
	if key == "" {
		return nil, false
	}
	bl, ok := byKey(base, key)
	if !ok {
		return nil, false
	}
	ll, ok := byKey(live, key)
	if !ok {
		return nil, false
	}
	sl, ok := byKey(shipped, key)
	if !ok {
		return nil, false
	}
	all := append(append(append([]string{}, ll.order...), sl.order...), bl.order...)
	items := map[string]any{}
	for _, name := range all {
		if _, done := items[name]; !done {
			items[name] = g.merge(path+"["+name+"]", bl.get(name), ll.get(name), sl.get(name))
		}
	}
	order := append([]string{}, ll.order...)
	for i, name := range sl.order {
		if contains(order, name) {
			continue
		}
		at := 0
		if i > 0 {
			at = indexOf(order, sl.order[i-1]) + 1
		}
		order = append(order[:at:at], append([]string{name}, order[at:]...)...)
	}
	out := []any{}
	for _, name := range order {
		if items[name] != absent {
			out = append(out, items[name])
		}
	}
	if len(out) == 0 {
		return absent, true
	}
	return out, true
}

var (
	// perCluster is what turns a component on or off: install.sh, the server
	// or the operator picked it for this cluster, so a release never does.
	perCluster = regexp.MustCompile(`^\.spec\.(replicas|suspend)$`)
	tuningRoot = regexp.MustCompile(`\.(resources|nodeSelector|affinity|tolerations|topologySpreadConstraints|sizeLimit|` +
		`livenessProbe|readinessProbe|startupProbe)$|^\.spec\.(schedule|successfulJobsHistoryLimit|` +
		`failedJobsHistoryLimit|startingDeadlineSeconds|timeZone)$|` +
		// Follows the memory limit: above it the kernel kills the pod.
		`\.env\[GOMEMLIMIT\]$`)
	probe = regexp.MustCompile(`Probe$`)
	// atomic: half of one strategy and half of another is refused.
	atomic   = regexp.MustCompile(`^\.spec\.strategy$`)
	listName = regexp.MustCompile(`\.([A-Za-z]+)$`)
)

var mergeKeys = map[string]string{
	"containers": "name", "initContainers": "name", "volumes": "name", "env": "name",
	"imagePullSecrets": "name", "volumeMounts": "mountPath",
}

type keyed struct {
	order []string
	items map[string]any
}

func (k keyed) get(name string) any {
	if v, ok := k.items[name]; ok {
		return v
	}
	return absent
}

func byKey(v any, key string) (keyed, bool) {
	out := keyed{items: map[string]any{}}
	if v == absent {
		return out, true
	}
	list, ok := v.([]any)
	if !ok {
		return out, false
	}
	for _, e := range list {
		name, _ := field(e, key).(string)
		if _, dup := out.items[name]; dup || name == "" {
			return out, false
		}
		out.order = append(out.order, name)
		out.items[name] = e
	}
	return out, true
}

// apiDefaults are the values the API server fills in for fields a manifest
// leaves out. A field it doesn't know reads as an edit, which at worst asks.
var apiDefaults = map[string][]string{
	"revisionHistoryLimit":          {"10"},
	"progressDeadlineSeconds":       {"600"},
	"strategy":                      {`{"rollingUpdate":{"maxSurge":"25%","maxUnavailable":"25%"},"type":"RollingUpdate"}`},
	"restartPolicy":                 {`"Always"`},
	"terminationGracePeriodSeconds": {"30"},
	"dnsPolicy":                     {`"ClusterFirst"`},
	"securityContext":               {"{}"},
	"schedulerName":                 {`"default-scheduler"`},
	"terminationMessagePath":        {`"/dev/termination-log"`},
	"terminationMessagePolicy":      {`"File"`},
	"imagePullPolicy":               {`"IfNotPresent"`},
	"protocol":                      {`"TCP"`},
	"scheme":                        {`"HTTP"`},
	"periodSeconds":                 {"10"},
	"timeoutSeconds":                {"1"},
	"successThreshold":              {"1"},
	"failureThreshold":              {"3"},
	"defaultMode":                   {"420"},
	"apiVersion":                    {`"v1"`},
	"type":                          {`""`},
	"divisor":                       {`"0"`},
	"expirationSeconds":             {"3600"},
	"concurrencyPolicy":             {`"Allow"`},
	"suspend":                       {"false"},
	"successfulJobsHistoryLimit":    {"3"},
	"failedJobsHistoryLimit":        {"1"},
}

func isDefault(path string, v any) bool {
	m := listName.FindStringSubmatch(path)
	if m == nil {
		return false
	}
	if m[1] == "serviceAccount" {
		return true // the old name of serviceAccountName, always filled in
	}
	raw, err := json.Marshal(v)
	return err == nil && contains(apiDefaults[m[1]], string(raw))
}

// unchanged reports whether live is what the API server makes of was.
func unchanged(path string, was, live any) bool {
	if was == absent || live == absent {
		return was == live || was == absent && isDefault(path, live)
	}
	wm, wok := was.(map[string]any)
	lm, lok := live.(map[string]any)
	if wok && lok {
		for k := range wm {
			if _, ok := lm[k]; !ok {
				return false
			}
		}
		for k, lv := range lm {
			if !unchanged(path+"."+k, field(was, k), lv) {
				return false
			}
		}
		return true
	}
	wl, wok := was.([]any)
	ll, lok := live.([]any)
	if wok && lok {
		if len(wl) != len(ll) {
			return false
		}
		for i := range wl {
			if !unchanged(path+"[]", wl[i], ll[i]) {
				return false
			}
		}
		return true
	}
	ws, wok := was.(string)
	ls, lok := live.(string)
	if wok && lok {
		return same(path, ws, ls)
	}
	return reflect.DeepEqual(was, live)
}

// canonical is an object as the API client reads it, so that a manifest and
// a live object spell quantities and empty fields the same way.
func canonical(kind string, obj map[string]any) (map[string]any, error) {
	var typed any
	switch kind {
	case "Deployment":
		typed = &appsv1.Deployment{}
	case "CronJob":
		typed = &batchv1.CronJob{}
	case "ConfigMap":
		typed = &corev1.ConfigMap{}
	default:
		return nil, fmt.Errorf("kind %s is not delivered", kind)
	}
	raw, err := json.Marshal(obj)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, typed); err != nil {
		return nil, err
	}
	out, err := toMap(typed)
	if err != nil {
		return nil, err
	}
	dropUnset(out)
	return out, nil
}

// dropUnset removes nulls and the structs the typed client writes as {} when
// a manifest leaves them out.
func dropUnset(v any) {
	switch t := v.(type) {
	case map[string]any:
		for k, c := range t {
			m, isMap := c.(map[string]any)
			if c == nil || isMap && len(m) == 0 && (k == "strategy" || k == "resources") {
				delete(t, k)
			} else {
				dropUnset(c)
			}
		}
	case []any:
		for _, c := range t {
			dropUnset(c)
		}
	}
}

// carryDiskSizes writes the live object's disk sizes into the shipped one:
// they sit inside arguments and config text, where the merge can't see them.
func carryDiskSizes(shipped, live map[string]any) map[string]any {
	sizes := map[string]string{}
	var collect func(v any)
	collect = func(v any) {
		switch t := v.(type) {
		case map[string]any:
			for _, c := range t {
				collect(c)
			}
		case []any:
			for _, c := range t {
				collect(c)
			}
		case string:
			for _, m := range diskSized.FindAllStringSubmatch(t, -1) {
				sizes[m[1]] = m[0]
			}
		}
	}
	// Not the annotations: they hold whole manifests as JSON.
	collect(live["spec"])
	collect(live["data"])
	var carry func(v any) any
	carry = func(v any) any {
		switch t := v.(type) {
		case map[string]any:
			for k, c := range t {
				t[k] = carry(c)
			}
		case []any:
			for i, c := range t {
				t[i] = carry(c)
			}
		case string:
			return diskSized.ReplaceAllStringFunc(t, func(m string) string {
				if have, ok := sizes[diskSized.FindStringSubmatch(m)[1]]; ok {
					return have
				}
				return m
			})
		}
		return v
	}
	carry(shipped)
	return shipped
}

func newConflict(path string, trust baseTrust, base, live, shipped any) Conflict {
	c := Conflict{Field: trim(path)}
	hide := secretish.MatchString(path)
	show := func(v, other any) string {
		if hide && v != absent {
			return "(hidden)"
		}
		return brief(v, other)
	}
	ref := base
	if trust == baseNone {
		ref = shipped
	} else {
		c.Was = show(base, shipped)
	}
	c.Yours = show(live, ref)
	if trust == baseNone {
		ref = live
	}
	c.Release = show(shipped, ref)
	return c
}

var secretish = regexp.MustCompile(`(?i)\.env\[[^\]]*(secret|token|password|passwd|key|dsn|credential|url)[^\]]*\]`)

const maxShown = 120

// brief is a value for one line of output. Of a longer text only the lines
// other doesn't have are shown.
func brief(v, other any) string {
	var s string
	switch t := v.(type) {
	case none:
		return "(not set)"
	case string:
		s = t
		if strings.Contains(t, "\n") {
			o, _ := other.(string)
			has := map[string]bool{}
			for _, l := range strings.Split(o, "\n") {
				has[strings.TrimSpace(l)] = true
			}
			var lines []string
			for _, l := range strings.Split(t, "\n") {
				if l = strings.TrimSpace(l); l != "" && !has[l] {
					lines = append(lines, l)
				}
			}
			s = strings.Join(lines, " | ")
			if s == "" {
				s = "(lines removed)"
			}
		}
	default:
		raw, _ := json.Marshal(v)
		s = string(raw)
	}
	if r := []rune(s); len(r) > maxShown {
		s = string(r[:maxShown]) + "…"
	}
	return s
}

func trim(path string) string { return strings.TrimPrefix(path, ".") }

func sorted(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func indexOf(list []string, s string) int {
	for i, x := range list {
		if x == s {
			return i
		}
	}
	return -1
}

func contains(list []string, s string) bool { return indexOf(list, s) >= 0 }
