package pitr

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"

	"kuso/server/internal/kube"
)

type s3Deleter interface {
	DeleteObjects(ctx context.Context, in *s3.DeleteObjectsInput, opts ...func(*s3.Options)) (*s3.DeleteObjectsOutput, error)
}

// Purged is what PurgeAddon deleted.
type Purged struct {
	Objects int   `json:"objects"`
	Bytes   int64 `json:"bytes"`
}

// PurgeAddon deletes cr's own archive: every generation LoadAddon would read
// and the top-level state files. A deleted same-name predecessor's
// generations are left alone.
func (s Store) PurgeAddon(ctx context.Context, project string, cr *kube.KusoAddon) (Purged, error) {
	var out Purged
	del, ok := s.Client.(s3Deleter)
	if !ok {
		return out, errors.New("backup storage client can't delete")
	}
	owns, err := s.ownsFrom(ctx, project, cr)
	if err != nil {
		return out, err
	}
	prefix := Prefix(project, cr.Name) + "/"
	var keys []string
	sizes := map[string]int64{}
	foreign := false
	if err := s.list(ctx, &s3.ListObjectsV2Input{Prefix: aws.String(prefix)}, func(page *s3.ListObjectsV2Output) bool {
		for _, o := range page.Contents {
			key := aws.ToString(o.Key)
			if gen, _, inDir := strings.Cut(strings.TrimPrefix(key, prefix), "/"); inDir {
				t, ok := GenerationStart(gen)
				if !ok || !owns(t) {
					foreign = true
					continue
				}
			}
			keys = append(keys, key)
			sizes[key] = aws.ToInt64(o.Size)
		}
		return true
	}); err != nil {
		return out, err
	}
	for len(keys) > 0 {
		batch := keys[:min(len(keys), 1000)]
		keys = keys[len(batch):]
		ids := make([]s3types.ObjectIdentifier, 0, len(batch))
		for _, k := range batch {
			// The state files describe whichever addon wrote them last.
			if foreign && !strings.Contains(strings.TrimPrefix(k, prefix), "/") {
				continue
			}
			ids = append(ids, s3types.ObjectIdentifier{Key: aws.String(k)})
		}
		if len(ids) == 0 {
			continue
		}
		res, err := del.DeleteObjects(ctx, &s3.DeleteObjectsInput{Bucket: aws.String(s.Bucket), Delete: &s3types.Delete{Objects: ids, Quiet: aws.Bool(false)}})
		if err != nil {
			return out, fmt.Errorf("delete recovery archive: %w", err)
		}
		for _, d := range res.Deleted {
			out.Objects++
			out.Bytes += sizes[aws.ToString(d.Key)]
		}
		if n := len(res.Errors); n > 0 {
			e := res.Errors[0]
			return out, fmt.Errorf("the bucket refused to delete %d objects (%s: %s)", n, aws.ToString(e.Code), aws.ToString(e.Message))
		}
	}
	return out, nil
}
