package platformdrift

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"kuso/server/internal/kube"
	"kuso/server/internal/updater"
	"kuso/server/internal/version"
)

const (
	// shippedManifest holds the manifest a release delivered, untouched by
	// install.sh or a hand edit: the base of the next merge.
	shippedManifest = "kuso.sislelabs.com/shipped-manifest"
	shippedBy       = "kuso.sislelabs.com/shipped-by"
	serverName      = "kuso-server"
)

// disabledEnv turns delivery off.
const disabledEnv = "KUSO_PLATFORM_DELIVERY_DISABLED"

func disabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(disabledEnv))) {
	case "true", "1", "yes":
		return true
	}
	return false
}

// object is one manifest next to its live counterpart.
type object struct {
	manifest
	shipped map[string]any // canonical, disk sizes as on this cluster
	live    map[string]any // nil when not installed
	merged  map[string]any
	hash    string // of the shipped manifest

	conflicts []Conflict
	kept      []string
	fields    []string // what delivering changes
	stamp     bool     // only our annotations are behind
	newer     bool     // a newer release delivered it
	// editedCopy: what was applied last is no manifest kuso published, so it
	// can't tell an edit from an older version.
	editedCopy bool
}

func (o *object) kind() string { return o.obj.GetKind() }
func (o *object) id() string   { return o.kind() + "/" + o.obj.GetName() }
func (o *object) key() string  { return o.kind() + "." + o.obj.GetName() }

// unit is what is delivered, checked and put back together: a workload and
// the ConfigMaps it mounts, or a ConfigMap no delivered workload mounts.
type unit struct {
	objs     []*object // ConfigMaps first
	workload *object   // nil for a lone ConfigMap
	state    State
	detail   string
	// cause is the object a held or conflicting unit is about.
	cause string
}

func (u *unit) lead() *object {
	if u.workload != nil {
		return u.workload
	}
	return u.objs[0]
}

func (u *unit) hash() string {
	var parts []string
	for _, o := range u.objs {
		parts = append(parts, o.hash)
	}
	return digest(strings.Join(parts, ","))
}

func (u *unit) deployment() bool { return u.workload != nil && u.workload.kind() == "Deployment" }

// rank orders delivery: configs nobody restarts for, then the control
// plane, then the rest, then CronJobs, which start no pods.
func (u *unit) rank() int {
	if u.workload == nil {
		return 0
	}
	if u.workload.kind() == "CronJob" {
		return 9
	}
	switch u.workload.obj.GetName() {
	case "kuso-pgbouncer":
		return 1
	case serverName:
		return 2
	case "kuso-activator":
		return 3
	}
	return 4
}

func deliverable(m manifest) bool {
	switch m.obj.GetKind() {
	case "Deployment", "CronJob", "ConfigMap":
		return m.obj.GetNamespace() == homeNamespace
	}
	return false
}

// plan compares every manifest kuso-server delivers with the cluster and
// says what would happen to it. It writes nothing.
func plan(ctx context.Context, kc *kube.Client, ns string) ([]*unit, error) {
	ms, err := loadShipped()
	if err != nil {
		return nil, err
	}
	return planOf(ctx, kc, ns, ms)
}

func planOf(ctx context.Context, kc *kube.Client, ns string, ms []manifest) ([]*unit, error) {
	answers, err := readAnswers(ctx, kc, ns)
	if err != nil {
		return nil, err
	}
	records, err := readJournal(ctx, kc, ns)
	if err != nil {
		return nil, err
	}
	var units []*unit
	for _, u := range group(ms) {
		if err := u.load(ctx, kc, ns, answers); err != nil {
			u.state, u.detail = StateUnverified, err.Error()
			units = append(units, u)
			continue
		}
		if u.lead().live == nil {
			continue // optional, or removed by the operator
		}
		u.settle(ctx, kc, ns, ms, records[u.lead().key()])
		units = append(units, u)
	}
	sort.SliceStable(units, func(i, j int) bool {
		if a, b := units[i].rank(), units[j].rank(); a != b {
			return a < b
		}
		return units[i].lead().id() < units[j].lead().id()
	})
	holdAfterFailure(units)
	return units, nil
}

// holdAfterFailure stops the workloads behind a failed one until somebody
// looked at it. CronJobs start no pods, so they go on.
func holdAfterFailure(units []*unit) {
	failed := ""
	for _, u := range units {
		switch {
		case u.state == StateFailed && failed == "":
			failed = u.lead().id()
		case (u.state == StatePending || u.state == StateWaiting) && failed != "" && u.deployment():
			u.state, u.cause = StateHeld, failed
			u.detail = "waits until " + failed + ", which failed to update, is resolved"
		}
	}
}

