// Package pitr reads the WAL archive a Postgres addon's archiver writes
// (operator/helm-charts/kusoaddon/files/pitr-archive.sh) and decides what it
// can be restored to. The archive in the bucket is the only source of truth:
// an archiver that runs but uploads nothing has an old watermark here.
package pitr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// TimeFormat is how the archiver writes every database time.
const TimeFormat = "2006-01-02T15:04:05.000000Z"

// Dir is the directory, under <project>/<addon>/, holding the archive.
const Dir = "pitr/"

// Prefix is an addon's archive prefix, without a trailing slash.
func Prefix(project, addonCR string) string { return project + "/" + addonCR + "/pitr" }

// IsArchiveKey reports whether key, under the addon prefix <project>/<addon>/,
// belongs to the WAL archive rather than being a dump.
func IsArchiveKey(addonPrefix, key string) bool {
	return strings.HasPrefix(key, addonPrefix+Dir)
}

var (
	genRe  = regexp.MustCompile(`^(\d{8}T\d{6}Z)-\d+$`)
	baseRe = regexp.MustCompile(`^\d{8}T\d{6}Z$`)
	segRe  = regexp.MustCompile(`^[0-9A-F]{24}$`)
)

// GenerationStart is when a generation was started, from its name.
func GenerationStart(gen string) (time.Time, bool) {
	m := genRe.FindStringSubmatch(gen)
	if m == nil {
		return time.Time{}, false
	}
	t, err := time.Parse("20060102T150405Z", m[1])
	return t, err == nil
}

// S3 is the read-only object store surface the package needs.
type S3 interface {
	ListObjectsV2(ctx context.Context, in *s3.ListObjectsV2Input, opts ...func(*s3.Options)) (*s3.ListObjectsV2Output, error)
	GetObject(ctx context.Context, in *s3.GetObjectInput, opts ...func(*s3.Options)) (*s3.GetObjectOutput, error)
}

// Base is one complete base backup (its metadata object is written last).
type Base struct {
	Stamp     string
	StartWAL  string
	StopWAL   string
	StopTime  time.Time
	Bytes     int64
	PGMajor   int
	SegSize   int64
	Timeline  int
	SystemID  string
	StartTime time.Time
}

// Generation is one unbroken WAL chain of one database system.
type Generation struct {
	ID string
	// Reason it was started; "enabled" unless something broke the chain.
	Reason string
	// Missing is a segment an audit found gone. What is before it can be
	// restored up to HoleMark, the last mark archived ahead of it; a base
	// after it reaches the watermark.
	Missing  string
	HoleMark time.Time
	Bases    []Base
	// Mark: every commit up to MarkTime is in segments <= MarkWAL.
	MarkTime time.Time
	MarkWAL  string
}

// ArchiverStatus is the archiver's heartbeat object.
type ArchiverStatus struct {
	State          string `json:"state"`
	Detail         string `json:"detail"`
	Generation     string `json:"gen"`
	At             string `json:"at"`
	LastArchivedAt string `json:"lastArchivedAt"`
	Gap            string `json:"gap"`
	BaseError      string `json:"baseError"`
}

// Archive is everything stored for one addon.
type Archive struct {
	Status      *ArchiverStatus
	Current     string
	Generations []Generation
}

// Window is a span of times one generation can be restored to.
type Window struct {
	Generation string    `json:"generation"`
	Start      time.Time `json:"start"`
	End        time.Time `json:"end"`
}

func notFound(err error) bool {
	var nsk *s3types.NoSuchKey
	var nf *s3types.NotFound
	var re *awshttp.ResponseError
	return errors.As(err, &nsk) || errors.As(err, &nf) || (errors.As(err, &re) && re.HTTPStatusCode() == http.StatusNotFound)
}

// Store reads archives from one bucket.
type Store struct {
	Client S3
	Bucket string
}

