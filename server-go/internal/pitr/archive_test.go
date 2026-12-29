package pitr

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
)

type fakeS3 map[string]string

func (f fakeS3) GetObject(_ context.Context, in *s3.GetObjectInput, _ ...func(*s3.Options)) (*s3.GetObjectOutput, error) {
	v, ok := f[aws.ToString(in.Key)]
	if !ok {
		return nil, &s3types.NoSuchKey{}
	}
	return &s3.GetObjectOutput{Body: io.NopCloser(strings.NewReader(v))}, nil
}

func (f fakeS3) ListObjectsV2(_ context.Context, in *s3.ListObjectsV2Input, _ ...func(*s3.Options)) (*s3.ListObjectsV2Output, error) {
	keys := make([]string, 0, len(f))
	for k := range f {
		if strings.HasPrefix(k, aws.ToString(in.Prefix)) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	out := &s3.ListObjectsV2Output{}
	seen := map[string]bool{}
	for _, k := range keys {
		if d := aws.ToString(in.Delimiter); d != "" {
			rest := strings.TrimPrefix(k, aws.ToString(in.Prefix))
			if i := strings.Index(rest, d); i >= 0 {
				cp := aws.ToString(in.Prefix) + rest[:i+1]
				if !seen[cp] {
					seen[cp] = true
					out.CommonPrefixes = append(out.CommonPrefixes, s3types.CommonPrefix{Prefix: aws.String(cp)})
				}
				continue
			}
		}
		out.Contents = append(out.Contents, s3types.Object{Key: aws.String(k)})
	}
	return out, nil
}

const (
	pfx  = "p/p-db/pitr"
	genA = "20261101T000000Z-7001"
	genB = "20261110T000000Z-7001"
)

func seg(n int) string { return fmt.Sprintf("00000001%08X%08X", n/256, n%256) }

func day(d, h int) time.Time { return time.Date(2026, 11, d, h, 0, 0, 0, time.UTC) }

func (f fakeS3) gen(id, reason string, mark time.Time, markSeg int) {
	f[pfx+"/"+id+"/gen.json"] = fmt.Sprintf(`{"reason":%q}`, reason)
	f[pfx+"/"+id+"/watermark.json"] = fmt.Sprintf(`{"time":%q,"wal":%q}`, mark.Format(TimeFormat), seg(markSeg))
}

func (f fakeS3) base(id string, stop time.Time, start, stopSeg int) string {
	stamp := stop.Add(-time.Minute).Format("20060102T150405Z")
	f[pfx+"/"+id+"/base/"+stamp+".json"] = fmt.Sprintf(`{"startWAL":%q,"stopWAL":%q,"stopTime":%q,"pgMajor":16,"segSize":16777216}`, seg(start), seg(stopSeg), stop.Format(TimeFormat))
	f[pfx+"/"+id+"/base/"+stamp+".tar.gz.enc"] = "x"
	return stamp
}

func (f fakeS3) wal(id string, from, to int) {
	for i := from; i <= to; i++ {
		f[pfx+"/"+id+"/wal/"+seg(i)] = "x"
	}
}

func load(t *testing.T, f fakeS3, owns func(time.Time) bool) *Archive {
	t.Helper()
	a, err := Store{Client: f, Bucket: "b"}.Load(context.Background(), pfx, owns)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// Two generations: no window may span the gap between them.
func TestWindowsAndPick(t *testing.T) {
	t.Parallel()
	f := fakeS3{}
	f.gen(genA, "enabled", day(8, 12), 300)
	a1 := f.base(genA, day(1, 1), 10, 11)
	a2 := f.base(genA, day(5, 1), 200, 201)
	f.gen(genB, "slot lost", day(12, 12), 600)
	b1 := f.base(genB, day(10, 1), 500, 501)
	f.base(genB, day(12, 13), 605, 606) // not archived past its end yet
	f.base(genB, day(12, 14), 590, 591) // nor past its end time
	f[pfx+"/current.json"] = `{"gen":"` + genB + `"}`
	a := load(t, f, nil)

	w := a.Windows()
	want := []Window{{genA, day(1, 1), day(8, 12)}, {genB, day(10, 1), day(12, 12)}}
	if len(w) != 2 || w[0] != want[0] || w[1] != want[1] {
		t.Fatalf("windows = %+v, want %+v", w, want)
	}
	for _, tc := range []struct {
		at   time.Time
		gen  string
		base string
	}{
		{day(1, 1), genA, a1}, {day(4, 0), genA, a1}, {day(5, 1), genA, a2}, {day(8, 12), genA, a2},
		{day(10, 1), genB, b1}, {day(12, 12), genB, b1},
		{day(1, 0), "", ""}, {day(9, 0), "", ""}, {day(12, 13), "", ""},
	} {
		g, b, err := a.Pick(tc.at)
		if tc.gen == "" {
			if !errors.Is(err, ErrOutsideWindow) {
				t.Errorf("Pick(%s) = %v, want ErrOutsideWindow", tc.at, err)
			}
			continue
		}
		if err != nil || g.ID != tc.gen || b.Stamp != tc.base {
			t.Errorf("Pick(%s) = %v %v %v, want %s %s", tc.at, g, b.Stamp, err, tc.gen, tc.base)
		}
	}
	if _, _, err := a.Pick(day(9, 0)); !strings.Contains(err.Error(), "2026-11-08T12:00:00Z") {
		t.Errorf("error does not name the window: %v", err)
	}
}

// A segment an audit found missing takes every base that needs it, or any
// WAL before it, out of the window.
func TestBrokenGenerationIsNotOffered(t *testing.T) {
	t.Parallel()
	f := fakeS3{}
	f.gen(genA, "enabled", day(8, 12), 300)
	f.base(genA, day(1, 1), 10, 11)
	f.base(genA, day(5, 1), 200, 201)
	f[pfx+"/"+genA+"/broken.json"] = `{"missing":"` + seg(150) + `"}`
	w := load(t, f, nil).Windows()
	if len(w) != 1 || !w[0].Start.Equal(day(5, 1)) {
		t.Errorf("windows = %+v, want only from the base after the hole", w)
	}
	f[pfx+"/"+genA+"/broken.json"] = `{"missing":""}`
	if w := load(t, f, nil).Windows(); len(w) != 0 {
		t.Errorf("windows with unreadable damage = %+v, want none", w)
	}
}

// A hole ends a window; it doesn't erase the days before it. The window
// ends at the last mark written before the hole.
func TestHoleEndsTheWindow(t *testing.T) {
	t.Parallel()
	f := fakeS3{}
	f.gen(genA, "enabled", day(8, 12), 300)
	a1 := f.base(genA, day(1, 1), 10, 11)
	a2 := f.base(genA, day(4, 1), 140, 141)
	f.base(genA, day(4, 20), 149, 151) // its own WAL is lost
	a3 := f.base(genA, day(5, 1), 200, 201)
	f.wal(genA, 8, 310)
	f[pfx+"/"+genA+"/wal/"+seg(146)] = "KUSOWAL1 sha mac " + day(4, 10).Format(TimeFormat) + "\nciphertext"
	f[pfx+"/"+genA+"/wal/"+seg(148)] = "KUSOWAL1 sha mac -\nciphertext"
	f[pfx+"/"+genA+"/wal/"+seg(160)] = "KUSOWAL1 sha mac " + day(4, 15).Format(TimeFormat) + "\nciphertext"
	delete(f, pfx+"/"+genA+"/wal/"+seg(150))
	f[pfx+"/"+genA+"/broken.json"] = `{"missing":"` + seg(150) + `"}`
	a := load(t, f, nil)
	want := []Window{{genA, day(1, 1), day(4, 10)}, {genA, day(5, 1), day(8, 12)}}
	if w := a.Windows(); len(w) != 2 || w[0] != want[0] || w[1] != want[1] {
		t.Fatalf("windows = %+v, want %+v", w, want)
	}
	s := Store{Client: f, Bucket: "b"}
	for _, tc := range []struct {
		at   time.Time
		base string
	}{{day(2, 0), a1}, {day(4, 10), a2}, {day(6, 0), a3}, {day(4, 11), ""}, {day(4, 21), ""}} {
		g, b, err := a.Pick(tc.at)
		if tc.base == "" {
			if !errors.Is(err, ErrOutsideWindow) {
				t.Errorf("Pick(%s) = %s %v, want ErrOutsideWindow", tc.at, b.Stamp, err)
			}
			continue
		}
		if err != nil || b.Stamp != tc.base {
			t.Errorf("Pick(%s) = %s %v, want %s", tc.at, b.Stamp, err, tc.base)
			continue
		}
		if err := s.CheckChain(context.Background(), pfx, g, b, tc.at); err != nil {
			t.Errorf("CheckChain(%s): %v", tc.at, err)
		}
	}
	// A hole no audit has seen yet, after everything the target needs.
	f.wal(genA, 150, 150)
	delete(f, pfx+"/"+genA+"/broken.json")
	delete(f, pfx+"/"+genA+"/wal/"+seg(250))
	g, b, err := load(t, f, nil).Pick(day(4, 5))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CheckChain(context.Background(), pfx, g, b, day(4, 5)); err != nil {
		t.Errorf("hole after the target: %v", err)
	}
	if err := s.CheckChain(context.Background(), pfx, g, b, day(7, 0)); !errors.Is(err, ErrMissingWAL) {
		t.Errorf("hole before the target: %v", err)
	}
	// The live generation's health never rests on bases before its hole.
	f[pfx+"/"+genA+"/broken.json"] = `{"missing":"` + seg(250) + `"}`
	if g := load(t, f, nil).Generations[0]; len(g.live()) != 0 {
		t.Errorf("live bases = %+v, want none", g.live())
	}
}

// A base whose end time the watermark hasn't reached opens no window.
func TestUnfinishedBaseOpensNoWindow(t *testing.T) {
	t.Parallel()
	f := fakeS3{}
	f.gen(genA, "enabled", day(1, 12), 300)
	f.base(genA, day(1, 13), 290, 291)
	if w := load(t, f, nil).Windows(); len(w) != 0 {
		t.Errorf("windows = %+v, want none", w)
	}
}

func TestPredecessorArchiveIsInvisible(t *testing.T) {
	t.Parallel()
	f := fakeS3{}
	f.gen(genA, "enabled", day(8, 12), 300)
	f.base(genA, day(1, 1), 10, 11)
	f[pfx+"/current.json"] = `{"gen":"` + genA + `"}`
	f[pfx+"/status.json"] = `{"state":"archiving","gen":"` + genA + `"}`
	a := load(t, f, func(at time.Time) bool { return !at.Before(day(9, 0)) })
	if len(a.Generations) != 0 || a.Status != nil || a.Current != "" {
		t.Errorf("predecessor's archive is visible: %+v", a)
	}
}

func TestCheckChain(t *testing.T) {
	t.Parallel()
	f := fakeS3{}
	f.gen(genA, "enabled", day(8, 12), 300)
	f.base(genA, day(1, 1), 10, 11)
	f.wal(genA, 8, 310)
	s := Store{Client: f, Bucket: "b"}
	check := func() error {
		g, b, err := load(t, f, nil).Pick(day(2, 0))
		if err != nil {
			t.Fatal(err)
		}
		return s.CheckChain(context.Background(), pfx, g, b, day(2, 0))
	}
	if err := check(); err != nil {
		t.Errorf("whole chain: %v", err)
	}
	delete(f, pfx+"/"+genA+"/wal/"+seg(255))
	if err := check(); !errors.Is(err, ErrMissingWAL) || !strings.Contains(err.Error(), seg(255)) {
		t.Errorf("hole: %v", err)
	}
	f.wal(genA, 255, 255)
	for i := 300; i <= 310; i++ {
		delete(f, pfx+"/"+genA+"/wal/"+seg(i))
	}
	if err := check(); !errors.Is(err, ErrMissingWAL) {
		t.Errorf("archive ends before the watermark: %v", err)
	}
}

// datedS3 adds sizes and upload times to fakeS3's listing.
type datedS3 struct {
	fakeS3
	at map[string]time.Time
}

func (f datedS3) ListObjectsV2(ctx context.Context, in *s3.ListObjectsV2Input, opts ...func(*s3.Options)) (*s3.ListObjectsV2Output, error) {
	out, err := f.fakeS3.ListObjectsV2(ctx, in, opts...)
	for i := range out.Contents {
		k := aws.ToString(out.Contents[i].Key)
		out.Contents[i].Size = aws.Int64(int64(len(f.fakeS3[k])))
		if at, ok := f.at[k]; ok {
			out.Contents[i].LastModified = aws.Time(at)
		}
	}
	return out, err
}

// D6-1: the restored addon's volume is sized for the WAL a restore to the
// target stages, not for the whole archive.
func TestStagingBytes(t *testing.T) {
	t.Parallel()
	f := fakeS3{}
	f.gen(genA, "enabled", day(3, 0), 40)
	f.base(genA, day(1, 1), 10, 11)
	f.wal(genA, 8, 40)
	at := map[string]time.Time{}
	for i := 8; i <= 40; i++ {
		k := pfx + "/" + genA + "/wal/" + seg(i)
		f[k] = strings.Repeat("x", 1000)
		at[k] = day(1, 0).Add(time.Duration(i) * time.Hour)
	}
	s := Store{Client: datedS3{f, at}, Bucket: "b"}
	g, b, err := load(t, f, nil).Pick(day(2, 0))
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.StagingBytes(context.Background(), pfx, g, b, day(2, 0))
	if err != nil {
		t.Fatal(err)
	}
	// Segments 10..24 were uploaded by day 2 00:00; 25 within the slack is
	// not, so the count stops at 24.
	if want := int64(15 * 1000); got != want {
		t.Errorf("staging bytes = %d, want %d", got, want)
	}
}

func TestIsArchiveKey(t *testing.T) {
	t.Parallel()
	for key, want := range map[string]bool{
		"p/p-db/pitr/current.json":            true,
		"p/p-db/pitr/" + genA + "/wal/x":      true,
		"p/p-db/20261101T000000Z.sql.gz":      false,
		"p/p-db/20261101T000000Z.db-pitr.sql": false,
		"p/p-db2/pitr/x":                      false,
	} {
		if got := IsArchiveKey("p/p-db/", key); got != want {
			t.Errorf("IsArchiveKey(%s) = %t", key, got)
		}
	}
}
