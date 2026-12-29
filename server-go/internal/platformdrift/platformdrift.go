// Package platformdrift compares the platform objects running in the
// cluster with the manifests this release ships (deploy/*.yaml) and updates
// the ones kuso-server may write.
//
// The updater applies CRDs and RBAC/policy and rolls images. The
// Deployments, CronJobs and ConfigMaps in the home namespace are delivered
// by the new kuso-server afterwards (deliver.go), with a three-way merge
// against the manifest delivered last (merge.go): what this cluster changed
// stays, what only the release changed is taken, and what both changed waits
// for an answer. DaemonSets, roles and the operator's namespace are only
// reported.
package platformdrift

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"regexp"
	"sort"
	"strings"
	"sync"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"

	"github.com/sislelabs/kuso/deploy"

	"kuso/server/internal/kube"
)

// State is how a live object relates to its shipped manifest.
type State string

const (
	StateCurrent State = "current"
	// StateOutdated: at least one field still holds an older manifest's value.
	StateOutdated State = "outdated"
	// StateEdited: the only differing fields were changed by hand.
	StateEdited State = "edited"
	// StatePending: kuso-server is about to update it.
	StatePending State = "pending"
	// StateConflict: this cluster and the release changed the same field.
	StateConflict State = "conflict"
	// StateFailed: updating it failed and the old state was put back.
	StateFailed State = "failed"
	// StateWaiting: its restart waits for running builds.
	StateWaiting State = "waiting"
	// StateHeld: it waits for another object.
	StateHeld State = "held"
	// StateUnverified: kuso-server couldn't read the object, or nothing
	// was running to compare with.
	StateUnverified State = "unverified"
)

// Item is one platform object installed on this cluster.
type Item struct {
	File   string   `json:"file"` // under deploy/
	Kind   string   `json:"kind"`
	Name   string   `json:"name"`
	State  State    `json:"state"`
	Fields []string `json:"fields,omitempty"` // what differs

	Detail    string     `json:"detail,omitempty"`
	Conflicts []Conflict `json:"conflicts,omitempty"`
}

const (
	homeNamespace  = "kuso" // as written in deploy/*.yaml
	lastApplied    = "kubectl.kubernetes.io/last-applied-configuration"
	backupCronJob  = "kuso-postgres-backup"
	maxFieldsShown = 8
	// configSha on a pod template restarts it with its ConfigMap.
	configSha = "kuso.sislelabs.com/config-sha"
)

type manifest struct {
	file string
	obj  unstructured.Unstructured
}

var loadShipped = sync.OnceValues(func() ([]manifest, error) {
	names, err := fs.Glob(deploy.FS, "*.yaml")
	if err != nil {
		return nil, err
	}
	var out []manifest
	for _, name := range names {
		raw, err := deploy.FS.ReadFile(name)
		if err != nil {
			return nil, err
		}
		dec := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(raw), 4096)
		for {
			var obj map[string]any
			if err := dec.Decode(&obj); errors.Is(err, io.EOF) {
				break
			} else if err != nil {
				return nil, fmt.Errorf("deploy/%s: %w", name, err)
			}
			if len(obj) > 0 {
				out = append(out, manifest{file: name, obj: unstructured.Unstructured{Object: obj}})
			}
		}
	}
	return out, nil
})

// Check compares every platform object kuso-server can read. Objects that
// aren't installed (optional components) are left out. ns is the home
// namespace.
func Check(ctx context.Context, kc *kube.Client, ns string) ([]Item, error) {
	ms, err := loadShipped()
	if err != nil {
		return nil, err
	}
	units, err := planOf(ctx, kc, ns, ms)
	if err != nil {
		return nil, err
	}
	var out []Item
	for _, u := range units {
		out = append(out, u.items()...)
	}
	for _, m := range ms {
		if deliverable(m) {
			continue
		}
		if it, ok := checkOne(ctx, kc, ns, m); ok {
			out = append(out, it)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].File+"/"+out[i].Kind+"/"+out[i].Name < out[j].File+"/"+out[j].Kind+"/"+out[j].Name
	})
	return out, nil
}