// getJSON decodes key into out; ok=false when it doesn't exist.
func (s Store) getJSON(ctx context.Context, key string, out any) (bool, error) {
	res, err := s.Client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(s.Bucket), Key: aws.String(key)})
	if err != nil {
		if notFound(err) {
			return false, nil
		}
		return false, fmt.Errorf("read %s: %w", key, err)
	}
	defer res.Body.Close()
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(out); err != nil {
		return false, fmt.Errorf("parse %s: %w", key, err)
	}
	return true, nil
}

func (s Store) list(ctx context.Context, in *s3.ListObjectsV2Input, page func(*s3.ListObjectsV2Output) bool) error {
	in.Bucket = aws.String(s.Bucket)
	p := s3.NewListObjectsV2Paginator(s.Client, in)
	for p.HasMorePages() {
		out, err := p.NextPage(ctx)
		if err != nil {
			return fmt.Errorf("list %s: %w", aws.ToString(in.Prefix), err)
		}
		if !page(out) {
			return nil
		}
	}
	return nil
}

// Load reads an addon's archive. owns filters out a deleted same-name
// predecessor's generations by when they were started; nil keeps all.
func (s Store) Load(ctx context.Context, prefix string, owns func(time.Time) bool) (*Archive, error) {
	a := &Archive{}
	var st ArchiverStatus
	ok, err := s.getJSON(ctx, prefix+"/status.json", &st)
	if err != nil {
		return nil, err
	}
	if ok {
		a.Status = &st
	}
	var cur struct {
		Gen string `json:"gen"`
	}
	if ok, err = s.getJSON(ctx, prefix+"/current.json", &cur); err != nil {
		return nil, err
	}
	if ok {
		a.Current = cur.Gen
	}
	var gens []string
	if err := s.list(ctx, &s3.ListObjectsV2Input{Prefix: aws.String(prefix + "/"), Delimiter: aws.String("/")}, func(out *s3.ListObjectsV2Output) bool {
		for _, cp := range out.CommonPrefixes {
			id := strings.TrimSuffix(strings.TrimPrefix(aws.ToString(cp.Prefix), prefix+"/"), "/")
			if t, ok := GenerationStart(id); ok && (owns == nil || owns(t)) {
				gens = append(gens, id)
			}
		}
		return true
	}); err != nil {
		return nil, err
	}
	sort.Strings(gens)
	for _, id := range gens {
		g, err := s.loadGeneration(ctx, prefix, id)
		if err != nil {
			return nil, err
		}
		a.Generations = append(a.Generations, g)
	}
	// Another addon's leftovers must not read as this one's heartbeat.
	if a.Current != "" && !a.has(a.Current) {
		a.Current, a.Status = "", nil
	}
	return a, nil
}

func (a *Archive) has(gen string) bool {
	for i := range a.Generations {
		if a.Generations[i].ID == gen {
			return true
		}
	}
	return false
}

func (s Store) loadGeneration(ctx context.Context, prefix, id string) (Generation, error) {
	g := Generation{ID: id}
	dir := prefix + "/" + id + "/"
	var meta struct {
		Reason string `json:"reason"`
	}
	if _, err := s.getJSON(ctx, dir+"gen.json", &meta); err != nil {
		return g, err
	}
	g.Reason = meta.Reason
	var mark struct {
		Time string `json:"time"`
		WAL  string `json:"wal"`
	}
	if ok, err := s.getJSON(ctx, dir+"watermark.json", &mark); err != nil {
		return g, err
	} else if ok {
		t, perr := time.Parse(TimeFormat, mark.Time)
		if perr != nil || !segRe.MatchString(mark.WAL) {
			return g, fmt.Errorf("malformed watermark in %s", dir)
		}
		g.MarkTime, g.MarkWAL = t, mark.WAL
	}
	var broken struct {
		Missing string `json:"missing"`
	}
	if ok, err := s.getJSON(ctx, dir+"broken.json", &broken); err != nil {
		return g, err
	} else if ok {
		g.Missing = broken.Missing
		if !segRe.MatchString(g.Missing) {
			// Damage of unknown extent: nothing here is safe to offer.
			g.Missing = strings.Repeat("F", 24)
		}
	}
	var stamps []string
	if err := s.list(ctx, &s3.ListObjectsV2Input{Prefix: aws.String(dir + "base/")}, func(out *s3.ListObjectsV2Output) bool {
		for _, o := range out.Contents {
			name, isJSON := strings.CutSuffix(strings.TrimPrefix(aws.ToString(o.Key), dir+"base/"), ".json")
			if isJSON && baseRe.MatchString(name) {
				stamps = append(stamps, name)
			}
		}
		return true
	}); err != nil {
		return g, err
	}
	g.Bases = make([]Base, len(stamps))
	errs := make([]error, len(stamps))
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for i, stamp := range stamps {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			g.Bases[i], errs[i] = s.loadBase(ctx, dir, stamp)
		}()
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return g, err
	}
	kept := g.Bases[:0]
	for _, b := range g.Bases {
		if b.Stamp != "" {
			kept = append(kept, b)
		}
	}
	g.Bases = kept
	if g.Missing != "" {
		var first Base
		for _, b := range g.Bases {
			if b.StopWAL < g.Missing && (first.Stamp == "" || b.StartWAL < first.StartWAL) {
				first = b
			}
		}
		if first.Stamp != "" {
			mark, err := s.markBefore(ctx, dir, g.Missing, first.StopWAL, first.SegSize)
			if err != nil {
				return g, err
			}
			g.HoleMark = mark
		}
	}
	return g, nil
}

