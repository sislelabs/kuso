package s3compat

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

func TestNoChecksumHeadersReachTheStore(t *testing.T) {
	t.Parallel()
	seen := map[string]bool{}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		seen[r.Method] = true
		for k := range r.Header {
			if k = strings.ToLower(k); strings.HasPrefix(k, "x-amz-checksum") || k == "x-amz-sdk-checksum-algorithm" || k == "x-amz-trailer" {
				t.Errorf("%s %s sends %s", r.Method, r.URL, k)
			}
		}
		if r.Method == http.MethodPost { // DeleteObjects: AWS refuses it without a checksum
			sum := md5.Sum(body)
			if got := r.Header.Get("Content-MD5"); got != base64.StdEncoding.EncodeToString(sum[:]) {
				t.Errorf("Content-MD5 = %q", got)
			}
			if !strings.Contains(r.Header.Get("Authorization"), "content-md5") {
				t.Error("Content-MD5 is not signed")
			}
			_, _ = io.WriteString(w, `<DeleteResult><Deleted><Key>a</Key></Deleted></DeleteResult>`)
		}
	}))
	defer srv.Close()
	// The defaults a loaded AWS config gives a client.
	cli := s3.New(s3.Options{RequestChecksumCalculation: aws.RequestChecksumCalculationWhenSupported, ResponseChecksumValidation: aws.ResponseChecksumValidationWhenSupported,
		Region: "eu", BaseEndpoint: aws.String(srv.URL), UsePathStyle: true, HTTPClient: srv.Client(),
		Credentials: credentials.NewStaticCredentialsProvider("k", "s", "")}, Checksums)
	ctx := context.Background()
	if _, err := cli.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("b"), Key: aws.String("a"), Body: bytes.NewReader([]byte("dump"))}); err != nil {
		t.Error(err)
	}
	if _, err := cli.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("b"), Key: aws.String("a")}); err != nil {
		t.Error(err)
	}
	out, err := cli.DeleteObjects(ctx, &s3.DeleteObjectsInput{Bucket: aws.String("b"), Delete: &types.Delete{Objects: []types.ObjectIdentifier{{Key: aws.String("a")}}}})
	if err != nil || len(out.Deleted) != 1 {
		t.Errorf("DeleteObjects: %+v, %v", out, err)
	}
	if !seen[http.MethodPut] || !seen[http.MethodGet] || !seen[http.MethodPost] {
		t.Errorf("requests seen: %v", seen)
	}
}
