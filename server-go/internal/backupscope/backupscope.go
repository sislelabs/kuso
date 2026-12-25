// Package backupscope gives each project a backup key limited to its own
// <project>/ prefix (ISO-2). The instance key reaches every project's
// dumps; kuso asks the storage's STS for a temporary key with a session
// policy for one project, proves it can't reach outside that prefix, and
// renews it before it expires. Storage without an STS (Cloudflare R2,
// Hetzner) keeps the instance key and the health page says so.
package backupscope

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	ststypes "github.com/aws/aws-sdk-go-v2/service/sts/types"

	"kuso/server/internal/httpx"
	"kuso/server/internal/kube"
	"kuso/server/internal/s3compat"
)

// ErrUnsupported: the storage can't hand out a key limited to a prefix.
var ErrUnsupported = errors.New("the backup storage can't issue prefix-limited keys")

// Settings is the instance backup storage (kuso-backup-s3).
type Settings struct {
	Endpoint, Region, Bucket, AccessKeyID, SecretAccessKey string
}

// SettingsOf reads Settings from the backup Secret's data.
func SettingsOf(data map[string][]byte) Settings {
	return Settings{
		Endpoint: string(data["endpoint"]), Region: string(data["region"]), Bucket: string(data["bucket"]),
		AccessKeyID: string(data["accessKeyId"]), SecretAccessKey: string(data["secretAccessKey"]),
	}
}

// Policy limits a key to project's prefix in each bucket: what a backup
// run, its retention prune and a restore need.
func Policy(buckets []string, project string) map[string]any {
	var list, objects []string
	for _, b := range buckets {
		list = append(list, "arn:aws:s3:::"+b)
		objects = append(objects, "arn:aws:s3:::"+b+"/"+project+"/*")
	}
	return map[string]any{
		"Version": "2012-10-17",
		"Statement": []map[string]any{
			{
				"Effect":    "Allow",
				"Action":    []string{"s3:ListBucket"},
				"Resource":  list,
				"Condition": map[string]any{"StringLike": map[string]any{"s3:prefix": []string{project + "/*"}}},
			},
			{
				"Effect":   "Allow",
				"Action":   []string{"s3:GetObject", "s3:PutObject", "s3:DeleteObject", "s3:AbortMultipartUpload", "s3:ListMultipartUploadParts"},
				"Resource": objects,
			},
		},
	}
}

// Probe is the S3 surface Verify needs.
type Probe interface {
	PutObject(ctx context.Context, in *s3.PutObjectInput, opts ...func(*s3.Options)) (*s3.PutObjectOutput, error)
	DeleteObject(ctx context.Context, in *s3.DeleteObjectInput, opts ...func(*s3.Options)) (*s3.DeleteObjectOutput, error)
	ListObjectsV2(ctx context.Context, in *s3.ListObjectsV2Input, opts ...func(*s3.Options)) (*s3.ListObjectsV2Output, error)
}

// Verify proves a project key can do what a backup run does under
// <project>/ (write, list, delete) and cannot write or list outside it.
// A key that reaches the whole bucket would only rename the shared
// credential's problem.
func Verify(ctx context.Context, cli Probe, bucket, project string) error {
	in := project + "/.kuso-credential-check"
	if _, err := cli.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(bucket), Key: aws.String(in), Body: strings.NewReader("ok")}); err != nil {
		return fmt.Errorf("cannot write under %s/: %w", project, err)
	}
	if _, err := cli.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String(bucket), Prefix: aws.String(project + "/"), MaxKeys: aws.Int32(1)}); err != nil {
		return fmt.Errorf("cannot list under %s/: %w", project, err)
	}
	if _, err := cli.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(bucket), Key: aws.String(in)}); err != nil {
		return fmt.Errorf("cannot delete under %s/ (retention pruning needs it): %w", project, err)
	}
	out := ".kuso-scope-check-" + project
	if _, err := cli.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(bucket), Key: aws.String(out), Body: strings.NewReader("x")}); err == nil {
		_, _ = cli.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(bucket), Key: aws.String(out)})
		return fmt.Errorf("the key can write outside %s/; limit it to that prefix (see the policy endpoint)", project)
	}
	if _, err := cli.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String(bucket), MaxKeys: aws.Int32(1)}); err == nil {
		return fmt.Errorf("the key can list the whole bucket; limit listing to the %s/ prefix (see the policy endpoint)", project)
	}
	return nil
}

// NewS3Client builds an S3 client for an admin-supplied endpoint. hc nil
// dials through the SSRF-safe client: the endpoint is admin-supplied and a
// hostname may resolve to a private or metadata address.
func NewS3Client(ctx context.Context, hc *http.Client, endpoint, region, akid, skey, token string) (*s3.Client, error) {
	if region == "" {
		region = "auto"
	}
	if hc == nil {
		hc = httpx.SSRFSafeClient(0)
	}
	cfg, err := awsconfig.LoadDefaultConfig(ctx,
		awsconfig.WithRegion(region),
		awsconfig.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(akid, skey, token)),
		awsconfig.WithHTTPClient(hc),
	)
	if err != nil {
		return nil, err
	}
	return s3.NewFromConfig(cfg, func(o *s3.Options) {
		if endpoint != "" {
			o.BaseEndpoint = aws.String(endpoint)
			o.UsePathStyle = true // Most S3-compatible stores need this
		}
	}, s3compat.Checksums), nil
}

