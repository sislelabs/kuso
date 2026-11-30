package clusterstate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"kuso/server/internal/kube"
)

// BackupSecret configures the control-plane backup: the same Secret the
// kuso-postgres-backup CronJob reads, so the archive lands next to the dump.
const BackupSecret = "kuso-postgres-backup"

// LastRunAnnotation, on the kuso-server Deployment, records LastRun.
const LastRunAnnotation = "kuso.sislelabs.com/cluster-state-archive"

const (
	archiveEvery = 20 * time.Hour
	tickEvery    = time.Hour
)

// LastRun is how archiving is going.
type LastRun struct {
	// At is the last success.
	At    string `json:"at,omitempty"`
	Bytes int    `json:"bytes,omitempty"`
	// Error of the last attempt, "" when it succeeded.
	Error string `json:"error,omitempty"`
}

// ErrNotConfigured: the control-plane backup isn't set up.
var ErrNotConfigured = errors.New("control-plane backup is not configured")

// Archiver uploads a sealed archive once a day. Runs on the leader.
type Archiver struct {
	Kube      *kube.Client
	Namespace string
	Logger    *slog.Logger
	// put is replaced in tests.
	put func(ctx context.Context, cfg s3Config, key string, body []byte) error
}

type s3Config struct{ bucket, prefix, endpoint, region, accessKey, secretKey string }

// Run archives on start when due, then hourly checks.
func (a *Archiver) Run(ctx context.Context) {
	t := time.NewTimer(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		a.tick(ctx, time.Now())
		t.Reset(tickEvery)
	}
}

func (a *Archiver) tick(ctx context.Context, now time.Time) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	last, err := ReadLastRun(ctx, a.Kube, a.Namespace)
	if err != nil {
		a.Logger.Warn("cluster state archive: read last run", "err", err)
		return
	}
	if t, err := time.Parse(time.RFC3339, last.At); err == nil && last.Error == "" && now.Sub(t) < archiveEvery {
		return
	}
	n, err := a.archive(ctx, now)
	if errors.Is(err, ErrNotConfigured) {
		return
	}
	next := LastRun{At: last.At, Bytes: last.Bytes}
	if err != nil {
		next.Error = err.Error()
		a.Logger.Warn("cluster state archive failed (will retry)", "err", err)
	} else {
		next = LastRun{At: now.UTC().Format(time.RFC3339), Bytes: n}
		a.Logger.Info("cluster state archived", "bytes", n)
	}
	raw, _ := json.Marshal(next)
	patch, _ := json.Marshal(map[string]any{"metadata": map[string]any{"annotations": map[string]string{LastRunAnnotation: string(raw)}}})
	if _, err := a.Kube.Clientset.AppsV1().Deployments(a.Namespace).Patch(ctx, "kuso-server", types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
		a.Logger.Warn("cluster state archive: record run", "err", err)
	}
}

// ReadLastRun is zero when nothing ran yet.
func ReadLastRun(ctx context.Context, kc *kube.Client, ns string) (LastRun, error) {
	var l LastRun
	d, err := kc.Clientset.AppsV1().Deployments(ns).Get(ctx, "kuso-server", metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return l, nil
	}
	if err != nil {
		return l, fmt.Errorf("read kuso-server: %w", err)
	}
	_ = json.Unmarshal([]byte(d.Annotations[LastRunAnnotation]), &l)
	return l, nil
}

func (a *Archiver) archive(ctx context.Context, now time.Time) (int, error) {
	cfg, err := a.config(ctx)
	if err != nil {
		return 0, err
	}
	key, err := kube.ControlPlaneBackupKey(ctx, a.Kube.Clientset, a.Namespace)
	if err != nil {
		return 0, err
	}
	if key == "" {
		return 0, fmt.Errorf("the %s Secret is missing; refusing to upload Secrets unencrypted", kube.ControlPlaneBackupKeySecret)
	}
	arch, err := Collect(ctx, a.Kube, a.Namespace)
	if err != nil {
		return 0, err
	}
	sealed, err := Seal(arch, key)
	if err != nil {
		return 0, err
	}
	put := a.put
	if put == nil {
		put = putS3
	}
	// Same rotating slots as the database dump.
	utc := now.UTC()
	dow := int(utc.Weekday())
	if dow == 0 {
		dow = 7
	}
	slots := []string{fmt.Sprintf("daily/%02d", utc.Day()), fmt.Sprintf("weekly/%d", dow)}
	if utc.Day() == 1 {
		slots = append(slots, fmt.Sprintf("monthly/%02d", int(utc.Month())))
	}
	for _, s := range slots {
		if err := put(ctx, cfg, cfg.prefix+"/state/"+s+".json.gz.enc", sealed); err != nil {
			return 0, fmt.Errorf("upload: %w", err)
		}
	}
	return len(sealed), nil
}

func (a *Archiver) config(ctx context.Context) (s3Config, error) {
	sec, err := a.Kube.Clientset.CoreV1().Secrets(a.Namespace).Get(ctx, BackupSecret, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return s3Config{}, ErrNotConfigured
	}
	if err != nil {
		return s3Config{}, fmt.Errorf("read %s: %w", BackupSecret, err)
	}
	get := func(k string) string { return strings.TrimSpace(string(sec.Data[k])) }
	c := s3Config{bucket: get("KUSO_BACKUP_BUCKET"), prefix: strings.Trim(get("KUSO_BACKUP_PREFIX"), "/"), endpoint: get("KUSO_BACKUP_ENDPOINT"),
		region: get("AWS_DEFAULT_REGION"), accessKey: get("AWS_ACCESS_KEY_ID"), secretKey: get("AWS_SECRET_ACCESS_KEY")}
	if c.bucket == "" || c.endpoint == "" || c.accessKey == "" || c.secretKey == "" {
		return c, fmt.Errorf("the %s Secret is incomplete", BackupSecret)
	}
	if c.prefix == "" {
		c.prefix = "kuso-postgres"
	}
	if c.region == "" {
		c.region = "us-east-1"
	}
	return c, nil
}

// putS3 uses a plain client: unlike the backup settings, this Secret is
// only ever written with kubectl, and the CronJob dials the same endpoint.
func putS3(ctx context.Context, c s3Config, key string, body []byte) error {
	cfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(c.region),
		awsconfig.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(c.accessKey, c.secretKey, "")),
		awsconfig.WithHTTPClient(&http.Client{Timeout: 2 * time.Minute}))
	if err != nil {
		return err
	}
	cli := s3.NewFromConfig(cfg, func(o *s3.Options) {
		o.BaseEndpoint = aws.String(c.endpoint)
		o.UsePathStyle = true
		// Hetzner and B2 reject the SDK's default checksum headers.
		o.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
		o.ResponseChecksumValidation = aws.ResponseChecksumValidationWhenRequired
	})
	_, err = cli.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(c.bucket), Key: aws.String(key),
		Body: bytes.NewReader(body), ContentLength: aws.Int64(int64(len(body)))})
	return err
}
