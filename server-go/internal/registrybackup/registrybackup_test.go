package registrybackup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

type memBucket struct {
	objs map[string][]byte
	at   map[string]time.Time
	now  time.Time
	puts []string
}

func newBucket(now time.Time) *memBucket {
	return &memBucket{objs: map[string][]byte{}, at: map[string]time.Time{}, now: now}
}

func (b *memBucket) List(_ context.Context, prefix string) (map[string]Object, error) {
	out := map[string]Object{}
	for k, v := range b.objs {
		if strings.HasPrefix(k, prefix) {
			out[k] = Object{Size: int64(len(v)), Modified: b.at[k]}
		}
	}
	return out, nil
}
func (b *memBucket) Children(_ context.Context, prefix, skip string) ([]string, error) {
	seen := map[string]bool{}
	for k := range b.objs {
		if rest, ok := strings.CutPrefix(k, prefix); ok && !strings.HasPrefix(k, skip) {
			dir, _, _ := strings.Cut(rest, "/")
			seen[dir] = true
		}
	}
	return slices.Sorted(maps.Keys(seen)), nil
}
func (b *memBucket) Put(_ context.Context, key string, r io.Reader) error {
	body, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	b.objs[key], b.at[key] = body, b.now
	b.puts = append(b.puts, key)
	return nil
}
func (b *memBucket) Get(_ context.Context, key string) (io.ReadCloser, error) {
	if _, ok := b.objs[key]; !ok {
		return nil, fmt.Errorf("%s is not in the backup bucket", key)
	}
	return io.NopCloser(bytes.NewReader(b.objs[key])), nil
}
func (b *memBucket) Delete(_ context.Context, keys []string) error {
	for _, k := range keys {
		delete(b.objs, k)
	}
	return nil
}

func digestOf(b []byte) string {
	s := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(s[:])
}

// testRegistry is a v2 registry that, like the real one, refuses a manifest
// whose parts it doesn't have.
type testRegistry struct {
	blobs     map[string][]byte // repo@digest
	manifests map[string][]byte // repo@digest
	types     map[string]string
	tags      map[string]string // repo:tag -> digest
	uploaded  int
}

func startRegistry(t *testing.T) (*testRegistry, *HTTPRegistry) {
	r := &testRegistry{blobs: map[string][]byte{}, manifests: map[string][]byte{}, types: map[string]string{}, tags: map[string]string{}}
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	return r, &HTTPRegistry{Base: srv.URL, HTTP: srv.Client()}
}

func (r *testRegistry) ServeHTTP(w http.ResponseWriter, q *http.Request) {
	path := strings.TrimPrefix(q.URL.Path, "/v2/")
	if repo, ref, ok := strings.Cut(path, "/manifests/"); ok {
		if q.Method == http.MethodPut {
			body, _ := io.ReadAll(q.Body)
			var refs manifestRefs
			_ = json.Unmarshal(body, &refs)
			for _, m := range refs.Manifests {
				if r.manifests[repo+"@"+m.Digest] == nil {
					http.Error(w, "MANIFEST_UNKNOWN", http.StatusBadRequest)
					return
				}
			}
			for _, l := range refs.Layers {
				if r.blobs[repo+"@"+l.Digest] == nil {
					http.Error(w, "BLOB_UNKNOWN", http.StatusBadRequest)
					return
				}
			}
			d := digestOf(body)
			r.manifests[repo+"@"+d], r.types[d] = body, q.Header.Get("Content-Type")
			if !strings.HasPrefix(ref, "sha256:") {
				r.tags[repo+":"+ref] = d
			}
			w.WriteHeader(http.StatusCreated)
			return
		}
		if d := r.tags[repo+":"+ref]; d != "" {
			ref = d
		}
		body := r.manifests[repo+"@"+ref]
		if body == nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", r.types[ref])
		_, _ = w.Write(body)
		return
	}
	repo, rest, _ := strings.Cut(path, "/blobs/")
	switch {
	case q.Method == http.MethodPost:
		if from := q.URL.Query().Get("from"); from != "" {
			d := q.URL.Query().Get("mount")
			if b := r.blobs[from+"@"+d]; b != nil {
				r.blobs[repo+"@"+d] = b
				w.WriteHeader(http.StatusCreated)
				return
			}
		}
		w.Header().Set("Location", "/v2/"+repo+"/blobs/uploads/1?_state=x")
		w.WriteHeader(http.StatusAccepted)
	case q.Method == http.MethodPut:
		body, _ := io.ReadAll(q.Body)
		d := q.URL.Query().Get("digest")
		if digestOf(body) != d || int64(len(body)) != q.ContentLength {
			http.Error(w, "DIGEST_INVALID", http.StatusBadRequest)
			return
		}
		r.blobs[repo+"@"+d] = body
		r.uploaded++
		w.WriteHeader(http.StatusCreated)
	default:
		b := r.blobs[repo+"@"+rest]
		if b == nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Length", fmt.Sprint(len(b)))
		if q.Method == http.MethodGet {
			_, _ = w.Write(b)
		}
	}
}

