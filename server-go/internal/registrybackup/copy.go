package registrybackup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"slices"
	"strings"
	"time"
)

// Progress of a run. Uploaded and Reused count blobs; for a restore,
// Uploaded is what was pushed to the registry.
type Progress struct {
	Images        int   `json:"images"`
	ImagesTotal   int   `json:"imagesTotal"`
	Uploaded      int   `json:"uploaded"`
	UploadedBytes int64 `json:"uploadedBytes"`
	Reused        int   `json:"reused"`
}

type manifestRefs struct {
	Config *struct {
		Digest string `json:"digest"`
	} `json:"config"`
	Layers []struct {
		Digest string `json:"digest"`
	} `json:"layers"`
	Manifests []struct {
		Digest string `json:"digest"`
	} `json:"manifests"`
}

func (m *manifestRefs) parse(body []byte) error {
	if err := json.Unmarshal(body, m); err != nil {
		return err
	}
	bad := func(d string) error { return fmt.Errorf("malformed digest %q", d) }
	if m.Config != nil && m.Config.Digest != "" && !digestRE.MatchString(m.Config.Digest) {
		return bad(m.Config.Digest)
	}
	for _, l := range m.Layers {
		if !digestRE.MatchString(l.Digest) {
			return bad(l.Digest)
		}
	}
	for _, c := range m.Manifests {
		if !digestRE.MatchString(c.Digest) {
			return bad(c.Digest)
		}
	}
	return nil
}

// Backup uploads what images need and the bucket lacks, then writes the
// snapshot. Without it nothing uploaded counts, so a run that dies leaves
// the earlier snapshots as they were and the next one carries on.
func (v *Vault) Backup(ctx context.Context, reg Registry, images []Image, now time.Time, report func(Progress)) (*Snapshot, Progress, error) {
	p := Progress{ImagesTotal: len(images)}
	names, err := v.Names(ctx)
	if err != nil {
		return nil, p, err
	}
	// With a snapshot that can't be read nothing is ever deleted (Prune), so
	// whatever is there can be counted on.
	inUse, unreadable := v.referenced(ctx, names)
	have, err := v.Bucket.List(ctx, v.prefix+"blobs/")
	if err != nil {
		return nil, p, err
	}
	b := &backupRun{v: v, reg: reg, p: &p, snap: &Snapshot{SchemaVersion: schemaVersion, Name: now.UTC().Format(snapshotTime), TakenAt: now.UTC(), Blobs: map[string]Blob{}},
		has: func(digest string) bool {
			o, ok := have[v.blobKey(digest)]
			return ok && (unreadable != nil || inUse[v.blobKey(digest)] || now.Sub(o.Modified) < resumeWindow)
		}}
	var prev *Snapshot
	if len(names) > 0 {
		prev, _ = v.Load(ctx, names[0]) // unreadable: nothing to take over
	}
	var unread error
	for _, img := range images {
		ref := img.Tag
		if img.Digest != "" {
			ref = img.Digest
		}
		if !img.valid() {
			b.snap.Failed = append(b.snap.Failed, fmt.Sprintf("%q: not a valid image name", img.Repo+":"+img.Tag))
			continue
		}
		digest, err := b.manifest(ctx, img.Repo, ref)
		if errors.Is(err, ErrNotInRegistry) {
			if b.carry(prev, img) {
				b.snap.Carried = append(b.snap.Carried, img.Repo+":"+img.Tag)
			} else {
				b.snap.Missing = append(b.snap.Missing, img.Repo+":"+img.Tag)
			}
			continue
		}
		if src := (*sourceError)(nil); errors.As(err, &src) && ctx.Err() == nil {
			// One image that can't be read must not keep the others out.
			unread = fmt.Errorf("%s:%s: %w", img.Repo, img.Tag, err)
			b.snap.Failed = append(b.snap.Failed, unread.Error())
			b.carry(prev, img)
			continue
		}
		if err != nil {
			return nil, p, fmt.Errorf("%s:%s: %w", img.Repo, img.Tag, err)
		}
		img.Digest = digest
		b.snap.Images = append(b.snap.Images, img)
		p.Images++
		if report != nil {
			report(p)
		}
	}
	if p.Images == 0 && unread != nil {
		return nil, p, fmt.Errorf("no image could be read from the registry: %w", unread)
	}
	if len(b.snap.Images) == 0 && len(images) > 0 {
		return nil, p, fmt.Errorf("none of the %d images that run are in the registry or an earlier backup; nothing was backed up", len(images))
	}
	if err := b.snap.check(); err != nil {
		return nil, p, fmt.Errorf("not saved, it couldn't be read back: %w", err)
	}
	if err := v.save(ctx, b.snap); err != nil {
		return nil, p, fmt.Errorf("write snapshot: %w", err)
	}
	return b.snap, p, nil
}

// sourceError is a fault of the image or the registry, not of the bucket.
type sourceError struct{ error }

func (e *sourceError) Unwrap() error { return e.error }