// ScopeOf is what a key for project in buckets is minted against: a key
// minted for other settings or buckets is minted again.
func ScopeOf(s Settings, buckets []string) string {
	h := sha256.Sum256([]byte(strings.Join([]string{s.Endpoint, s.Region, s.AccessKeyID, strings.Join(buckets, ",")}, "\n")))
	return hex.EncodeToString(h[:8])
}

// Minter asks the storage's STS for a prefix-limited key.
type Minter struct {
	// HTTPClient nil dials through the SSRF-safe client.
	HTTPClient *http.Client
	Now        func() time.Time
}

const (
	// awsFederationDuration is GetFederationToken's maximum.
	awsFederationDuration = 36 * time.Hour
	// stsDuration is asked of other STSes (MinIO allows up to a year).
	stsDuration = 7 * 24 * time.Hour
)

// Mint returns a key for project's prefix in buckets, verified against
// every bucket. ErrUnsupported when the storage has no STS that limits it.
func (m Minter) Mint(ctx context.Context, s Settings, project string, buckets []string) (kube.MintedBackupCredential, error) {
	policy, err := json.Marshal(Policy(buckets, project))
	if err != nil {
		return kube.MintedBackupCredential{}, err
	}
	hc := m.HTTPClient
	if hc == nil {
		hc = httpx.SSRFSafeClient(0)
	}
	region := s.Region
	if region == "" || region == "auto" {
		region = "us-east-1"
	}
	opts := sts.Options{
		Region:      region,
		Credentials: credentials.NewStaticCredentialsProvider(s.AccessKeyID, s.SecretAccessKey, ""),
		HTTPClient:  hc,
	}
	onAWS := isAWS(s.Endpoint)
	if !onAWS {
		opts.BaseEndpoint = &s.Endpoint
	}
	cli := sts.New(opts)
	name := "kuso-" + project
	var c *stsKey
	if onAWS {
		if len(name) > 32 {
			name = name[:32]
		}
		out, err := cli.GetFederationToken(ctx, &sts.GetFederationTokenInput{
			Name: &name, Policy: ptr(string(policy)), DurationSeconds: ptr(int32(awsFederationDuration / time.Second)),
		})
		if err != nil {
			return kube.MintedBackupCredential{}, fmt.Errorf("%w: sts GetFederationToken: %v", ErrUnsupported, err)
		}
		c = fromSTS(out.Credentials)
	} else {
		out, err := cli.AssumeRole(ctx, &sts.AssumeRoleInput{
			// MinIO ignores the role; it limits the caller's own key.
			RoleArn: ptr("arn:aws:iam::000000000000:role/kuso-backup"), RoleSessionName: &name,
			Policy: ptr(string(policy)), DurationSeconds: ptr(int32(stsDuration / time.Second)),
		})
		if err != nil {
			return kube.MintedBackupCredential{}, fmt.Errorf("%w: sts AssumeRole: %v", ErrUnsupported, err)
		}
		c = fromSTS(out.Credentials)
	}
	if c == nil || c.ak == "" || c.sk == "" {
		return kube.MintedBackupCredential{}, fmt.Errorf("%w: the STS answered without a key", ErrUnsupported)
	}
	s3c, err := NewS3Client(ctx, hc, s.Endpoint, s.Region, c.ak, c.sk, c.token)
	if err != nil {
		return kube.MintedBackupCredential{}, err
	}
	for _, b := range buckets {
		if err := Verify(ctx, s3c, b, project); err != nil {
			return kube.MintedBackupCredential{}, fmt.Errorf("%w: bucket %s: %v", ErrUnsupported, b, err)
		}
	}
	now := time.Now
	if m.Now != nil {
		now = m.Now
	}
	return kube.MintedBackupCredential{
		AccessKeyID: c.ak, SecretAccessKey: c.sk, SessionToken: c.token,
		Issued: now().UTC(), Expires: c.expires, Scope: ScopeOf(s, buckets),
	}, nil
}

// isAWS: AWS's own endpoints (or none, which the SDK resolves to AWS).
func isAWS(endpoint string) bool {
	if endpoint == "" {
		return true
	}
	u, err := url.Parse(endpoint)
	return err == nil && (u.Hostname() == "amazonaws.com" || strings.HasSuffix(u.Hostname(), ".amazonaws.com"))
}

type stsKey struct {
	ak, sk, token string
	expires       time.Time
}

func fromSTS(c *ststypes.Credentials) *stsKey {
	if c == nil {
		return nil
	}
	out := &stsKey{ak: aws.ToString(c.AccessKeyId), sk: aws.ToString(c.SecretAccessKey), token: aws.ToString(c.SessionToken)}
	if c.Expiration != nil {
		out.expires = c.Expiration.UTC()
	}
	return out
}

func ptr[T any](v T) *T { return &v }
