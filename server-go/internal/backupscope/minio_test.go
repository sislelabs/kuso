package backupscope

import (
	"context"
	"errors"
	"net/http"
	"os"
	"testing"
	"time"
)

// Against a real MinIO: KUSO_TEST_MINIO_ENDPOINT=http://127.0.0.1:9000 with
// bucket "backups" and a readwrite key in KUSO_TEST_MINIO_KEY/_SECRET.
func TestMintAgainstMinIO(t *testing.T) {
	endpoint := os.Getenv("KUSO_TEST_MINIO_ENDPOINT")
	if endpoint == "" {
		t.Skip("KUSO_TEST_MINIO_ENDPOINT not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s := Settings{Endpoint: endpoint, Region: "us-east-1", Bucket: "backups",
		AccessKeyID: os.Getenv("KUSO_TEST_MINIO_KEY"), SecretAccessKey: os.Getenv("KUSO_TEST_MINIO_SECRET")}
	shared, err := NewS3Client(ctx, http.DefaultClient, s.Endpoint, s.Region, s.AccessKeyID, s.SecretAccessKey, "")
	if err != nil {
		t.Fatal(err)
	}
	if Verify(ctx, shared, s.Bucket, "alpha") == nil {
		t.Fatal("the instance key passed as prefix-limited; the probe proves nothing")
	}
	cred, err := Minter{HTTPClient: http.DefaultClient}.Mint(ctx, s, "alpha", []string{"backups"})
	if err != nil {
		t.Fatalf("mint: %v", err)
	}
	if cred.SessionToken == "" || !cred.Expires.After(time.Now().Add(24*time.Hour)) {
		t.Errorf("credential %+v", cred)
	}
	cli, err := NewS3Client(ctx, http.DefaultClient, s.Endpoint, s.Region, cred.AccessKeyID, cred.SecretAccessKey, cred.SessionToken)
	if err != nil {
		t.Fatal(err)
	}
	if err := Verify(ctx, cli, s.Bucket, "alpha"); err != nil {
		t.Errorf("the minted key isn't limited to alpha/: %v", err)
	}
	if Verify(ctx, cli, s.Bucket, "beta") == nil {
		t.Error("alpha's key reaches beta/")
	}
	root := Settings{Endpoint: endpoint, Region: "us-east-1", Bucket: "backups", AccessKeyID: "nobody", SecretAccessKey: "wrongsecret1"}
	if _, err := (Minter{HTTPClient: http.DefaultClient}).Mint(ctx, root, "alpha", []string{"backups"}); !errors.Is(err, ErrUnsupported) {
		t.Errorf("a key the STS refuses: %v, want ErrUnsupported", err)
	}
}