// maxMarkWalk bounds how far back markBefore looks. The archiver marks a
// segment about once a minute.
const maxMarkWalk = 1024

// markBefore is the newest mark in the segments between oldest and end
// (exclusive): every commit up to it is in WAL before end. Zero without one.
func (s Store) markBefore(ctx context.Context, dir, end, oldest string, segSize int64) (time.Time, error) {
	const batch = 8
	for walked := 0; walked < maxMarkWalk; walked += batch {
		var marks [batch]time.Time
		var errs [batch]error
		var wg sync.WaitGroup
		n := 0
		for ; n < batch; n++ {
			end = prevSegment(end, segSize)
			if end == "" || end < oldest {
				break
			}
			wg.Add(1)
			go func(i int, name string) {
				defer wg.Done()
				marks[i], errs[i] = s.segmentMark(ctx, dir+"wal/"+name)
			}(n, end)
		}
		wg.Wait()
		if err := errors.Join(errs[:]...); err != nil {
			return time.Time{}, err
		}
		for _, m := range marks {
			if !m.IsZero() {
				return m, nil
			}
		}
		if n < batch {
			break
		}
	}
	return time.Time{}, nil
}

// segmentMark reads the mark in an archived segment's header, zero when it
// has none. The signature is checked by the restore, which holds the key.
func (s Store) segmentMark(ctx context.Context, key string) (time.Time, error) {
	res, err := s.Client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(s.Bucket), Key: aws.String(key), Range: aws.String("bytes=0-399")})
	if err != nil {
		if notFound(err) {
			return time.Time{}, nil
		}
		return time.Time{}, fmt.Errorf("read %s: %w", key, err)
	}
	defer res.Body.Close()
	head, err := io.ReadAll(io.LimitReader(res.Body, 400))
	if err != nil {
		return time.Time{}, fmt.Errorf("read %s: %w", key, err)
	}
	line, _, _ := strings.Cut(string(head), "\n")
	f := strings.Fields(line)
	if len(f) != 4 || f[0] != "KUSOWAL1" {
		return time.Time{}, nil
	}
	t, err := time.Parse(TimeFormat, f[3])
	if err != nil {
		return time.Time{}, nil
	}
	return t, nil
}

