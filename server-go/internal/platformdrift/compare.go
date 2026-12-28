package platformdrift

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"k8s.io/apimachinery/pkg/api/resource"
)

// fieldDiff is one manifest field whose live value is not the shipped one.
type fieldDiff struct {
	path string
	// edited: the live value is neither the shipped one nor the one last
	// applied, so someone changed it on purpose. False means it still
	// holds an older manifest's value.
	edited bool
}

// diff compares the fields a manifest sets. base is the manifest last
// applied (kubectl's annotation), nil when unknown. Fields only the live
// object has (defaults, an added sidecar or affinity) are not differences.
// Neither is a live edit to a field this release does not change.
func diff(shipped, base, live any) []fieldDiff {
	s, l := flatten(shipped), flatten(live)
	var b map[string]string
	if base != nil {
		b = flatten(base)
	}
	paths := map[string]bool{}
	for p := range s {
		paths[p] = true
	}
	for p := range b {
		paths[p] = true
	}
	var out []fieldDiff
	for p := range paths {
		sv, inS := s[p]
		lv, inL := l[p]
		bv, inB := b[p]
		if inS && !inL && sv == emptyObject && hasPrefix(l, p) {
			continue
		}
		if inS == inL && same(p, sv, lv) {
			continue
		}
		if base == nil {
			if !tunable.MatchString(p) {
				out = append(out, fieldDiff{path: p})
			}
			continue
		}
		if inS && inB && same(p, sv, bv) {
			continue
		}
		out = append(out, fieldDiff{path: p, edited: inL != inB || !same(p, lv, bv)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].path < out[j].path })
	return out
}

// tunable fields are sizing and placement. They are expected to differ per
// cluster, so without a base they say nothing about the manifest's age.
var tunable = regexp.MustCompile(`\.(resources|nodeSelector|affinity|tolerations|topologySpreadConstraints|` +
	`livenessProbe|readinessProbe|startupProbe|replicas|schedule|suspend|successfulJobsHistoryLimit|` +
	`failedJobsHistoryLimit|startingDeadlineSeconds|timeZone)(\.|\[|$)`)

const emptyObject = "{}"

// flatten maps every leaf to its path. Lists of named objects (containers,
// env, volumes) are keyed by name so order doesn't matter.
func flatten(v any) map[string]string {
	out := map[string]string{}
	var walk func(path string, v any)
	walk = func(path string, v any) {
		switch t := v.(type) {
		case map[string]any:
			if len(t) == 0 {
				out[path] = emptyObject
			}
			for k, c := range t {
				walk(path+"."+k, c)
			}
		case []any:
			if len(t) == 0 {
				out[path] = emptyObject
			}
			for i, c := range t {
				walk(fmt.Sprintf("%s[%s]", path, listKey(i, c)), c)
			}
		case nil:
		case string:
			out[path] = t
		default:
			raw, _ := json.Marshal(t)
			out[path] = string(raw)
		}
	}
	walk("", v)
	return out
}

func listKey(i int, item any) string {
	if m, ok := item.(map[string]any); ok {
		for _, k := range []string{"name", "mountPath"} {
			if s, ok := m[k].(string); ok && s != "" {
				return s
			}
		}
	}
	return fmt.Sprint(i)
}

func hasPrefix(m map[string]string, p string) bool {
	for k := range m {
		if strings.HasPrefix(k, p+".") || strings.HasPrefix(k, p+"[") {
			return true
		}
	}
	return false
}

// diskSized are the values install.sh sizes from the node's free disk, so
// they differ per install.
var diskSized = regexp.MustCompile(`(retention\.size=|maxUsedSpace = )"?[0-9.]+[KMGTP]?i?B?"?`)

func same(path, a, b string) bool {
	if a == b {
		return true
	}
	if diskSized.ReplaceAllString(a, "$1") == diskSized.ReplaceAllString(b, "$1") {
		return true
	}
	if strings.HasSuffix(path, ".image") {
		return sameImage(a, b)
	}
	if strings.Contains(path, ".resources.") || strings.HasSuffix(path, ".sizeLimit") {
		qa, errA := resource.ParseQuantity(a)
		qb, errB := resource.ParseQuantity(b)
		return errA == nil && errB == nil && qa.Cmp(qb) == 0
	}
	return false
}

// rolledImages are the ones the updater rolls from release.json, so the
// manifest's version says nothing about them. kuso's other images (backup,
// incident bot and agent) are pinned in the manifests and rolled by nobody.
var rolledImages = map[string]bool{
	"ghcr.io/sislelabs/kuso-server-go": true,
	"ghcr.io/sislelabs/kuso-operator":  true,
}

// sameImage ignores a digest only one side carries: install.sh pins the
// tag the manifest names.
func sameImage(a, b string) bool {
	aRef, aDigest, _ := strings.Cut(a, "@")
	bRef, bDigest, _ := strings.Cut(b, "@")
	if rolledImages[imageRepo(aRef)] {
		return imageRepo(aRef) == imageRepo(bRef)
	}
	return aRef == bRef && (aDigest == bDigest || aDigest == "" || bDigest == "")
}

func imageRepo(ref string) string {
	if i := strings.LastIndexByte(ref, ':'); i > strings.LastIndexByte(ref, '/') {
		return ref[:i]
	}
	return ref
}
