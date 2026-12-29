package drains

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func fastRetry() RetryPolicy {
	return RetryPolicy{Attempts: 4, Base: time.Millisecond, Max: 2 * time.Millisecond}
}

func TestSenderPostsHeadersAndSignature(t *testing.T) {
	t.Parallel()
	var gotPath, gotAuth, gotCT, gotSig string
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotAuth, gotCT = r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("Content-Type")
		gotSig = r.Header.Get("X-Kuso-Signature")
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	s := &Sender{Client: srv.Client(), Retry: fastRetry()}
	d := Drain{Type: TypeLoki, URL: srv.URL, Secret: "k", Headers: map[string]string{"Authorization": "Bearer t"}}
	if _, err := s.Deliver(context.Background(), d, sampleLines()); err != nil {
		t.Fatal(err)
	}
	if gotPath != "/loki/api/v1/push" || gotAuth != "Bearer t" || gotCT != "application/json" {
		t.Fatalf("path=%q auth=%q ct=%q", gotPath, gotAuth, gotCT)
	}
	mac := hmac.New(sha256.New, []byte("k"))
	mac.Write(gotBody)
	if want := hex.EncodeToString(mac.Sum(nil)); gotSig != want {
		t.Fatalf("signature %q, want HMAC of the exact body %q", gotSig, want)
	}
}

// LOOP-24: the body-only signature lets a captured batch be replayed with
// a fresh X-Kuso-Timestamp. X-Kuso-Signature-V2 binds the timestamp.
func TestSenderSignsTimestamp(t *testing.T) {
	t.Parallel()
	var ts, sig string
	var body []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ts, sig = r.Header.Get("X-Kuso-Timestamp"), r.Header.Get("X-Kuso-Signature-V2")
		body, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	s := &Sender{Client: srv.Client(), Retry: fastRetry()}
	if _, err := s.Deliver(context.Background(), Drain{Type: TypeHTTP, URL: srv.URL, Secret: "k"}, sampleLines()); err != nil {
		t.Fatal(err)
	}
	mac := hmac.New(sha256.New, []byte("k"))
	mac.Write([]byte(ts + "."))
	mac.Write(body)
	if want := hex.EncodeToString(mac.Sum(nil)); ts == "" || sig != want {
		t.Fatalf("X-Kuso-Signature-V2 = %q (ts %q), want HMAC(ts.body) %q", sig, ts, want)
	}
}

func TestSenderRetryPolicy(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name         string
		handle       func(n int32, w http.ResponseWriter)
		wantErr      bool
		wantErrParts []string
		wantAttempts int32
	}{
		{"RetriesTransientThenSucceeds", func(n int32, w http.ResponseWriter) {
			if n < 3 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.WriteHeader(http.StatusOK)
		}, false, nil, 3},
		// A 401 must not be retried, and the upstream body is surfaced.
		{"DoesNotRetryClientErrors", func(_ int32, w http.ResponseWriter) {
			http.Error(w, "bad token", http.StatusUnauthorized)
		}, true, []string{"401", "bad token"}, 1},
		{"RetriesTooManyRequests", func(_ int32, w http.ResponseWriter) {
			w.WriteHeader(http.StatusTooManyRequests)
		}, true, nil, 4},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var n atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				tc.handle(n.Add(1), w)
			}))
			defer srv.Close()
			s := &Sender{Client: srv.Client(), Retry: fastRetry()}
			_, err := s.Deliver(context.Background(), Drain{Type: TypeHTTP, URL: srv.URL}, sampleLines())
			if (err != nil) != tc.wantErr {
				t.Fatalf("err=%v, wantErr=%v", err, tc.wantErr)
			}
			for _, part := range tc.wantErrParts {
				if !strings.Contains(err.Error(), part) {
					t.Fatalf("err=%v, want containing %q", err, part)
				}
			}
			if n.Load() != tc.wantAttempts {
				t.Fatalf("attempts=%d want %d", n.Load(), tc.wantAttempts)
			}
		})
	}
}

func TestDefaultSenderRefusesPrivateTargets(t *testing.T) {
	t.Setenv("KUSO_ALLOW_PRIVATE_OUTBOUND", "")
	hit := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hit = true }))
	defer srv.Close()
	// srv.URL is 127.0.0.1 — Normalize would reject the literal, so
	// build the drain directly to prove the dialer itself refuses.
	s := NewSender()
	s.Retry = fastRetry()
	status, err := s.Test(context.Background(), Drain{Type: TypeHTTP, URL: srv.URL})
	if err == nil || !strings.Contains(err.Error(), "reserved") {
		t.Fatalf("status=%d err=%v, want SSRF refusal", status, err)
	}
	if hit {
		t.Fatal("request reached a loopback target")
	}
}