// push stores an image of the given layers and returns its digest.
func (r *testRegistry) push(repo, tag string, layers ...string) string {
	type ref struct {
		Digest string `json:"digest"`
	}
	m := struct {
		Config ref   `json:"config"`
		Layers []ref `json:"layers"`
	}{}
	put := func(content string) ref {
		d := digestOf([]byte(content))
		r.blobs[repo+"@"+d] = []byte(content)
		return ref{d}
	}
	m.Config = put("config of " + strings.Join(layers, "+"))
	for _, l := range layers {
		m.Layers = append(m.Layers, put(l))
	}
	return r.manifest(repo, tag, "application/vnd.oci.image.manifest.v1+json", m)
}

func (r *testRegistry) manifest(repo, tag, mediaType string, m any) string {
	body, _ := json.Marshal(m)
	d := digestOf(body)
	r.manifests[repo+"@"+d], r.types[d] = body, mediaType
	if tag != "" {
		r.tags[repo+":"+tag] = d
	}
	return d
}

func (r *testRegistry) index(repo, tag string, children ...string) string {
	type ref struct {
		Digest string `json:"digest"`
	}
	m := struct {
		Manifests []ref `json:"manifests"`
	}{}
	for _, c := range children {
		m.Manifests = append(m.Manifests, ref{c})
	}
	return r.manifest(repo, tag, "application/vnd.oci.image.index.v1+json", m)
}

var t0 = time.Date(2026, 12, 1, 2, 30, 0, 0, time.UTC)

func mustBackup(t *testing.T, v *Vault, reg Registry, now time.Time, images ...Image) Progress {
	t.Helper()
	v.Bucket.(*memBucket).now = now
	_, p, err := v.Backup(context.Background(), reg, images, now, nil)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestBackup_UploadsEachBlobOnce(t *testing.T) {
	t.Parallel()
	r, reg := startRegistry(t)
	b := newBucket(t0)
	v := NewVault(b, "k")
	r.push("shop/web", "v1", "base", "web1")
	r.push("shop/api", "v1", "base", "api1")
	images := []Image{{Repo: "shop/web", Tag: "v1"}, {Repo: "shop/api", Tag: "v1"}}

	// Two manifests, two configs, three layers: "base" is shared.
	if p := mustBackup(t, v, reg, t0, images...); p.Images != 2 || p.Uploaded != 7 {
		t.Fatalf("first run: %+v", p)
	}
	r.push("shop/web", "v2", "base", "web2")
	images[0].Tag = "v2"
	// Weeks later: past the window in which an upload is taken on trust.
	if p := mustBackup(t, v, reg, t0.AddDate(0, 0, 20), images...); p.Uploaded != 3 || p.Reused != 4 {
		t.Fatalf("second run uploaded %d and reused %d, want 3 new and 4 known blobs", p.Uploaded, p.Reused)
	}
	seen := map[string]int{}
	for _, k := range b.puts {
		if seen[k]++; seen[k] > 1 {
			t.Errorf("%s was uploaded twice", k)
		}
	}
	for k, body := range b.objs {
		if bytes.Contains(body, []byte("base")) || bytes.Contains(body, []byte("shop/web")) {
			t.Errorf("%s is readable without the key", k)
		}
	}
}

// A blob a cut-off run left is only counted on while retention can't be
// about to delete it.
func TestBackup_ResumesACutOffRun(t *testing.T) {
	t.Parallel()
	for age, want := range map[time.Duration]int{time.Hour: 0, 72 * time.Hour: 1} {
		r, reg := startRegistry(t)
		b := newBucket(t0)
		v := NewVault(b, "k")
		r.push("shop/web", "v1", "base")
		if err := v.put(context.Background(), v.blobKey(digestOf([]byte("base"))), strings.NewReader("base")); err != nil {
			t.Fatal(err)
		}
		b.puts = nil
		mustBackup(t, v, reg, t0.Add(age), Image{Repo: "shop/web", Tag: "v1"})
		n := 0
		for _, k := range b.puts {
			if k == v.blobKey(digestOf([]byte("base"))) {
				n++
			}
		}
		if n != want {
			t.Errorf("%s after the cut: the layer was uploaded %d more times, want %d", age, n, want)
		}
	}
}

func TestPrune_NeverTakesABlobAKeptSnapshotNeeds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, reg := startRegistry(t)
	b := newBucket(t0)
	v := NewVault(b, "k")
	for i := range 5 {
		tag := fmt.Sprintf("v%d", i)
		r.push("shop/web", tag, "base", "web"+tag)
		mustBackup(t, v, reg, t0.AddDate(0, 0, i), Image{Repo: "shop/web", Tag: tag})
	}
	now := t0.AddDate(0, 0, 30)

	names, _ := v.Names(ctx)
	broken := v.snapshotKey(names[1])
	good := b.objs[broken]
	b.objs[broken] = []byte("Salted__garbage!")
	before := len(b.objs)
	if _, _, err := v.Prune(ctx, now, now); err == nil || len(b.objs) != before {
		t.Fatalf("with an unreadable snapshot %d objects went: %v", before-len(b.objs), err)
	}
	b.objs[broken] = good

	snaps, blobs, err := v.Prune(ctx, now, now)
	if err != nil || snaps != 2 || blobs != 6 {
		t.Fatalf("pruned %d snapshots and %d blobs (%v), want 2 and their own 6", snaps, blobs, err)
	}
	names, _ = v.Names(ctx)
	if len(names) != keepSnapshots {
		t.Fatalf("left %v", names)
	}
	for _, n := range names {
		s, err := v.Load(ctx, n)
		if err != nil {
			t.Fatal(err)
		}
		for d := range s.Blobs {
			if b.objs[v.blobKey(d)] == nil {
				t.Errorf("snapshot %s lost %s", n, d)
			}
		}
	}
}

