// Package registrybackup copies the images environments run from the
// in-cluster registry to the backup bucket, and back.
//
// Layout, under ".registry/<key id>/":
//
//	blobs/sha256/<hex>      one layer, config or manifest, encrypted
//	snapshots/<time>.json   which images there were, and every blob they need
//
// A blob is named by the digest of its content, so one that is already
// there is never uploaded again, whichever image or snapshot needs it. The
// tree is per key: another key can't read these blobs, and retention under
// one key must not judge what another wrote.
package registrybackup

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"kuso/server/internal/backup"
	"kuso/server/internal/kube"
)

const (
	// Root is the bucket prefix. No project can be called this.
	Root = ".registry/"
	// KeySecret holds the encryption key, in the home namespace.
	KeySecret = "kuso-images-backup-key"

	snapshotTime  = "20060102T150405Z"
	schemaVersion = 1
	// keepSnapshots is how many snapshots retention always leaves.
	keepSnapshots = 3
	// A blob no snapshot names may belong to a run that is still going or
	// was cut off. One newer than resumeWindow is taken as uploaded, and
	// none is deleted before orphanAge, so a run can never count on a blob
	// that retention is about to remove.
	resumeWindow = 24 * time.Hour
	orphanAge    = 48 * time.Hour
	// maxRun ends a run well before the blobs it relies on may be deleted.
	maxRun = 12 * time.Hour
)

var (
	ErrNotConfigured = errors.New("backup storage is not configured: kuso backup settings set")
	ErrNoSnapshot    = errors.New("no such registry backup")
	ErrNoKey         = errors.New("the " + KeySecret + " Secret is missing; import the exported backup keys (kuso backup keys import)")
)

// Image is one tag an environment or cron job runs. Repo is the path inside
// the registry.
type Image struct {
	Repo   string   `json:"repo"`
	Tag    string   `json:"tag"`
	Digest string   `json:"digest"`
	UsedBy []string `json:"usedBy,omitempty"`
}

// Blob is one stored object. MediaType is set for manifests, which are
// pushed back as such.
type Blob struct {
	Size      int64  `json:"size"`
	MediaType string `json:"mediaType,omitempty"`
	// Needs are the digests a manifest refers to.
	Needs []string `json:"needs,omitempty"`
}

// Snapshot is one run's list. Blobs is complete: nothing outside it is
// needed to restore Images.
type Snapshot struct {
	SchemaVersion int             `json:"schemaVersion"`
	Name          string          `json:"name"`
	TakenAt       time.Time       `json:"takenAt"`
	Images        []Image         `json:"images"`
	Blobs         map[string]Blob `json:"blobs"`
	// Carried are images the registry had lost, taken over from the backup
	// before, so the newest one stays complete.
	Carried []string `json:"carried,omitempty"`
	// Missing are images that run and were in neither.
	Missing []string `json:"missing,omitempty"`
	// Failed are images that couldn't be read, with the reason.
	Failed []string `json:"failed,omitempty"`
}