// carry takes img over from the snapshot before, if that has it.
func (b *backupRun) carry(prev *Snapshot, img Image) bool {
	if prev == nil {
		return false
	}
	for _, old := range prev.Images {
		if old.Repo != img.Repo || old.Tag != img.Tag || (img.Digest != "" && old.Digest != img.Digest) {
			continue
		}
		var take func(digest string)
		take = func(digest string) {
			blob := prev.Blobs[digest]
			b.snap.Blobs[digest] = blob
			for _, d := range blob.Needs {
				take(d)
			}
		}
		take(old.Digest)
		old.UsedBy = img.UsedBy
		b.snap.Images = append(b.snap.Images, old)
		return true
	}
	return false
}

type backupRun struct {
	v    *Vault
	reg  Registry
	snap *Snapshot
	p    *Progress
	has  func(digest string) bool
}

// manifest stores repo@ref and all it refers to, and returns its digest.
func (b *backupRun) manifest(ctx context.Context, repo, ref string) (string, error) {
	body, mediaType, digest, err := b.reg.Manifest(ctx, repo, ref)
	if errors.Is(err, ErrNotInRegistry) {
		return "", err
	}
	if err != nil {
		return "", &sourceError{err}
	}
	// An image can also list a manifest as if it were a layer; that entry says
	// nothing about what the manifest needs.
	if e := b.snap.Blobs[digest]; e.MediaType != "" {
		return digest, nil
	}
	if mediaType == "" {
		return "", &sourceError{fmt.Errorf("the registry doesn't say what kind of manifest %s is", digest)}
	}
	var refs manifestRefs
	if err := refs.parse(body); err != nil {
		return "", &sourceError{fmt.Errorf("decode manifest %s: %w", digest, err)}
	}
	needs := []string{}
	for _, m := range refs.Manifests {
		if _, err := b.manifest(ctx, repo, m.Digest); err != nil {
			if errors.Is(err, ErrNotInRegistry) {
				err = &sourceError{fmt.Errorf("the index names %s, which the registry doesn't have", m.Digest)}
			}
			return "", err
		}
		needs = append(needs, m.Digest)
	}
	var blobs []string
	if refs.Config != nil && refs.Config.Digest != "" {
		blobs = append(blobs, refs.Config.Digest)
	}
	for _, l := range refs.Layers {
		blobs = append(blobs, l.Digest)
	}
	for _, d := range blobs {
		if err := b.blob(ctx, repo, d); err != nil {
			return "", err
		}
		needs = append(needs, d)
	}
	if err := b.store(ctx, digest, int64(len(body)), func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }); err != nil {
		return "", err
	}
	b.snap.Blobs[digest] = Blob{Size: int64(len(body)), MediaType: mediaType, Needs: needs}
	return digest, nil
}

func (b *backupRun) blob(ctx context.Context, repo, digest string) error {
	if _, done := b.snap.Blobs[digest]; done {
		return nil
	}
	size, err := b.reg.BlobSize(ctx, repo, digest)
	if err != nil {
		// Not ErrNotInRegistry: the image is there, a part of it isn't.
		return &sourceError{fmt.Errorf("layer %s: %v", digest, err)}
	}
	if err := b.store(ctx, digest, size, func() (io.ReadCloser, error) { return b.reg.Blob(ctx, repo, digest) }); err != nil {
		return err
	}
	b.snap.Blobs[digest] = Blob{Size: size}
	return nil
}

func (b *backupRun) store(ctx context.Context, digest string, size int64, open func() (io.ReadCloser, error)) error {
	if b.has(digest) {
		b.p.Reused++
		return nil
	}
	r, err := open()
	if err != nil {
		return &sourceError{fmt.Errorf("read %s: %v", digest, err)}
	}
	defer r.Close()
	if err := b.v.put(ctx, b.v.blobKey(digest), verify(r, digest)); err != nil {
		return fmt.Errorf("upload %s: %w", digest, err)
	}
	b.p.Uploaded++
	b.p.UploadedBytes += size
	return nil
}

// verify passes r through and fails its end when the content isn't digest,
// so an upload of anything else is never completed. That, and a failed read,
// is a sourceError.
func verify(r io.Reader, digest string) io.Reader {
	return &verifier{r: r, want: digest, sum: sha256.New()}
}

type verifier struct {
	r    io.Reader
	want string
	sum  hash.Hash
}

func (v *verifier) Read(p []byte) (int, error) {
	n, err := v.r.Read(p)
	v.sum.Write(p[:n])
	if err == io.EOF { //nolint:errorlint // only a clean end is the end
		if got := "sha256:" + hex.EncodeToString(v.sum.Sum(nil)); got != v.want {
			return n, &sourceError{fmt.Errorf("content is %s, not %s", got, v.want)}
		}
		return n, err
	}
	if err != nil {
		return n, &sourceError{err}
	}
	return n, nil
}

// RestorePlan is what a restore would push, and what is there already.
type RestorePlan struct {
	Snapshot string   `json:"snapshot"`
	Push     []Image  `json:"push"`
	Present  []string `json:"present"`
}