func TestLeftBehind_NamesTreesOfOtherKeys(t *testing.T) {
	t.Parallel()
	b := newBucket(t0)
	v := NewVault(b, "k")
	b.objs[v.snapshotKey("20261229T030000Z")] = []byte("x")
	if got := v.leftBehind(t.Context()); got != "" {
		t.Errorf("only its own tree, got %q", got)
	}
	b.objs[Root+"0123456789abcdef/blobs/sha256/aa"] = []byte("x")
	if got := v.leftBehind(t.Context()); !strings.Contains(got, Root+"0123456789abcdef in") || strings.Contains(got, v.prefix) {
		t.Errorf("got %q", got)
	}
}

func TestRestore_IntoAnEmptyRegistry(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, reg := startRegistry(t)
	v := NewVault(newBucket(t0), "k")
	r.push("shop/web", "v1", "base", "web1")
	r.push("shop/api", "v1", "base", "api1")
	r.index("blog/app", "v1", r.push("blog/app", "", "base", "amd"), r.push("blog/app", "", "base", "arm"))
	images := []Image{{Repo: "shop/web", Tag: "v1"}, {Repo: "shop/api", Tag: "v1"}, {Repo: "blog/app", Tag: "v1"}}
	mustBackup(t, v, reg, t0, images...)

	empty, into := startRegistry(t)
	plan, snap, err := v.Plan(ctx, into, "", "")
	if err != nil || len(plan.Push) != 3 {
		t.Fatalf("plan %+v %v", plan, err)
	}
	p, err := v.Restore(ctx, into, snap, plan.Push, nil)
	if err != nil || p.Images != 3 {
		t.Fatalf("restore %+v %v", p, err)
	}
	if !maps.Equal(empty.tags, r.tags) || len(empty.manifests) != len(r.manifests) {
		t.Errorf("tags %v, want %v; %d manifests, want %d", empty.tags, r.tags, len(empty.manifests), len(r.manifests))
	}
	if empty.uploaded != 9 { // base once, then mounted; 4 configs and 4 own layers
		t.Errorf("%d uploads, want 9", empty.uploaded)
	}

	// One layer gone, and web's tag moved to a newer build meanwhile.
	delete(empty.blobs, "shop/api@"+digestOf([]byte("api1")))
	newer := empty.push("shop/web", "v1", "base", "web2")
	delete(empty.manifests, "shop/web@"+r.tags["shop/web:v1"])
	plan, snap, err = v.Plan(ctx, into, snap.Name, "shop")
	if err != nil || len(plan.Push) != 2 {
		t.Fatalf("a missing layer must count: %+v %v", plan, err)
	}
	if _, err := v.Restore(ctx, into, snap, plan.Push, nil); err != nil {
		t.Fatal(err)
	}
	if empty.tags["shop/web:v1"] != newer {
		t.Error("the restore took the tag back from the newer build")
	}
	if want := "shop/web:restored-" + strings.TrimPrefix(r.tags["shop/web:v1"], "sha256:")[:12]; empty.tags[want] != r.tags["shop/web:v1"] {
		t.Errorf("the old build has no tag, so the registry would collect it: %v", empty.tags)
	}
}