func TestSenderTestReportsUpstreamStatus(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()
	s := &Sender{Client: srv.Client(), Retry: fastRetry()}
	status, err := s.Test(context.Background(), Drain{Type: TypeOTLP, URL: srv.URL})
	if err != nil || status != http.StatusAccepted {
		t.Fatalf("status=%d err=%v", status, err)
	}
}

func manyLines(n, size int) []Line {
	out := make([]Line, n)
	for i := range out {
		out[i] = Line{Project: "p", Service: "web", Env: "e", Line: strconv.Itoa(i) + strings.Repeat("x", size)}
	}
	return out
}

func TestSenderSplitsWhatIsTooBigForOneRequest(t *testing.T) {
	t.Parallel()
	limit, refused := 1<<20, 0
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if len(body) > limit {
			refused++
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			return
		}
		var ls []httpLine
		_ = json.Unmarshal(body, &ls)
		for _, l := range ls {
			got = append(got, l.Line)
		}
	}))
	defer srv.Close()
	s := &Sender{Client: srv.Client(), Retry: fastRetry()}
	d := Drain{Type: TypeHTTP, URL: srv.URL}
	check := func(lines []Line, wantLost int) {
		t.Helper()
		got = nil
		lost, err := s.Deliver(context.Background(), d, lines)
		if lost != wantLost || (err != nil) != (wantLost > 0) || len(got) != len(lines)-wantLost {
			t.Fatalf("lost %d, err %v, %d of %d lines arrived; want %d lost", lost, err, len(got), len(lines), wantLost)
		}
	}
	lines := manyLines(500, 2500)
	check(lines, 0)
	if refused != 0 {
		t.Errorf("%d requests were over 1 MiB", refused)
	}
	for i, l := range lines {
		if got[i] != l.Line {
			t.Fatalf("line %d is out of order", i)
		}
	}
	limit = 100 << 10 // smaller than ours: found by the 413
	check(lines, 0)
	lines[100].Line = strings.Repeat("y", 200<<10) // one line nothing can shrink
	check(lines, 1)
}

func TestSenderStopsSplittingWhenTheUpstreamIsDown(t *testing.T) {
	t.Parallel()
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests++; requests > 1 {
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	defer srv.Close()
	s := &Sender{Client: srv.Client(), Retry: fastRetry()}
	lost, err := s.Deliver(context.Background(), Drain{Type: TypeHTTP, URL: srv.URL}, manyLines(400, 9000))
	if err == nil || lost != 300 || requests != 2 {
		t.Fatalf("lost %d of 400 after %d requests, err %v; want the first 100 through and one refusal", lost, requests, err)
	}
}

func TestSenderReportsRecordsAnOTLPUpstreamRejects(t *testing.T) {
	t.Parallel()
	for _, n := range []string{`"2"`, `2`} {
		requests := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests++
			_, _ = io.WriteString(w, `{"partialSuccess":{"rejectedLogRecords":`+n+`,"errorMessage":"too old"}}`)
		}))
		s := &Sender{Client: srv.Client(), Retry: fastRetry()}
		d := Drain{Type: TypeOTLP, URL: srv.URL}
		lost, err := s.Deliver(context.Background(), d, manyLines(5, 1))
		if lost != 2 || err == nil || !strings.Contains(err.Error(), "too old") || requests != 1 {
			t.Errorf("rejected %s: lost %d, err %v after %d requests", n, lost, err, requests)
		}
		if _, err := s.Test(context.Background(), d); err == nil {
			t.Error("the test send says a rejected line arrived")
		}
		srv.Close()
	}
}

// The URL of many log services carries the token.
func TestSenderErrorsDoNotQuoteTheURL(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "Cannot POST "+r.URL.RequestURI(), http.StatusNotFound)
	}))
	defer srv.Close()
	s := &Sender{Client: srv.Client(), Retry: fastRetry()}
	for _, host := range []string{srv.URL, "http://127.0.0.1:1", "http://bad host"} {
		_, err := s.Deliver(context.Background(), Drain{Type: TypeHTTP, URL: host + "/v1/input/s3cr3t"}, sampleLines())
		if err == nil || strings.Contains(err.Error(), "s3cr3t") {
			t.Errorf("%s: err = %v", host, err)
		}
	}
}
