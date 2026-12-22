package verdict

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"kuso/server/internal/kube"
	"kuso/server/internal/uptime"
)

const (
	checkTimeoutDefault = 5 * time.Second
	checkBodyMax        = 64 << 10
	checkUserAgent      = "kuso-deploy-check/1"
)

// Checker runs verify checks against an environment's in-cluster Service.
type Checker struct {
	// Do sends a request; nil uses a client that never follows a
	// redirect (an answer, and following it could leave the cluster).
	Do func(*http.Request) (*http.Response, error)
}

var checkClient = &http.Client{
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	Transport: &http.Transport{
		DisableKeepAlives: true,
		Proxy:             nil,
		DialContext:       (&net.Dialer{Timeout: 2 * time.Second}).DialContext,
	},
}

// Run checks every one of checks against env in namespace, side by side.
func (c Checker) Run(ctx context.Context, namespace, env string, checks []kube.KusoVerifyCheck) []CheckResult {
	out := make([]CheckResult, len(checks))
	var wg sync.WaitGroup
	for i, ch := range checks {
		wg.Go(func() { out[i] = c.one(ctx, uptime.TargetURL(namespace, env, ch.Path), ch) })
	}
	wg.Wait()
	return out
}

func (c Checker) one(ctx context.Context, target string, ch kube.KusoVerifyCheck) CheckResult {
	res := CheckResult{Path: ch.Path, Expect: ch.Status, Contains: ch.Contains}
	if res.Expect == 0 {
		res.Expect = http.StatusOK
	}
	timeout := checkTimeoutDefault
	if ch.TimeoutSeconds > 0 {
		timeout = time.Duration(ch.TimeoutSeconds) * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		res.Error = "bad check path"
		return res
	}
	req.Header.Set("User-Agent", checkUserAgent)
	do := c.Do
	if do == nil {
		do = checkClient.Do
	}
	start := time.Now()
	resp, err := do(req)
	res.LatencyMs = time.Since(start).Milliseconds()
	if err != nil {
		res.Error = describeCheckError(err, timeout)
		return res
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, checkBodyMax))
	res.Status = resp.StatusCode
	res.OK = res.Status == res.Expect && (ch.Contains == "" || bytes.Contains(body, []byte(ch.Contains)))
	return res
}

func describeCheckError(err error, timeout time.Duration) string {
	var ne net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) {
		return fmt.Sprintf("timed out after %s", timeout)
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "connection refused"):
		return "connection refused"
	case strings.Contains(msg, "no such host"):
		return "the environment's service isn't in DNS"
	case strings.Contains(msg, "connection reset"), strings.Contains(msg, "EOF"):
		return "connection closed without an answer"
	}
	return "connection failed"
}