func group(ms []manifest) []*unit {
	configs := map[string]*object{}
	var units []*unit
	for _, m := range ms {
		if deliverable(m) && m.obj.GetKind() == "ConfigMap" {
			configs[m.obj.GetName()] = &object{manifest: m}
		}
	}
	used := map[string]bool{}
	for _, m := range ms {
		if !deliverable(m) || m.obj.GetKind() == "ConfigMap" {
			continue
		}
		u := &unit{workload: &object{manifest: m}}
		for _, name := range mountedConfigs(m) {
			if c := configs[name]; c != nil && !used[name] {
				used[name] = true
				u.objs = append(u.objs, c)
			}
		}
		u.objs = append(u.objs, u.workload)
		units = append(units, u)
	}
	for _, m := range ms {
		if c := configs[m.obj.GetName()]; c != nil && c.file == m.file && m.obj.GetKind() == "ConfigMap" && !used[m.obj.GetName()] {
			units = append(units, &unit{objs: []*object{c}})
		}
	}
	return units
}

func podTemplate(m manifest) map[string]any {
	if m.obj.GetKind() == "CronJob" {
		return sub(m.obj.Object, "spec", "jobTemplate", "spec", "template")
	}
	return sub(m.obj.Object, "spec", "template")
}

func mountedConfigs(m manifest) []string {
	vols, _ := sub(podTemplate(m), "spec")["volumes"].([]any)
	var out []string
	for _, v := range vols {
		vm, _ := v.(map[string]any)
		if name, _ := sub(vm, "configMap")["name"].(string); name != "" {
			out = append(out, name)
		}
	}
	return out
}

func (u *unit) load(ctx context.Context, kc *kube.Client, ns string, answers map[string]answer) error {
	for _, o := range u.objs {
		if err := o.load(ctx, kc, ns, answers[o.key()]); err != nil {
			return err
		}
	}
	if u.workload == nil || u.workload.live == nil {
		return nil
	}
	// A ConfigMap the installed workload is going to mount is new.
	for _, o := range u.objs {
		if o.live == nil {
			o.merged, o.fields = o.shipped, []string{"new"}
			annotate(o.merged, o.manifest, ns)
		}
	}
	return nil
}

func (o *object) load(ctx context.Context, kc *kube.Client, ns string, a answer) error {
	raw := o.obj.DeepCopy()
	raw.SetNamespace(ns)
	shipped, err := canonical(o.kind(), raw.Object)
	if err != nil {
		return fmt.Errorf("deploy/%s %s: %w", o.file, o.id(), err)
	}
	o.shipped, o.hash = shipped, manifestHash(raw.Object)
	live, err := getObject(ctx, kc, ns, o.kind(), o.obj.GetName())
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read %s: %w", o.id(), err)
	}
	o.live = live
	notes := annotationsOf(live)
	if updater.CompareVersions(notes[shippedBy], version.Version()) > 0 {
		o.newer, o.merged = true, live
		return nil
	}
	o.shipped = carryDiskSizes(shipped, live)

	base, trust := map[string]any(nil), baseNone
	for _, c := range []struct {
		annotation string
		trust      baseTrust
	}{{shippedManifest, baseShipped}, {lastApplied, baseApplied}} {
		var m map[string]any
		if json.Unmarshal([]byte(notes[c.annotation]), &m) != nil || len(m) == 0 {
			continue
		}
		if m, err = canonical(o.kind(), m); err != nil {
			continue
		}
		if c.trust == baseApplied && !published(o.id(), m) {
			o.editedCopy = true
			continue
		}
		base, trust = m, c.trust
		break
	}
	mg := &merger{trust: trust}
	if a.Release == o.hash {
		mg.take, mg.keep = a.Answer == TakeRelease, a.Answer == KeepMine
	}
	o.merged = mergeObject(mg, base, live, o.shipped)
	o.conflicts, o.kept = mg.conflicts, mg.kept
	o.fields = changedFields(live, o.merged)
	if want := annotationsFor(o.manifest, ns); len(o.conflicts) == 0 {
		o.stamp = notes[shippedManifest] != want[shippedManifest] || notes[shippedBy] != want[shippedBy]
		annotate(o.merged, o.manifest, ns)
	}
	return nil
}

var mergedParts = [][]string{{"metadata", "labels"}, {"metadata", "annotations"}, {"spec"}, {"data"}}

