package registrybackup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/backup"
	"kuso/server/internal/backupscope"
	"kuso/server/internal/kube"
)

// partSize is held in memory while a layer is copied. S3 takes at most
// 10,000 parts, so the largest layer is 160 GB.
const partSize = 16 << 20

// S3Bucket is Bucket over the instance's backup settings.
type S3Bucket struct {
	Client *s3.Client
	Name   string
}

// OpenBucket reads the backup settings, ErrNotConfigured without them.
func OpenBucket(ctx context.Context, kc *kube.Client, ns string) (*S3Bucket, error) {
	sec, err := kc.Clientset.CoreV1().Secrets(ns).Get(ctx, kube.BackupSecretName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, ErrNotConfigured
	}
	if err != nil {
		return nil, fmt.Errorf("read backup settings: %w", err)
	}
	get := func(k string) string { return string(sec.Data[k]) }
	if get("bucket") == "" {
		return nil, ErrNotConfigured
	}
	cli, err := backupscope.NewS3Client(ctx, nil, get("endpoint"), get("region"), get("accessKeyId"), get("secretAccessKey"), "")
	if err != nil {
		return nil, fmt.Errorf("backup storage client: %w", err)
	}
	return &S3Bucket{Client: cli, Name: get("bucket")}, nil
}

func (b *S3Bucket) List(ctx context.Context, prefix string) (map[string]Object, error) {
	out := map[string]Object{}
	pages := s3.NewListObjectsV2Paginator(b.Client, &s3.ListObjectsV2Input{Bucket: aws.String(b.Name), Prefix: aws.String(prefix)})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("list %s in the backup bucket: %w", prefix, err)
		}
		for _, o := range page.Contents {
			out[aws.ToString(o.Key)] = Object{Size: aws.ToInt64(o.Size), Modified: aws.ToTime(o.LastModified)}
		}
	}
	return out, nil
}

func (b *S3Bucket) Children(ctx context.Context, prefix, skip string) ([]string, error) {
	out := []string{}
	pages := s3.NewListObjectsV2Paginator(b.Client, &s3.ListObjectsV2Input{Bucket: aws.String(b.Name), Prefix: aws.String(prefix), Delimiter: aws.String("/")})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("list %s in the backup bucket: %w", prefix, err)
		}
		for _, p := range page.CommonPrefixes {
			if dir := aws.ToString(p.Prefix); dir != skip {
				out = append(out, strings.TrimSuffix(strings.TrimPrefix(dir, prefix), "/"))
			}
		}
	}
	return out, nil
}

func (b *S3Bucket) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	res, err := b.Client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(b.Name), Key: aws.String(key)})
	if err != nil {
		var gone *types.NoSuchKey
		if errors.As(err, &gone) {
			return nil, fmt.Errorf("%s is not in the backup bucket", key)
		}
		return nil, fmt.Errorf("get %s: %w", key, err)
	}
	return res.Body, nil
}

func (b *S3Bucket) Delete(ctx context.Context, keys []string) error {
	for len(keys) > 0 {
		n := min(len(keys), 1000)
		ids := make([]types.ObjectIdentifier, n)
		for i, k := range keys[:n] {
			ids[i] = types.ObjectIdentifier{Key: aws.String(k)}
		}
		keys = keys[n:]
		res, err := b.Client.DeleteObjects(ctx, &s3.DeleteObjectsInput{Bucket: aws.String(b.Name), Delete: &types.Delete{Objects: ids, Quiet: aws.Bool(true)}})
		if err != nil {
			return err
		}
		if len(res.Errors) > 0 {
			return fmt.Errorf("%s: %s", aws.ToString(res.Errors[0].Key), aws.ToString(res.Errors[0].Message))
		}
	}
	return nil
}

// Put uploads r in parts. The object appears only once all of r was read
// without an error.
func (b *S3Bucket) Put(ctx context.Context, key string, r io.Reader) error {
	buf := make([]byte, partSize)
	n, last, err := backup.ReadChunk(r, buf)
	if err != nil {
		return err
	}
	if last {
		_, err := b.Client.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(b.Name), Key: aws.String(key), Body: bytes.NewReader(buf[:n]), ContentLength: aws.Int64(int64(n))})
		return err
	}
	up, err := b.Client.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{Bucket: aws.String(b.Name), Key: aws.String(key)})
	if err != nil {
		return fmt.Errorf("start upload: %w", err)
	}
	if err := b.parts(ctx, key, up.UploadId, buf, r); err != nil {
		actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		_, _ = b.Client.AbortMultipartUpload(actx, &s3.AbortMultipartUploadInput{Bucket: aws.String(b.Name), Key: aws.String(key), UploadId: up.UploadId})
		return err
	}
	return nil
}

func (b *S3Bucket) parts(ctx context.Context, key string, id *string, buf []byte, r io.Reader) error {
	var done []types.CompletedPart
	n := len(buf)
	for last := false; n > 0; {
		num := aws.Int32(int32(len(done) + 1))
		res, err := b.Client.UploadPart(ctx, &s3.UploadPartInput{Bucket: aws.String(b.Name), Key: aws.String(key), UploadId: id, PartNumber: num,
			Body: bytes.NewReader(buf[:n]), ContentLength: aws.Int64(int64(n))})
		if err != nil {
			return fmt.Errorf("upload part %d: %w", *num, err)
		}
		done = append(done, types.CompletedPart{ETag: res.ETag, PartNumber: num})
		if last {
			break
		}
		if n, last, err = backup.ReadChunk(r, buf); err != nil {
			return err
		}
	}
	_, err := b.Client.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{Bucket: aws.String(b.Name), Key: aws.String(key), UploadId: id,
		MultipartUpload: &types.CompletedMultipartUpload{Parts: done}})
	if err != nil {
		return fmt.Errorf("finish upload: %w", err)
	}
	return nil
}
