package pitr

import (
	"context"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

type purgeS3 struct {
	fakeS3
	refuse string
}

func (f purgeS3) DeleteObjects(_ context.Context, in *s3.DeleteObjectsInput, _ ...func(*s3.Options)) (*s3.DeleteObjectsOutput, error) {
	out := &s3.DeleteObjectsOutput{}
	for _, o := range in.Delete.Objects {
		k := aws.ToString(o.Key)
		if f.refuse != "" && strings.Contains(k, f.refuse) {
			out.Errors = append(out.Errors, s3types.Error{Key: o.Key, Code: aws.String("AccessDenied")})
			continue
		}
		delete(f.fakeS3, k)
		out.Deleted = append(out.Deleted, s3types.DeletedObject{Key: o.Key})
	}
	return out, nil
}

func purgeFixture() fakeS3 {
	f := fakeS3{}
	f.gen(genA, "enabled", day(8, 12), 300)
	f.base(genA, day(1, 1), 10, 11)
	f.wal(genA, 10, 20)
	f.gen(genB, "enabled", day(12, 12), 600)
	f.base(genB, day(10, 1), 500, 501)
	f.wal(genB, 500, 510)
	f[pfx+"/current.json"] = `{"gen":"` + genB + `"}`
	f[pfx+"/status.json"] = `{}`
	f["p/p-db/20261101T000000Z.sql.gz"] = "dump"
	f["p/p-db2/pitr/"+genB+"/gen.json"] = "{}"
	return f
}

func TestPurgeAddon(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	old := &kube.KusoAddon{ObjectMeta: metav1.ObjectMeta{Name: "p-db", CreationTimestamp: metav1.NewTime(day(1, 0))}}
	f := purgeFixture()
	n := len(f)
	got, err := Store{Client: purgeS3{fakeS3: f}, Bucket: "b"}.PurgeAddon(ctx, "p", old)
	if err != nil || got.Objects != n-2 || len(f) != 2 || f["p/p-db/20261101T000000Z.sql.gz"] == "" {
		t.Fatalf("purged %+v %v, left %v", got, err, f)
	}

	// A re-created addon of the same name keeps its predecessor's archive.
	young := &kube.KusoAddon{ObjectMeta: metav1.ObjectMeta{Name: "p-db", CreationTimestamp: metav1.NewTime(day(9, 0))}}
	f = purgeFixture()
	if _, err := (Store{Client: purgeS3{fakeS3: f}, Bucket: "b"}).PurgeAddon(ctx, "p", young); err != nil {
		t.Fatal(err)
	}
	for k := range f {
		if strings.Contains(k, "p-db/pitr/"+genB) {
			t.Errorf("own object left: %s", k)
		}
	}
	if f[pfx+"/"+genA+"/gen.json"] == "" || f[pfx+"/status.json"] == "" {
		t.Error("the predecessor's archive was deleted")
	}

	f = purgeFixture()
	if got, err := (Store{Client: purgeS3{fakeS3: f, refuse: "/wal/"}, Bucket: "b"}).PurgeAddon(ctx, "p", old); err == nil || got.Objects == 0 {
		t.Errorf("a refused delete must be an error: %+v %v", got, err)
	}
}