// mergeObject returns live with the parts a manifest can set merged.
func mergeObject(g *merger, base, live, shipped map[string]any) map[string]any {
	out := (&unstructured.Unstructured{Object: live}).DeepCopy().Object
	live = (&unstructured.Unstructured{Object: live}).DeepCopy().Object // out shares what doesn't change
	for _, path := range mergedParts {
		last := path[len(path)-1]
		parent := path[:len(path)-1]
		v := g.merge("."+strings.Join(path, "."), field(sub(base, parent...), last), field(sub(live, parent...), last), field(sub(shipped, parent...), last))
		if v == absent {
			delete(sub(out, parent...), last)
		} else {
			sub(out, parent...)[last] = v
		}
	}
	return out
}

func changedFields(live, merged map[string]any) []string {
	l, m := map[string]string{}, map[string]string{}
	for _, path := range mergedParts {
		prefix := "." + strings.Join(path, ".")
		parent, last := path[:len(path)-1], path[len(path)-1]
		for p, v := range flatten(field(sub(live, parent...), last)) {
			l[prefix+p] = v
		}
		for p, v := range flatten(field(sub(merged, parent...), last)) {
			m[prefix+p] = v
		}
	}
	seen := map[string]bool{}
	for p, v := range m {
		if w, ok := l[p]; !ok || w != v {
			seen[trim(p)] = true
		}
	}
	for p := range l {
		if _, ok := m[p]; !ok {
			seen[trim(p)] = true
		}
	}
	return sorted(seen)
}

func annotationsFor(m manifest, ns string) map[string]string {
	raw := m.obj.DeepCopy()
	raw.SetNamespace(ns)
	j, _ := json.Marshal(raw.Object)
	return map[string]string{shippedManifest: string(j), lastApplied: string(j), shippedBy: version.Version()}
}

func annotate(obj map[string]any, m manifest, ns string) {
	u := &unstructured.Unstructured{Object: obj}
	notes := u.GetAnnotations()
	if notes == nil {
		notes = map[string]string{}
	}
	for k, v := range annotationsFor(m, ns) {
		notes[k] = v
	}
	u.SetAnnotations(notes)
}

func annotationsOf(obj map[string]any) map[string]string {
	return (&unstructured.Unstructured{Object: obj}).GetAnnotations()
}

var rolledTag = regexp.MustCompile(`(ghcr\.io/sislelabs/kuso-(?:server-go|operator))[:@][^"\s]+`)

// manifestHash changes when the release changes the object, not when only
// the image tag the updater rolls moves.
func manifestHash(obj map[string]any) string {
	raw, _ := json.Marshal(obj)
	return digest(rolledTag.ReplaceAllString(string(raw), "$1"))
}

func digest(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:8])
}

// settle decides the unit's state from its objects and its last delivery.
func (u *unit) settle(ctx context.Context, kc *kube.Client, ns string, ms []manifest, rec record) {
	changes, conflict := false, ""
	for _, o := range u.objs {
		if o.newer {
			u.state, u.detail = StateCurrent, "delivered by a newer release"
			for _, x := range u.objs {
				x.stamp, x.kept = false, nil
			}
			return
		}
		if len(o.conflicts) > 0 && conflict == "" {
			conflict = o.id()
		}
		changes = changes || len(o.fields) > 0
	}
	switch {
	case !changes && conflict == "":
		u.state = StateCurrent
	case disabled() && rec.State != recordApplying:
		u.state, u.detail = StateOutdated, disabledEnv+" is set, so kuso doesn't update it"
	case rec.State == recordFailed && rec.Hash == u.hash():
		u.state, u.detail = StateFailed, rec.Reason
	case rec.State == recordSkipped && rec.Hash == u.hash():
		u.state, u.detail = StateEdited, "left on the older version, as answered"
	case rec.State == recordWaiting && rec.Hash == u.hash() && conflict == "":
		u.state, u.detail = StateWaiting, rec.Reason
	case rec.State == recordApplying:
		u.state, u.detail = StatePending, "being updated now"
	case conflict != "":
		u.state, u.cause = StateConflict, conflict
	default:
		u.state = StatePending
		if why := u.byHand(ctx, kc, ns, ms); why != "" {
			u.state, u.detail = StateOutdated, why
		}
	}
}