// loadBase returns a zero Base when the object vanished (pruned meanwhile).
func (s Store) loadBase(ctx context.Context, dir, stamp string) (Base, error) {
	var m struct {
		StartWAL  string `json:"startWAL"`
		StopWAL   string `json:"stopWAL"`
		StartTime string `json:"startTime"`
		StopTime  string `json:"stopTime"`
		Bytes     int64  `json:"bytes"`
		PGMajor   int    `json:"pgMajor"`
		SegSize   int64  `json:"segSize"`
		Timeline  int    `json:"timeline"`
		SystemID  string `json:"sysid"`
	}
	ok, err := s.getJSON(ctx, dir+"base/"+stamp+".json", &m)
	if err != nil || !ok {
		return Base{}, err
	}
	stop, err := time.Parse(TimeFormat, m.StopTime)
	if err != nil || !segRe.MatchString(m.StartWAL) || !segRe.MatchString(m.StopWAL) || m.SegSize <= 0 {
		return Base{}, fmt.Errorf("malformed base backup metadata %s", dir+"base/"+stamp+".json")
	}
	start, _ := time.Parse(TimeFormat, m.StartTime)
	return Base{Stamp: stamp, StartWAL: m.StartWAL, StopWAL: m.StopWAL, StartTime: start, StopTime: stop,
		Bytes: m.Bytes, PGMajor: m.PGMajor, SegSize: m.SegSize, Timeline: m.Timeline, SystemID: m.SystemID}, nil
}

// reach is the last time b can be restored to, zero when it can't be used:
// its whole chain must be archived past the base's end.
func (g *Generation) reach(b Base) time.Time {
	end, wal := g.MarkTime, g.MarkWAL
	if g.Missing != "" && b.StartWAL <= g.Missing {
		end, wal = g.HoleMark, prevSegment(g.Missing, b.SegSize)
	}
	if end.After(g.MarkTime) {
		end = g.MarkTime // the restore refuses a target past the watermark
	}
	if end.IsZero() || end.Before(b.StopTime) || wal < b.StopWAL {
		return time.Time{}
	}
	return end
}

// usable returns the bases that can be restored from, oldest first.
func (g *Generation) usable() []Base {
	var out []Base
	for _, b := range g.Bases {
		if !g.reach(b).IsZero() {
			out = append(out, b)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].StopTime.Before(out[j].StopTime) })
	return out
}

// live returns the usable bases whose chain still grows (not cut by a hole).
func (g *Generation) live() []Base {
	var out []Base
	for _, b := range g.usable() {
		if g.Missing == "" || b.StartWAL > g.Missing {
			out = append(out, b)
		}
	}
	return out
}

// Windows returns the restorable spans, oldest first. Each belongs to one
// generation and one side of a hole, so none spans a gap.
func (a *Archive) Windows() []Window {
	out := []Window{}
	for i := range a.Generations {
		g := &a.Generations[i]
		for _, b := range g.usable() {
			end := g.reach(b)
			if n := len(out); n > 0 && out[n-1].Generation == g.ID && out[n-1].End.Equal(end) {
				continue
			}
			out = append(out, Window{Generation: g.ID, Start: b.StopTime, End: end})
		}
	}
	return out
}

// ErrOutsideWindow: the target time cannot be restored to.
var ErrOutsideWindow = errors.New("target time is outside the recovery window")

// Pick chooses the generation and base backup for target: the newest base
// that ended at or before it, in a generation archived past it.
func (a *Archive) Pick(target time.Time) (*Generation, Base, error) {
	for i := len(a.Generations) - 1; i >= 0; i-- {
		g := &a.Generations[i]
		if target.After(g.MarkTime) {
			continue
		}
		bases := g.usable()
		for j := len(bases) - 1; j >= 0; j-- {
			if !bases[j].StopTime.After(target) && !target.After(g.reach(bases[j])) {
				return g, bases[j], nil
			}
		}
	}
	return nil, Base{}, fmt.Errorf("%w: %s", ErrOutsideWindow, describeWindows(a.Windows()))
}

func describeWindows(ws []Window) string {
	if len(ws) == 0 {
		return "nothing is restorable yet"
	}
	parts := make([]string, 0, len(ws))
	for _, w := range ws {
		parts = append(parts, w.Start.UTC().Format(time.RFC3339)+" to "+w.End.UTC().Format(time.RFC3339))
	}
	return "restorable: " + strings.Join(parts, ", ")
}

