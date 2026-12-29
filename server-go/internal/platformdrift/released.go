package platformdrift

import (
	_ "embed"
	"encoding/json"
	"strings"
	"sync"
)

// released.json lists, per delivered object, the manifests kuso ever
// published, by releasedHash. hack/release.sh rebuilds it from git.
//
//go:embed released.json
var releasedRaw []byte

var releasedHashes = sync.OnceValue(func() map[string]map[string]bool {
	var lists map[string][]string
	if json.Unmarshal(releasedRaw, &lists) != nil {
		return nil // nothing is known, so every first delivery asks
	}
	out := map[string]map[string]bool{}
	for id, hashes := range lists {
		out[id] = map[string]bool{}
		for _, h := range hashes {
			out[id][h] = true
		}
	}
	return out
})

// published reports whether a last-applied manifest is one kuso published,
// give or take what install.sh fills in. Any other is somebody's edited
// copy, and nothing says which of its fields they chose.
func published(id string, applied map[string]any) bool {
	return releasedHashes()[id][releasedHash(applied)]
}

// releasedHash covers what a merge can change. What install.sh sizes and
// pins is left out. A sizing or placement field counts only as being there:
// its value is never taken from this base (merger.tuning), but a removed
// one would be put back.
func releasedHash(canon map[string]any) string {
	parts := map[string]any{}
	for _, path := range mergedParts {
		k := strings.Join(path, ".")
		if v := field(sub(canon, path[:len(path)-1]...), path[len(path)-1]); v != absent {
			parts[k] = normalize("."+k, v)
		}
	}
	raw, _ := json.Marshal(parts)
	return digest(string(raw))
}

func normalize(path string, v any) any {
	if tuningRoot.MatchString(path) && !probe.MatchString(path) {
		return "set"
	}
	switch t := v.(type) {
	case map[string]any:
		out := map[string]any{}
		for k, c := range t {
			p := path + "." + k
			if perCluster.MatchString(p) {
				continue
			}
			out[k] = normalize(p, c)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, c := range t {
			out[i] = normalize(path+"["+listKey(i, c)+"]", c)
		}
		return out
	case string:
		if strings.HasSuffix(path, ".image") {
			return publishedImage(t)
		}
		return diskSized.ReplaceAllString(t, "$1")
	}
	return v
}

// publishedImage drops the tag of an image the updater rolls and the digest
// the install bundle adds to a third-party tag.
func publishedImage(ref string) string {
	name, _, _ := strings.Cut(ref, "@")
	switch repo := imageRepo(name); {
	case rolledImages[repo]:
		return repo
	case strings.HasPrefix(repo, "ghcr.io/sislelabs/"), repo == name:
		return ref
	}
	return name
}