func TestRestore_RefusesDamagedContent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, reg := startRegistry(t)
	b := newBucket(t0)
	v := NewVault(b, "k")
	r.push("shop/web", "v1", "web1")
	r.push("shop/api", "v1", "api1")
	mustBackup(t, v, reg, t0, Image{Repo: "shop/web", Tag: "v1"}, Image{Repo: "shop/api", Tag: "v1"})
	if err := v.put(ctx, v.blobKey(digestOf([]byte("web1"))), strings.NewReader("evil")); err != nil {
		t.Fatal(err)
	}
	empty, into := startRegistry(t)
	plan, snap, err := v.Plan(ctx, into, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.Restore(ctx, into, snap, plan.Push, nil); err == nil || !strings.Contains(err.Error(), "shop/web:v1") {
		t.Errorf("err = %v, want the damaged image named", err)
	}
	if got := slices.Sorted(maps.Keys(empty.tags)); !slices.Equal(got, []string{"shop/api:v1"}) {
		t.Errorf("restored %v, want the undamaged image alone", got)
	}
}

// One damaged image, or a name someone typed that isn't one, keeps neither
// the others out nor the failure quiet. What an earlier backup has of it
// stays in the newest.
func TestBackup_OneBadImageDoesNotStopTheOthers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, reg := startRegistry(t)
	b := newBucket(t0)
	v := NewVault(b, "k")
	r.push("shop/web", "v1", "web1")
	r.push("shop/api", "v1", "api1")
	images := []Image{{Repo: "shop/web", Tag: "v1"}, {Repo: "shop/../../secret", Tag: "v1"}, {Repo: "shop/api", Tag: "v1"}}
	r.blobs["shop/web@"+digestOf([]byte("web1"))] = []byte("rot!")
	snap, p, err := v.Backup(ctx, reg, images, t0, nil)
	if err != nil || p.Images != 1 || len(snap.Images) != 1 || len(snap.Failed) != 2 {
		t.Fatalf("%+v %+v %v", snap, p, err)
	}
	if strings.Contains(fmt.Sprint(slices.Collect(maps.Keys(b.objs))), strings.TrimPrefix(digestOf([]byte("web1")), "sha256:")) {
		t.Error("the damaged layer was stored as the good one")
	}

	r.blobs["shop/web@"+digestOf([]byte("web1"))] = []byte("web1")
	mustBackup(t, v, reg, t0.Add(time.Hour), images[0], images[2])
	delete(r.blobs, "shop/web@"+digestOf([]byte("web1")))
	snap, _, err = v.Backup(ctx, reg, images, t0.Add(2*time.Hour), nil)
	if err != nil || len(snap.Images) != 2 || len(snap.Failed) != 2 {
		t.Fatalf("%+v %v", snap, err)
	}

	// A registry that is down is a failed run, not a backup of nothing.
	down := &HTTPRegistry{Base: "http://127.0.0.1:1", HTTP: http.DefaultClient}
	if _, _, err := v.Backup(ctx, down, images, t0.Add(3*time.Hour), nil); err == nil {
		t.Error("a run against a dead registry wrote a snapshot")
	}
}

func TestLoad_RefusesAnAlteredSnapshot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, reg := startRegistry(t)
	b := newBucket(t0)
	v := NewVault(b, "k")
	for i, l := range []string{"old", "new"} {
		r.push("shop/web", "v1", l)
		mustBackup(t, v, reg, t0.AddDate(0, 0, i), Image{Repo: "shop/web", Tag: "v1"})
	}
	names, err := v.Names(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Even someone with the encryption key can't pass one off as another.
	raw, err := v.read(ctx, v.snapshotKey(names[1]))
	if err != nil {
		t.Fatal(err)
	}
	forged := bytes.ReplaceAll(raw, []byte(names[1]), []byte(names[0]))
	if err := v.put(ctx, v.snapshotKey(names[0]), bytes.NewReader(forged)); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Load(ctx, ""); err == nil || !strings.Contains(err.Error(), "changed after kuso wrote it") {
		t.Errorf("err = %v", err)
	}
}