// NextSegment is the WAL segment after name on the same timeline.
func NextSegment(name string, segSize int64) string {
	var tli, hi, lo uint32
	if _, err := fmt.Sscanf(name, "%08X%08X%08X", &tli, &hi, &lo); err != nil || segSize <= 0 {
		return ""
	}
	if uint64(lo)+1 >= uint64(0x100000000)/uint64(segSize) {
		return fmt.Sprintf("%08X%08X%08X", tli, hi+1, 0)
	}
	return fmt.Sprintf("%08X%08X%08X", tli, hi, lo+1)
}

// prevSegment is the WAL segment before name on the same timeline, "" for
// the first one.
func prevSegment(name string, segSize int64) string {
	var tli, hi, lo uint32
	if _, err := fmt.Sscanf(name, "%08X%08X%08X", &tli, &hi, &lo); err != nil || segSize <= 0 || (hi == 0 && lo == 0) {
		return ""
	}
	if lo == 0 {
		return fmt.Sprintf("%08X%08X%08X", tli, hi-1, uint64(0x100000000)/uint64(segSize)-1)
	}
	return fmt.Sprintf("%08X%08X%08X", tli, hi, lo-1)
}

// ErrMissingWAL: the archive has a hole where the restore would need it.
var ErrMissingWAL = errors.New("archived WAL is missing")

// CheckChain verifies every segment a restore of b to target reads is in
// the bucket: through the generation's watermark, or, where the chain has a
// hole, through a segment whose mark is at or past target.
func (s Store) CheckChain(ctx context.Context, prefix string, g *Generation, b Base, target time.Time) error {
	dir := prefix + "/" + g.ID + "/wal/"
	want, done := b.StartWAL, false
	hole := ""
	err := s.list(ctx, &s3.ListObjectsV2Input{Prefix: aws.String(dir)}, func(out *s3.ListObjectsV2Output) bool {
		for _, o := range out.Contents {
			name := strings.TrimPrefix(aws.ToString(o.Key), dir)
			if !segRe.MatchString(name) || name < want {
				continue
			}
			if name != want {
				hole = want
				return false
			}
			if name == g.MarkWAL {
				done = true
				return false
			}
			want = NextSegment(name, b.SegSize)
		}
		return true
	})
	if err != nil {
		return err
	}
	if !done {
		if hole == "" {
			hole = want
		}
		if hole > b.StopWAL {
			mark, err := s.markBefore(ctx, prefix+"/"+g.ID+"/", hole, b.StopWAL, b.SegSize)
			if err != nil {
				return err
			}
			if !mark.Before(target) {
				return nil
			}
		}
		return fmt.Errorf("%w: segment %s", ErrMissingWAL, hole)
	}
	return nil
}

// stagingSlack: a segment holding commits up to the target is uploaded at
// most about this long after it, unless the archiver was behind.
const stagingSlack = 15 * time.Minute

// StagingBytes is about how much archived WAL a restore of b to target
// stages on the new addon's volume: the segments from the base's start
// until the first one uploaded well after target. The restore itself checks
// for room before each part, so a low estimate fails early and clearly.
func (s Store) StagingBytes(ctx context.Context, prefix string, g *Generation, b Base, target time.Time) (int64, error) {
	dir := prefix + "/" + g.ID + "/wal/"
	var total int64
	err := s.list(ctx, &s3.ListObjectsV2Input{Prefix: aws.String(dir)}, func(out *s3.ListObjectsV2Output) bool {
		for _, o := range out.Contents {
			name := strings.TrimPrefix(aws.ToString(o.Key), dir)
			if !segRe.MatchString(name) || name < b.StartWAL {
				continue
			}
			if o.LastModified != nil && o.LastModified.After(target.Add(stagingSlack)) {
				return false
			}
			total += aws.ToInt64(o.Size)
		}
		return true
	})
	return total, err
}

// NewestBase is when the newest usable base backup ended, zero without one.
func (a *Archive) NewestBase() time.Time {
	var t time.Time
	for i := range a.Generations {
		for _, b := range a.Generations[i].usable() {
			if b.StopTime.After(t) {
				t = b.StopTime
			}
		}
	}
	return t
}
