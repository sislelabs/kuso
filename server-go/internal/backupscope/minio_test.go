package backupscope

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

const testMinIOImage = "pgsty/minio:RELEASE.2026-08-04T00-00-00Z"

// minIO returns the endpoint of a MinIO with bucket "backups" and a
// readwrite key that isn't root (STS refuses root). KUSO_TEST_MINIO_ENDPOINT
// with KUSO_TEST_MINIO_KEY/_SECRET names one; otherwise, under
// KUSO_TEST_DOCKER=1, a container is started.
func minIO(t *testing.T) (endpoint, key, secret string) {
	t.Helper()
	if e := os.Getenv("KUSO_TEST_MINIO_ENDPOINT"); e != "" {
		return e, os.Getenv("KUSO_TEST_MINIO_KEY"), os.Getenv("KUSO_TEST_MINIO_SECRET")
	}
	if os.Getenv("KUSO_TEST_DOCKER") == "" {
		t.Skip("docker-backed test: set KUSO_TEST_DOCKER=1 (make test-docker) or KUSO_TEST_MINIO_ENDPOINT to run it")
	}
	docker, err := exec.LookPath("docker")
	if err != nil {
		t.Fatal("KUSO_TEST_DOCKER is set but docker is not on PATH")
	}
	run := func(args ...string) (string, error) {
		out, err := exec.Command(docker, args...).CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	name := fmt.Sprintf("kuso-sts-%d", rand.Int64())
	t.Cleanup(func() { _, _ = run("rm", "-fv", name) })
	if out, err := run("run", "-d", "--name", name, "-p", "127.0.0.1::9000",
		"-e", "MINIO_ROOT_USER=rootuser", "-e", "MINIO_ROOT_PASSWORD=rootpassword", testMinIOImage, "server", "/data"); err != nil {
		t.Fatalf("start minio: %v\n%s", err, out)
	}
	setup := `for i in $(seq 1 60); do mc alias set l http://127.0.0.1:9000 rootuser rootpassword >/dev/null 2>&1 && break; sleep 0.5; done
mc mb l/backups && mc admin user add l kusotest kusotestsecret && mc admin policy attach l readwrite --user kusotest`
	if out, err := run("exec", name, "sh", "-c", setup); err != nil {
		t.Fatalf("set up minio: %v\n%s", err, out)
	}
	addr, err := run("port", name, "9000/tcp")
	if err != nil {
		t.Fatalf("docker port: %v\n%s", err, addr)
	}
	return "http://" + strings.Split(addr, "\n")[0], "kusotest", "kusotestsecret"
}

func TestMintAgainstMinIO_Docker(t *testing.T) {
	endpoint, key, secret := minIO(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s := Settings{Endpoint: endpoint, Region: "us-east-1", Bucket: "backups", AccessKeyID: key, SecretAccessKey: secret}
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