var (
	repoRE   = regexp.MustCompile(`^[a-z0-9]+([._-]+[a-z0-9]+)*(/[a-z0-9]+([._-]+[a-z0-9]+)*)*$`)
	tagRE    = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,127}$`)
	digestRE = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

// valid: every part is safe to put into a registry URL. Repo and tag come
// from what users type.
func (i Image) valid() bool {
	return repoRE.MatchString(i.Repo) && tagRE.MatchString(i.Tag) && (i.Digest == "" || digestRE.MatchString(i.Digest))
}

func (s *Snapshot) check() error {
	for _, i := range s.Images {
		if !i.valid() || s.Blobs[i.Digest].MediaType == "" {
			return fmt.Errorf("it lists a malformed image %q", i.Repo+":"+i.Tag)
		}
	}
	for d, b := range s.Blobs {
		if !digestRE.MatchString(d) || slices.ContainsFunc(b.Needs, func(n string) bool { _, ok := s.Blobs[n]; return !ok }) {
			return fmt.Errorf("it lists a malformed layer %q", d)
		}
	}
	return nil
}

// sealedSnapshot is a stored snapshot. The encryption alone would let
// someone who can write to the bucket alter it unnoticed.
type sealedSnapshot struct {
	MAC      string          `json:"mac"`
	Snapshot json.RawMessage `json:"snapshot"`
}

// mac covers the object's key as well, so one snapshot can't be passed off
// as another.
func (v *Vault) mac(objectKey string, body []byte) string {
	k := sha256.Sum256([]byte("kuso-registry-backup-mac:" + v.key))
	h := hmac.New(sha256.New, k[:])
	h.Write([]byte(objectKey + "\n"))
	h.Write(body)
	return hex.EncodeToString(h.Sum(nil))
}

func (v *Vault) save(ctx context.Context, s *Snapshot) error {
	body, err := json.Marshal(s)
	if err != nil {
		return fmt.Errorf("encode: %w", err)
	}
	key := v.snapshotKey(s.Name)
	raw, err := json.Marshal(sealedSnapshot{MAC: v.mac(key, body), Snapshot: body})
	if err != nil {
		return fmt.Errorf("encode: %w", err)
	}
	return v.put(ctx, key, bytes.NewReader(raw))
}

// Bytes is the size of the snapshot's images, each shared blob counted once.
func (s *Snapshot) Bytes() (n int64) {
	for _, b := range s.Blobs {
		n += b.Size
	}
	return n
}

// Object is what a bucket listing says about one key.
type Object struct {
	Size     int64
	Modified time.Time
}

// Bucket is the backup storage.
type Bucket interface {
	List(ctx context.Context, prefix string) (map[string]Object, error)
	// Children names the folders directly under prefix, without skip.
	Children(ctx context.Context, prefix, skip string) ([]string, error)
	Put(ctx context.Context, key string, r io.Reader) error
	Get(ctx context.Context, key string) (io.ReadCloser, error)
	Delete(ctx context.Context, keys []string) error
}

// Registry is the in-cluster registry.
type Registry interface {
	// Manifest reads repo@ref, ref being a tag or digest. ErrNotInRegistry
	// when there is none.
	Manifest(ctx context.Context, repo, ref string) (body []byte, mediaType, digest string, err error)
	Blob(ctx context.Context, repo, digest string) (io.ReadCloser, error)
	BlobSize(ctx context.Context, repo, digest string) (int64, error)
	HasBlob(ctx context.Context, repo, digest string) (bool, error)
	// PushBlob stores size bytes of r, or takes the blob from repo from.
	PushBlob(ctx context.Context, repo, digest, from string, size int64, open func() (io.ReadCloser, error)) error
	PushManifest(ctx context.Context, repo, ref, mediaType string, body []byte) error
}

var ErrNotInRegistry = errors.New("not in the registry")

// Vault is the encrypted tree of one key in the bucket.
type Vault struct {
	Bucket Bucket
	key    string
	prefix string
}

func NewVault(b Bucket, key string) *Vault {
	return &Vault{Bucket: b, key: key, prefix: Root + backup.KeyID(key) + "/"}
}

func (v *Vault) blobKey(digest string) string {
	return v.prefix + "blobs/" + strings.Replace(digest, ":", "/", 1)
}

func (v *Vault) snapshotKey(name string) string { return v.prefix + "snapshots/" + name + ".json" }

// Names lists the snapshots, newest first.
func (v *Vault) Names(ctx context.Context) ([]string, error) {
	objs, err := v.Bucket.List(ctx, v.prefix+"snapshots/")
	if err != nil {
		return nil, err
	}
	var out []string
	for key := range objs {
		name, ok := strings.CutSuffix(strings.TrimPrefix(key, v.prefix+"snapshots/"), ".json")
		if _, err := time.Parse(snapshotTime, name); ok && err == nil {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	slices.Reverse(out)
	return out, nil
}

// Load reads one snapshot; name "" is the newest.
func (v *Vault) Load(ctx context.Context, name string) (*Snapshot, error) {
	if name == "" {
		names, err := v.Names(ctx)
		if err != nil {
			return nil, err
		}
		if len(names) == 0 {
			return nil, ErrNoSnapshot
		}
		name = names[0]
	}
	if _, err := time.Parse(snapshotTime, name); err != nil {
		return nil, fmt.Errorf("%w: %q", ErrNoSnapshot, name)
	}
	raw, err := v.read(ctx, v.snapshotKey(name))
	if err != nil {
		return nil, fmt.Errorf("read registry backup %s: %w", name, err)
	}
	var sealed sealedSnapshot
	if err := json.Unmarshal(raw, &sealed); err != nil {
		return nil, fmt.Errorf("registry backup %s is damaged: %w", name, err)
	}
	if !hmac.Equal([]byte(sealed.MAC), []byte(v.mac(v.snapshotKey(name), sealed.Snapshot))) {
		return nil, fmt.Errorf("registry backup %s was changed after kuso wrote it", name)
	}
	var s Snapshot
	if err := json.Unmarshal(sealed.Snapshot, &s); err != nil {
		return nil, fmt.Errorf("registry backup %s is damaged: %w", name, err)
	}
	if err := s.check(); err != nil {
		return nil, fmt.Errorf("registry backup %s: %w", name, err)
	}
	if s.SchemaVersion != schemaVersion || s.Name != name {
		return nil, fmt.Errorf("registry backup %s is not one this server reads (schema %d, name %q)", name, s.SchemaVersion, s.Name)
	}
	return &s, nil
}

const maxSmallObject = 64 << 20

func (v *Vault) read(ctx context.Context, key string) ([]byte, error) {
	r, err := v.open(ctx, key)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	raw, err := io.ReadAll(io.LimitReader(r, maxSmallObject+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxSmallObject {
		return nil, fmt.Errorf("%s is larger than %d MiB", key, maxSmallObject>>20)
	}
	return raw, nil
}

func (v *Vault) open(ctx context.Context, key string) (io.ReadCloser, error) {
	body, err := v.Bucket.Get(ctx, key)
	if err != nil {
		return nil, err
	}
	plain, err := backup.NewDecryptReader(body, v.key)
	if err != nil {
		_ = body.Close()
		return nil, err
	}
	return struct {
		io.Reader
		io.Closer
	}{plain, body}, nil
}

func (v *Vault) put(ctx context.Context, key string, plain io.Reader) error {
	sealed, err := backup.NewEncryptReader(plain, v.key)
	if err != nil {
		return err
	}
	return v.Bucket.Put(ctx, key, sealed)
}

// Prune deletes snapshots taken before cutoff, always leaving the newest
// keepSnapshots, and then every blob no snapshot is left for. A snapshot
// that can't be read stops it: what it needs is unknown.
func (v *Vault) Prune(ctx context.Context, now, cutoff time.Time) (snapshots, blobs int, err error) {
	names, err := v.Names(ctx)
	if err != nil {
		return 0, 0, err
	}
	keep := names
	var drop []string
	if len(names) > keepSnapshots {
		keep = slices.Clone(names[:keepSnapshots])
		for _, n := range names[keepSnapshots:] {
			if at, _ := time.Parse(snapshotTime, n); !cutoff.IsZero() && at.Before(cutoff) {
				drop = append(drop, v.snapshotKey(n))
			} else {
				keep = append(keep, n)
			}
		}
	}
	needed, err := v.referenced(ctx, keep)
	if err != nil {
		return 0, 0, fmt.Errorf("nothing deleted: %w", err)
	}
	// The snapshots first: one left without its blobs would look restorable.
	if len(drop) > 0 {
		if err := v.Bucket.Delete(ctx, drop); err != nil {
			return 0, 0, fmt.Errorf("delete old snapshots: %w", err)
		}
	}
	have, err := v.Bucket.List(ctx, v.prefix+"blobs/")
	if err != nil {
		return len(drop), 0, err
	}
	var orphans []string
	for key, o := range have {
		if !needed[key] && now.Sub(o.Modified) > orphanAge {
			orphans = append(orphans, key)
		}
	}
	if len(orphans) > 0 {
		if err := v.Bucket.Delete(ctx, orphans); err != nil {
			return len(drop), 0, fmt.Errorf("delete unused layers: %w", err)
		}
	}
	return len(drop), len(orphans), nil
}

// referenced is the bucket key of every blob the named snapshots need.
func (v *Vault) referenced(ctx context.Context, names []string) (map[string]bool, error) {
	out := map[string]bool{}
	for _, n := range names {
		s, err := v.Load(ctx, n)
		if err != nil {
			return nil, err
		}
		for digest := range s.Blobs {
			out[v.blobKey(digest)] = true
		}
	}
	return out, nil
}

// Key returns the encryption key, "" when there is none.
func Key(ctx context.Context, cs kubernetes.Interface, ns string) (string, error) {
	sec, err := cs.CoreV1().Secrets(ns).Get(ctx, KeySecret, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read %s: %w", KeySecret, err)
	}
	return string(sec.Data[backup.KeySecretKey]), nil
}

// EnsureKey makes the key when there is none.
func EnsureKey(ctx context.Context, cs kubernetes.Interface, ns string) (string, error) {
	key, err := Key(ctx, cs, ns)
	if err != nil || key != "" {
		return key, err
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generate %s: %w", KeySecret, err)
	}
	_, err = cs.CoreV1().Secrets(ns).Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: KeySecret, Namespace: ns, Labels: map[string]string{
			backup.KeyRoleLabel:            backup.KeyRoleValue,
			"app.kubernetes.io/managed-by": "kuso-server",
		}},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{backup.KeySecretKey: []byte(hex.EncodeToString(raw))},
	}, metav1.CreateOptions{})
	if err != nil && !apierrors.IsAlreadyExists(err) {
		return "", fmt.Errorf("create %s: %w", KeySecret, err)
	}
	return Key(ctx, cs, ns)
}

// Running lists the images environments and crons run from registry host,
// with the ones an environment is about to switch to.
func Running(ctx context.Context, kc *kube.Client, host string) ([]Image, error) {
	byRef := map[string]*Image{}
	add := func(img *kube.KusoImage, by string) {
		if img == nil || img.Tag == "" {
			return
		}
		repo, ok := strings.CutPrefix(img.Repository, host+"/")
		if !ok || repo == "" {
			return
		}
		digest := ""
		if img.DigestRef == img.TagRef() {
			digest = img.Digest
		}
		k := repo + ":" + img.Tag + "@" + digest
		if byRef[k] == nil {
			byRef[k] = &Image{Repo: repo, Tag: img.Tag, Digest: digest}
		}
		if !slices.Contains(byRef[k].UsedBy, by) {
			byRef[k].UsedBy = append(byRef[k].UsedBy, by)
		}
	}
	envs, err := kc.ListKusoEnvironmentsLive(ctx, "", nil)
	if err != nil {
		return nil, fmt.Errorf("list environments: %w", err)
	}
	for i := range envs {
		add(envs[i].Spec.Image, envs[i].Name)
		add(envs[i].Spec.PendingImage, envs[i].Name)
	}
	crons, err := kc.ListKusoCronsLive(ctx, "", nil)
	if err != nil {
		return nil, fmt.Errorf("list crons: %w", err)
	}
	for i := range crons {
		add(crons[i].Spec.Image, crons[i].Name)
	}
	out := make([]Image, 0, len(byRef))
	for _, k := range slices.Sorted(maps.Keys(byRef)) {
		slices.Sort(byRef[k].UsedBy)
		out = append(out, *byRef[k])
	}
	return out, nil
}