// byHand says why kuso-server can't deliver this unit, or "".
func (u *unit) byHand(ctx context.Context, kc *kube.Client, ns string, ms []manifest) string {
	for _, m := range ms {
		switch kind := m.obj.GetKind(); {
		// Delivered alone, the daemon would load the new config with its
		// old image and flags at some later restart.
		case u.workload == nil && kind == "DaemonSet" && contains(mountedConfigs(m), u.objs[0].obj.GetName()):
			it, ok := checkOne(ctx, kc, ns, m)
			if ok && it.State != StateCurrent && it.State != StateEdited {
				return "goes with DaemonSet/" + it.Name + ", which kuso can't update"
			}
		// Nothing would notice a CronJob whose new script lacks a permission.
		case u.workload != nil && u.workload.kind() == "CronJob" && (kind == "Role" || kind == "ClusterRole") && m.file == u.workload.file:
			if it, ok := checkOne(ctx, kc, ns, m); ok && it.State == StateOutdated {
				return "needs " + it.Kind + "/" + it.Name + " applied first, which kuso can't update"
			}
		}
	}
	if u.workload != nil && u.workload.id() == "Deployment/"+serverName && u.templateChanges() && !surges(u.workload.merged) {
		return "its update strategy on this cluster stops the running server before the new one is up"
	}
	return ""
}

// breaksBuilds: every build pushes to the registry, so restarting it fails
// the ones that run.
func (u *unit) breaksBuilds() bool {
	return u.workload != nil && u.workload.id() == "Deployment/kuso-registry" && (u.templateChanges() || u.configChanges())
}

func (u *unit) templateChanges() bool {
	for _, f := range u.workload.fields {
		if strings.HasPrefix(f, "spec.template.") {
			return true
		}
	}
	return false
}

func surges(dep map[string]any) bool {
	st := sub(dep, "spec", "strategy")
	if len(st) == 0 {
		return true
	}
	mu, set := sub(st, "rollingUpdate")["maxUnavailable"]
	return st["type"] == "RollingUpdate" && (!set || mu == float64(0) || mu == "0%" || mu == "25%")
}

func (u *unit) items() []Item {
	var out []Item
	for _, o := range u.objs {
		it := Item{File: o.file, Kind: o.kind(), Name: o.obj.GetName(), State: u.state, Detail: u.detail}
		switch u.state {
		case StateUnverified:
			it.Detail = ""
		case StateCurrent:
			// Say what this release wanted and this cluster keeps.
			if len(o.kept) > 0 {
				it.State, it.Fields = StateEdited, o.kept
			}
		case StateConflict:
			if len(o.conflicts) > 0 {
				it.Conflicts = o.conflicts
				if o.editedCopy {
					it.Detail = "it was applied from an edited file, so kuso can't tell which of these values you chose"
				}
				for _, c := range o.conflicts {
					it.Fields = append(it.Fields, c.Field)
				}
			} else if len(o.fields) == 0 {
				it.State = StateCurrent
			} else {
				it.State, it.Fields, it.Detail = StateHeld, o.fields, "waits for "+u.cause
			}
		default:
			it.Fields = o.fields
			for _, c := range o.conflicts {
				it.Fields = append(it.Fields, c.Field)
			}
			if len(it.Fields) == 0 {
				it.State, it.Detail = StateCurrent, ""
			}
		}
		it.Fields = shorten(it.Fields)
		out = append(out, it)
	}
	return out
}

func shorten(fields []string) []string {
	if n := len(fields); n > maxFieldsShown {
		return append(fields[:maxFieldsShown:maxFieldsShown], fmt.Sprintf("%d more", n-maxFieldsShown))
	}
	return fields
}

func getObject(ctx context.Context, kc *kube.Client, ns, kind, name string) (map[string]any, error) {
	var live any
	var err error
	switch kind {
	case "Deployment":
		live, err = kc.Clientset.AppsV1().Deployments(ns).Get(ctx, name, metav1.GetOptions{})
	case "CronJob":
		live, err = kc.Clientset.BatchV1().CronJobs(ns).Get(ctx, name, metav1.GetOptions{})
	case "ConfigMap":
		live, err = kc.Clientset.CoreV1().ConfigMaps(ns).Get(ctx, name, metav1.GetOptions{})
	default:
		return nil, fmt.Errorf("kind %s is not delivered", kind)
	}
	if err != nil {
		return nil, err
	}
	m, err := toMap(live)
	if err != nil {
		return nil, err
	}
	return canonical(kind, m)
}

func sub(m map[string]any, path ...string) map[string]any {
	for _, k := range path {
		m, _ = m[k].(map[string]any)
	}
	return m
}