// BackupCronJob is the control-plane backup CronJob's item. False when the
// CronJob isn't installed.
func BackupCronJob(ctx context.Context, kc *kube.Client, ns string) (Item, bool) {
	units, err := plan(ctx, kc, ns)
	if err != nil {
		return Item{Kind: "CronJob", Name: backupCronJob, State: StateUnverified}, true
	}
	for _, u := range units {
		if u.lead().id() == "CronJob/"+backupCronJob {
			items := u.items()
			return items[len(items)-1], true
		}
	}
	return Item{}, false
}

// checkOne compares an object kuso-server can't write.
func checkOne(ctx context.Context, kc *kube.Client, ns string, m manifest) (Item, bool) {
	it := Item{File: m.file, Kind: m.obj.GetKind(), Name: m.obj.GetName()}
	objNS := m.obj.GetNamespace()
	if objNS == homeNamespace {
		objNS = ns
	}
	var live any
	var err error
	compared := "spec"
	switch it.Kind {
	case "Deployment":
		live, err = kc.Clientset.AppsV1().Deployments(objNS).Get(ctx, it.Name, metav1.GetOptions{})
	case "ConfigMap":
		compared = "data"
		live, err = kc.Clientset.CoreV1().ConfigMaps(objNS).Get(ctx, it.Name, metav1.GetOptions{})
	case "ClusterRole":
		var cr *rbacv1.ClusterRole
		if cr, err = kc.Clientset.RbacV1().ClusterRoles().Get(ctx, it.Name, metav1.GetOptions{}); err == nil {
			return withMissingRules(it, m, cr.Rules), true
		}
	case "Role":
		var r *rbacv1.Role
		if r, err = kc.Clientset.RbacV1().Roles(objNS).Get(ctx, it.Name, metav1.GetOptions{}); err == nil {
			return withMissingRules(it, m, r.Rules), true
		}
	case "DaemonSet":
		return checkDaemonSet(ctx, kc, objNS, m, it)
	default:
		return Item{}, false
	}
	if apierrors.IsNotFound(err) {
		return Item{}, false
	}
	if err != nil {
		it.State = StateUnverified
		return it, true
	}
	liveObj, err := toMap(live)
	if err != nil {
		it.State = StateUnverified
		return it, true
	}
	var base any
	if b := baseOf(liveObj); b != nil {
		base = b[compared]
	}
	shipped, live := m.obj.Object[compared], liveObj[compared]
	if it.Kind == "Deployment" {
		shipped, base, live = withoutReplicas(shipped), withoutReplicas(base), withoutReplicas(live)
	}
	return withDiffs(it, diff(shipped, base, live)), true
}

// withoutReplicas drops a Deployment's replica count, which install.sh
// picks per cluster (one on a single node), so a count other than the
// manifest's says nothing about the manifest's age.
func withoutReplicas(spec any) any {
	m, ok := spec.(map[string]any)
	if !ok {
		return spec
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		if k != "replicas" {
			out[k] = v
		}
	}
	return out
}