// Plan compares a snapshot with the registry. project "" is every project.
func (v *Vault) Plan(ctx context.Context, reg Registry, name, project string) (*RestorePlan, *Snapshot, error) {
	s, err := v.Load(ctx, name)
	if err != nil {
		return nil, nil, err
	}
	plan := &RestorePlan{Snapshot: s.Name, Push: []Image{}, Present: []string{}}
	for _, img := range s.Images {
		if project != "" && !strings.HasPrefix(img.Repo, project+"/") {
			continue
		}
		ok, err := s.present(ctx, reg, img.Repo, img.Digest)
		if err != nil {
			return nil, nil, fmt.Errorf("%s:%s: %w", img.Repo, img.Tag, err)
		}
		if ok {
			plan.Present = append(plan.Present, img.Repo+":"+img.Tag)
		} else {
			plan.Push = append(plan.Push, img)
		}
	}
	return plan, s, nil
}

// present: the registry holds the manifest and all it needs. A manifest
// alone proves nothing after a volume was partly lost.
func (s *Snapshot) present(ctx context.Context, reg Registry, repo, digest string) (bool, error) {
	if _, _, _, err := reg.Manifest(ctx, repo, digest); errors.Is(err, ErrNotInRegistry) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	for _, d := range s.Blobs[digest].Needs {
		var ok bool
		var err error
		if s.Blobs[d].MediaType != "" {
			ok, err = s.present(ctx, reg, repo, d)
		} else {
			ok, err = reg.HasBlob(ctx, repo, d)
		}
		if err != nil || !ok {
			return false, err
		}
	}
	return true, nil
}

// Restore pushes the planned images. A tag the registry has moved on from is
// left where it is; the image then gets a tag of its own, which keeps the
// registry's cleanup from collecting it.
func (v *Vault) Restore(ctx context.Context, reg Registry, s *Snapshot, images []Image, report func(Progress)) (Progress, error) {
	r := &restoreRun{v: v, reg: reg, snap: s, p: Progress{ImagesTotal: len(images)}, in: map[string]string{}}
	var failed []error
	for _, img := range images {
		if err := r.image(ctx, img); err != nil {
			if ctx.Err() != nil {
				return r.p, ctx.Err()
			}
			// One damaged image must not keep the others from coming back.
			failed = append(failed, fmt.Errorf("%s:%s: %w", img.Repo, img.Tag, err))
			continue
		}
		r.p.Images++
		if report != nil {
			report(r.p)
		}
	}
	return r.p, errors.Join(failed...)
}

type restoreRun struct {
	v    *Vault
	reg  Registry
	snap *Snapshot
	p    Progress
	// in is a repository each pushed blob is in, to mount it from.
	in map[string]string
}

func (r *restoreRun) image(ctx context.Context, img Image) error {
	tag := img.Tag
	if _, _, cur, err := r.reg.Manifest(ctx, img.Repo, img.Tag); err == nil && cur != img.Digest {
		tag = "restored-" + strings.TrimPrefix(img.Digest, "sha256:")[:12]
	} else if err != nil && !errors.Is(err, ErrNotInRegistry) {
		return err
	}
	return r.manifest(ctx, img.Repo, img.Digest, tag)
}

func (r *restoreRun) manifest(ctx context.Context, repo, digest, ref string) error {
	b, ok := r.snap.Blobs[digest]
	if !ok {
		return fmt.Errorf("the snapshot doesn't list %s", digest)
	}
	for _, d := range b.Needs {
		if r.snap.Blobs[d].MediaType != "" {
			if err := r.manifest(ctx, repo, d, d); err != nil {
				return err
			}
			continue
		}
		if err := r.blob(ctx, repo, d); err != nil {
			return err
		}
	}
	src, err := r.v.open(ctx, r.v.blobKey(digest))
	if err != nil {
		return fmt.Errorf("fetch %s: %w", digest, err)
	}
	defer src.Close()
	body, err := io.ReadAll(verify(io.LimitReader(src, maxSmallObject), digest))
	if err != nil {
		return fmt.Errorf("fetch %s: %w", digest, err)
	}
	return r.reg.PushManifest(ctx, repo, ref, b.MediaType, body)
}

func (r *restoreRun) blob(ctx context.Context, repo, digest string) error {
	ok, err := r.reg.HasBlob(ctx, repo, digest)
	if err != nil {
		return err
	}
	if ok {
		r.p.Reused++
		r.in[digest] = repo
		return nil
	}
	size := r.snap.Blobs[digest].Size
	if err := r.reg.PushBlob(ctx, repo, digest, r.in[digest], size, func() (io.ReadCloser, error) {
		r.p.Uploaded++
		r.p.UploadedBytes += size
		return r.v.open(ctx, r.v.blobKey(digest))
	}); err != nil {
		return fmt.Errorf("layer %s: %w", digest, err)
	}
	r.in[digest] = repo
	return nil
}

// Projects names the projects of a snapshot's images.
func (s *Snapshot) Projects() []string {
	var out []string
	for _, i := range s.Images {
		p, _, _ := strings.Cut(i.Repo, "/")
		out = append(out, p)
	}
	slices.Sort(out)
	return slices.Compact(out)
}
