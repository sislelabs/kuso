package drains

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"kuso/server/internal/httpx"
)

// RetryPolicy bounds delivery retries: Attempts total tries, sleeping
// Base, 2×Base, … capped at Max between them.
type RetryPolicy struct {
	Attempts int
	Base     time.Duration
	Max      time.Duration
}

// DefaultRetry gives an upstream ~15s to recover before the batch is
// dropped. Longer would only let the buffer behind it overflow.
var DefaultRetry = RetryPolicy{Attempts: 4, Base: time.Second, Max: 8 * time.Second}

// maxBody keeps a request under the 1 MB many log services take.
const maxBody = 900 << 10

// Deliverer ships one batch to one drain. lost is how many of the lines
// didn't arrive; err says why.
type Deliverer interface {
	Deliver(ctx context.Context, d Drain, lines []Line) (lost int, err error)
}

// Sender is the HTTP Deliverer. Drain URLs are admin-supplied, so the
// default client is the SSRF-safe no-redirect client notify uses.
type Sender struct {
	Client *http.Client
	Retry  RetryPolicy
}

// NewSender returns a Sender on the SSRF-safe client.
func NewSender() *Sender {
	return &Sender{Client: httpx.SSRFSafeNoRedirectClient(15 * time.Second), Retry: DefaultRetry}
}

// upstreamError is a non-2xx response.
type upstreamError struct {
	status int
	body   string
}

func (e *upstreamError) Error() string {
	return fmt.Sprintf("upstream %d: %s", e.status, e.body)
}

// rejectedError is an OTLP "partial success": a 2xx for a request whose
// records weren't all taken. Sending it again would double the others.
type rejectedError struct {
	records int
	message string
}

func (e *rejectedError) Error() string {
	return fmt.Sprintf("upstream rejected %d records: %s", e.records, e.message)
}

func retryable(err error) bool {
	var re *rejectedError
	if errors.As(err, &re) {
		return false
	}
	ue, ok := err.(*upstreamError)
	if !ok {
		// Transport errors (refused, timeout, reset) are transient —
		// except SSRF refusals, which will never succeed.
		return !strings.Contains(err.Error(), "httpx: refusing")
	}
	return ue.status == http.StatusTooManyRequests || ue.status >= 500
}

// Deliver encodes lines and POSTs them, in several requests when they are
// too big for one, retrying transient failures.
func (s *Sender) Deliver(ctx context.Context, d Drain, lines []Line) (lost int, err error) {
	body, err := Encode(d.Type, lines)
	if err != nil {
		return len(lines), err
	}
	if len(lines) == 1 || len(body) <= maxBody {
		err = s.postRetrying(ctx, d, body)
		if err == nil {
			return 0, nil
		}
		var re *rejectedError
		if errors.As(err, &re) {
			return min(re.records, len(lines)), err
		}
		var ue *upstreamError
		if len(lines) == 1 || !errors.As(err, &ue) || ue.status != http.StatusRequestEntityTooLarge {
			return len(lines), err
		}
	}
	half := len(lines) / 2
	lost, err = s.Deliver(ctx, d, lines[:half])
	var ue *upstreamError
	var re *rejectedError
	tooLarge := errors.As(err, &ue) && ue.status == http.StatusRequestEntityTooLarge
	if err != nil && !tooLarge && !errors.As(err, &re) {
		// The upstream is down or refuses the drain, not these lines.
		return lost + len(lines) - half, err
	}
	lost2, err2 := s.Deliver(ctx, d, lines[half:])
	return lost + lost2, cmp.Or(err, err2)
}

func (s *Sender) postRetrying(ctx context.Context, d Drain, body []byte) error {
	attempts := s.Retry.Attempts
	if attempts < 1 {
		attempts = 1
	}
	wait := s.Retry.Base
	for i := 1; ; i++ {
		_, err := s.post(ctx, d, body)
		if err == nil || i >= attempts || !retryable(err) {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(wait):
		}
		wait *= 2
		if s.Retry.Max > 0 && wait > s.Retry.Max {
			wait = s.Retry.Max
		}
	}
}

// Test sends one sample line, once, and returns the upstream status.
func (s *Sender) Test(ctx context.Context, d Drain) (int, error) {
	now := time.Now().UTC()
	body, err := Encode(d.Type, []Line{{
		Ts: now, Observed: now, Project: "kuso", Service: "drain-test", Env: "kuso-drain-test", EnvKind: "test",
		Pod: "kuso-server", Line: "kuso drain test: if you can read this, the drain " + d.Name + " works",
	}})
	if err != nil {
		return 0, err
	}
	return s.post(ctx, d, body)
}

func (s *Sender) post(ctx context.Context, d Drain, body []byte) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, Endpoint(d.Type, d.URL), bytes.NewReader(body))
	if err != nil {
		return 0, fmt.Errorf("build request: %w", httpx.WithoutURL(err))
	}
	for k, v := range d.Headers {
		req.Header.Set(k, v)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "kuso-server")
	if d.Secret != "" {
		mac := hmac.New(sha256.New, []byte(d.Secret))
		mac.Write(body)
		sig := hex.EncodeToString(mac.Sum(nil))
		req.Header.Set("X-Hub-Signature-256", "sha256="+sig)
		req.Header.Set("X-Kuso-Signature", sig)
		ts := strconv.FormatInt(time.Now().Unix(), 10)
		req.Header.Set("X-Kuso-Timestamp", ts)
		// The two headers above sign the body only, so a captured batch
		// replays under any timestamp. V2 binds the timestamp; the old
		// ones stay for receivers already verifying them.
		tsMac := hmac.New(sha256.New, []byte(d.Secret))
		tsMac.Write([]byte(ts + "."))
		tsMac.Write(body)
		req.Header.Set("X-Kuso-Signature-V2", hex.EncodeToString(tsMac.Sum(nil)))
	}
	resp, err := s.Client.Do(req)
	if err != nil {
		return 0, fmt.Errorf("post: %w", httpx.WithoutURL(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		return resp.StatusCode, &upstreamError{status: resp.StatusCode, body: httpx.HideURL(strings.TrimSpace(string(snippet)), d.URL)}
	}
	reply, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if d.Type == TypeOTLP {
		if err := otlpRejected(reply); err != nil {
			return resp.StatusCode, err
		}
	}
	return resp.StatusCode, nil
}

// otlpRejected reads an OTLP export response. A reply that isn't one says
// nothing.
func otlpRejected(reply []byte) error {
	var r struct {
		PartialSuccess struct {
			// An int64, which protobuf's JSON writes as a string.
			RejectedLogRecords json.RawMessage `json:"rejectedLogRecords"`
			ErrorMessage       string          `json:"errorMessage"`
		} `json:"partialSuccess"`
	}
	if json.Unmarshal(reply, &r) != nil {
		return nil
	}
	n, err := strconv.Atoi(strings.Trim(string(r.PartialSuccess.RejectedLogRecords), `"`))
	if err != nil || n <= 0 {
		return nil
	}
	msg := r.PartialSuccess.ErrorMessage
	return &rejectedError{records: n, message: strings.ToValidUTF8(msg[:min(len(msg), 256)], "")}
}