func TestStateNextAndJudge(t *testing.T) {
	t.Parallel()
	day := func(h int) time.Time { return time.Date(2026, 12, 2, h, 0, 0, 0, time.UTC) }
	ok := &Run{State: RunSucceeded, StartedAt: t0, FinishedAt: t0}
	for _, c := range []struct {
		name    string
		s       State
		now     time.Time
		kind    string
		healthy bool
	}{
		{"off", State{}, day(5), "", true},
		{"just enabled", State{Enabled: true, EnabledAt: day(1)}, day(2), "", true},
		{"due", State{Enabled: true, EnabledAt: t0, LastSuccess: t0, Backup: ok}, day(3), KindBackup, true},
		{"overdue", State{Enabled: true, EnabledAt: t0, LastSuccess: t0, Backup: ok}, day(9), KindBackup, false},
		{"failed, retried within the hour", State{Enabled: true, EnabledAt: t0, FailingSince: day(3), Backup: &Run{State: RunFailed, StartedAt: day(3), FinishedAt: day(3)}}, day(3).Add(time.Minute), "", false},
		{"failed an hour ago", State{Enabled: true, EnabledAt: t0, FailingSince: day(3), Backup: &Run{State: RunFailed, StartedAt: day(3), FinishedAt: day(3)}}, day(4), KindBackup, false},
		{"retrying is still failing", State{Enabled: true, EnabledAt: t0, FailingSince: day(3), Backup: &Run{State: RunRunning, StartedAt: day(4), UpdatedAt: day(4)}}, day(4), "", false},
		{"its server went away", State{Enabled: true, EnabledAt: t0, LastSuccess: t0, Backup: &Run{State: RunRunning, StartedAt: day(3), UpdatedAt: day(3)}}, day(4), KindBackup, true},
		{"asked for", State{Request: &Request{Kind: KindRestore}}, day(4), KindRestore, true},
	} {
		c.s.Schedule = DefaultSchedule
		got := ""
		if r := c.s.next(c.now); r != nil {
			got = r.Kind
		}
		if h := c.s.Judge(c.now); got != c.kind || h.Healthy != c.healthy {
			t.Errorf("%s: next %q healthy %v (%s), want %q %v", c.name, got, h.Healthy, h.Detail, c.kind, c.healthy)
		}
	}
}

// After the registry lost its volume the nightly run still goes. The newest
// backup is what a restore uses, so it has to stay complete.
func TestBackup_CarriesOverWhatTheRegistryLost(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, reg := startRegistry(t)
	v := NewVault(newBucket(t0), "k")
	want := r.push("shop/web", "v1", "base", "web1")
	images := []Image{{Repo: "shop/web", Tag: "v1"}, {Repo: "shop/api", Tag: "v1"}}
	mustBackup(t, v, reg, t0, images[0])

	empty, lost := startRegistry(t)
	empty.push("shop/api", "v1", "base", "api1")
	snap, _, err := v.Backup(ctx, lost, append(images, Image{Repo: "shop/gone", Tag: "v1"}), t0.AddDate(0, 0, 1), nil)
	if err != nil || !slices.Equal(snap.Carried, []string{"shop/web:v1"}) || !slices.Equal(snap.Missing, []string{"shop/gone:v1"}) {
		t.Fatalf("%+v %v", snap, err)
	}
	plan, snap, err := v.Plan(ctx, lost, "", "")
	if err != nil || len(plan.Push) != 1 {
		t.Fatalf("plan %+v %v", plan, err)
	}
	if _, err := v.Restore(ctx, lost, snap, plan.Push, nil); err != nil || empty.tags["shop/web:v1"] != want {
		t.Errorf("tags %v, err %v", empty.tags, err)
	}
}

// One image lists another's manifest among its layers.
func TestBackup_ManifestListedAsALayer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, reg := startRegistry(t)
	v := NewVault(newBucket(t0), "k")
	api := r.push("shop/api", "v1", "api1")
	r.push("evil/app", "v1", string(r.manifests["shop/api@"+api]))
	mustBackup(t, v, reg, t0, Image{Repo: "evil/app", Tag: "v1"}, Image{Repo: "shop/api", Tag: "v1"})
	empty, into := startRegistry(t)
	plan, snap, err := v.Plan(ctx, into, "", "shop")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.Restore(ctx, into, snap, plan.Push, nil); err != nil || empty.tags["shop/api:v1"] != api {
		t.Errorf("tags %v, err %v", empty.tags, err)
	}
}
