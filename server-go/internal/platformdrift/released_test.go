package platformdrift

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
)

// hashesOf adds the delivered objects of one manifest file to out. Old
// revisions may not parse; they were never installable either.
func hashesOf(text []byte, out map[string]map[string]bool) {
	dec := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(text), 4096)
	for {
		var m map[string]any
		if err := dec.Decode(&m); err != nil {
			return
		}
		o := &object{manifest: manifest{obj: unstructured.Unstructured{Object: m}}}
		if len(m) == 0 || !deliverable(o.manifest) {
			continue
		}
		canon, err := canonical(o.kind(), m)
		if err != nil {
			continue
		}
		if out[o.id()] == nil {
			out[o.id()] = map[string]bool{}
		}
		out[o.id()][releasedHash(canon)] = true
	}
}

func git(args ...string) ([]byte, error) {
	cmd := exec.Command("git", append([]string{"-C", "../../.."}, args...)...)
	return cmd.Output()
}

// TestReleasedManifestsAreKnown checks that the newest release's manifests
// are in released.json. KUSO_UPDATE_RELEASED=1 rebuilds the file from every
// deploy/ revision reachable from HEAD or a tag and from the tree, so a file applied from main
// between two releases counts as unedited too.
func TestReleasedManifestsAreKnown(t *testing.T) {
	if os.Getenv("KUSO_UPDATE_RELEASED") != "" {
		updateReleased(t)
		return
	}
	tags, err := git("tag", "--list", "v*", "--sort=-v:refname", "--merged", "HEAD")
	if err != nil || len(bytes.TrimSpace(tags)) == 0 {
		t.Skip("no git tags here; the release script checks this")
	}
	tag := strings.Fields(string(tags))[0]
	files, err := git("ls-tree", "--name-only", tag, "deploy/")
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]map[string]bool{}
	for _, f := range strings.Fields(string(files)) {
		if strings.HasSuffix(f, ".yaml") {
			raw, err := git("show", tag+":"+f)
			if err != nil {
				t.Fatal(err)
			}
			hashesOf(raw, found)
		}
	}
	if len(found) < 8 {
		t.Fatalf("%s: only %d delivered objects found", tag, len(found))
	}
	for id, hs := range found {
		for h := range hs {
			if !releasedHashes()[id][h] {
				t.Errorf("%s of %s is missing: KUSO_UPDATE_RELEASED=1 go test ./internal/platformdrift -run TestReleasedManifestsAreKnown", id, tag)
			}
		}
	}
}

func updateReleased(t *testing.T) {
	if out, err := git("rev-parse", "--is-shallow-repository"); err != nil || strings.TrimSpace(string(out)) != "false" {
		t.Fatalf("needs the full git history: %s %v", out, err)
	}
	log, err := git("log", "HEAD", "--tags", "-m", "--format=", "--raw", "--no-abbrev", "--no-renames", "--", "deploy/*.yaml")
	if err != nil {
		t.Fatal(err)
	}
	blobs := map[string]bool{}
	for _, l := range strings.Split(string(log), "\n") {
		// :oldmode newmode oldblob newblob status path
		if f := strings.Fields(l); len(f) >= 6 && f[4] != "D" {
			blobs[f[3]] = true
		}
	}
	cmd := exec.Command("git", "-C", "../../..", "cat-file", "--batch")
	cmd.Stdin = strings.NewReader(strings.Join(sorted(blobs), "\n") + "\n")
	raw, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]map[string]bool{}
	for r := bufio.NewReader(bytes.NewReader(raw)); ; {
		head, err := r.ReadString('\n')
		if err == io.EOF {
			break
		}
		f := strings.Fields(head)
		if len(f) != 3 {
			t.Fatalf("git cat-file: %q", head)
		}
		size, err := strconv.Atoi(f[2])
		if err != nil {
			t.Fatal(err)
		}
		body := make([]byte, size+1)
		if _, err := io.ReadFull(r, body); err != nil {
			t.Fatal(err)
		}
		hashesOf(body, found)
	}
	// The tree itself: a release's own manifests, before they are committed.
	now, err := filepath.Glob("../../../deploy/*.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range now {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		hashesOf(raw, found)
	}
	lists := map[string][]string{}
	for id, hs := range found {
		lists[id] = sorted(hs)
		sort.Strings(lists[id])
	}
	out, err := json.MarshalIndent(lists, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("released.json", append(out, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	fmt.Printf("released.json: %d objects from %d file revisions\n", len(lists), len(blobs))
}