// checkDaemonSet compares pods, since kuso-server may not read DaemonSets.
// There is no merge base, so placement and limits (install.sh sizes
// buildkitd's memory limit per box) are not compared. Requests are, as an
// edit: an older manifest's requests and an operator's look the same here,
// and either way they hold node capacity the release no longer asks for.
func checkDaemonSet(ctx context.Context, kc *kube.Client, ns string, m manifest, it Item) (Item, bool) {
	sel, _, _ := unstructured.NestedStringMap(m.obj.Object, "spec", "selector", "matchLabels")
	tpl, _, _ := unstructured.NestedMap(m.obj.Object, "spec", "template", "spec")
	pods, err := kc.Clientset.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: labels.SelectorFromSet(sel).String()})
	if err != nil {
		it.State = StateUnverified
		return it, true
	}
	var pod *corev1.Pod
	for i := range pods.Items {
		switch owner := metav1.GetControllerOf(&pods.Items[i]); {
		case owner == nil:
		case owner.Kind != "DaemonSet":
			it.State, it.Fields = StateOutdated, []string{"runs as a " + owner.Kind + " instead of a DaemonSet"}
			return it, true
		default:
			pod = &pods.Items[i]
		}
	}
	if pod == nil {
		return Item{}, false // not installed, or no node takes it
	}
	live, err := toMap(pod)
	if err != nil {
		it.State = StateUnverified
		return it, true
	}
	diffs := append(diff(tpl, nil, live["spec"]), requestDiffs(tpl, live["spec"])...)
	want, _, _ := unstructured.NestedString(m.obj.Object, "spec", "template", "metadata", "annotations", configSha)
	if want != "" && pod.Annotations[configSha] != want {
		diffs = append(diffs, fieldDiff{path: ".metadata.annotations[" + configSha + "]"})
	}
	return withDiffs(it, diffs), true
}

var requestPath = regexp.MustCompile(`^\.(initContainers|containers)\[[^\]]+\]\.resources\.requests\.`)

func requestDiffs(shipped, live any) []fieldDiff {
	l := flatten(live)
	var out []fieldDiff
	for p, sv := range flatten(shipped) {
		if requestPath.MatchString(p) && !same(p, sv, l[p]) {
			out = append(out, fieldDiff{path: p, edited: true})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].path < out[j].path })
	return out
}

func withDiffs(it Item, diffs []fieldDiff) Item {
	it.State = StateCurrent
	for _, d := range diffs {
		if !d.edited {
			it.State = StateOutdated
		} else if it.State == StateCurrent {
			it.State = StateEdited
		}
		it.Fields = append(it.Fields, strings.TrimPrefix(d.path, "."))
	}
	it.Fields = shorten(it.Fields)
	return it
}

// withMissingRules reports permissions the shipped role grants and the live
// one doesn't. Extra live permissions are the operator's business.
func withMissingRules(it Item, m manifest, live []rbacv1.PolicyRule) Item {
	it.State = StateCurrent
	raw, err := json.Marshal(m.obj.Object["rules"])
	var want []rbacv1.PolicyRule
	if err == nil {
		err = json.Unmarshal(raw, &want)
	}
	if err != nil {
		it.State = StateUnverified
		return it
	}
	seen := map[string]bool{}
	for _, r := range want {
		names := r.ResourceNames
		if len(names) == 0 {
			names = []string{""}
		}
		for _, g := range r.APIGroups {
			for _, res := range r.Resources {
				for _, v := range r.Verbs {
					for _, n := range names {
						label := strings.Trim(g+"/"+res+":"+v, "/")
						if !granted(live, g, res, v, n) && !seen[label] {
							seen[label] = true
							it.Fields = append(it.Fields, "missing "+label)
						}
					}
				}
			}
		}
	}
	if len(it.Fields) > 0 {
		it.State = StateOutdated
	}
	it.Fields = shorten(it.Fields)
	return it
}

func granted(rules []rbacv1.PolicyRule, group, resource, verb, name string) bool {
	has := func(list []string, v string) bool {
		for _, x := range list {
			if x == v || x == "*" {
				return true
			}
		}
		return false
	}
	for _, r := range rules {
		if has(r.APIGroups, group) && has(r.Resources, resource) && has(r.Verbs, verb) &&
			(len(r.ResourceNames) == 0 || (name != "" && has(r.ResourceNames, name))) {
			return true
		}
	}
	return false
}

func toMap(v any) (map[string]any, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	return out, json.Unmarshal(raw, &out)
}

// baseOf is the manifest kubectl last applied, nil when there is none.
func baseOf(live map[string]any) map[string]any {
	raw := (&unstructured.Unstructured{Object: live}).GetAnnotations()[lastApplied]
	if raw == "" {
		return nil
	}
	var base map[string]any
	if json.Unmarshal([]byte(raw), &base) != nil {
		return nil
	}
	return base
}
