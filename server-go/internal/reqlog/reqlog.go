// Package reqlog turns Traefik's JSON access log into stored HTTP
// requests: which lines are requests, which environment they belong to,
// what may be kept of them, and which are worth keeping.
package reqlog

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// Request is one access-log line, reduced to what kuso stores. Query
// strings, headers and client addresses never make it here.
type Request struct {
	Host     string
	Method   string
	Path     string
	Status   int
	Duration time.Duration
	Bytes    int64
	// RoutePath is the path as requested (never stored): Path can have
	// segments masked, which would miss a path-limited domain.
	RoutePath string
}

type accessLine struct {
	RequestHost           string `json:"RequestHost"`
	RequestMethod         string `json:"RequestMethod"`
	RequestPath           string `json:"RequestPath"`
	DownstreamStatus      int    `json:"DownstreamStatus"`
	DownstreamContentSize int64  `json:"DownstreamContentSize"`
	Duration              int64  `json:"Duration"`
}

// Parse reads one Traefik log line. ok is false for anything that isn't an
// access-log entry (Traefik's own log shares the stream).
func Parse(line string) (Request, bool) {
	if !strings.HasPrefix(line, "{") || !strings.Contains(line, `"DownstreamStatus"`) {
		return Request{}, false
	}
	var a accessLine
	if json.Unmarshal([]byte(line), &a) != nil || a.RequestHost == "" || a.DownstreamStatus < 100 || a.DownstreamStatus > 599 {
		return Request{}, false
	}
	path, stored := SanitizePath(a.RequestPath)
	return Request{
		Host:      strings.ToLower(clean(a.RequestHost, 253)),
		Method:    method(a.RequestMethod),
		Path:      stored,
		RoutePath: path,
		Status:    a.DownstreamStatus,
		Duration:  time.Duration(max(a.Duration, 0)),
		Bytes:     max(a.DownstreamContentSize, 0),
	}, true
}

var methodRE = regexp.MustCompile(`^[A-Z]{1,16}$`)

func method(m string) string {
	if m = strings.ToUpper(m); methodRE.MatchString(m) {
		return m
	}
	return "OTHER"
}

func clean(s string, limit int) string {
	s = strings.Map(func(r rune) rune {
		if r == unicode.ReplacementChar || unicode.IsControl(r) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, ""))
	if len(s) > limit {
		s = strings.ToValidUTF8(s[:limit], "")
	}
	return s
}

const (
	maxPath = 512
	// Redacted replaces a path segment that looks like a credential.
	Redacted = ":redacted"
)

var (
	jwtRE   = regexp.MustCompile(`^[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]*$`)
	uuidRE  = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	tokenRE = regexp.MustCompile(`^[A-Za-z0-9_+=~.-]{20,}$`)
	emailRE = regexp.MustCompile(`^[^@\s]+@[^@\s]+\.[^@\s]+$`)
	// tokenWords name the segment before a secret: /reset-password/<token>.
	tokenWords = regexp.MustCompile(`(?i)(^|[-_.])(tokens?|secrets?|password|passwd|pwd|reset|verify|verification|confirm|confirmation|invites?|invitations?|magic|magic-?link|otp|unsubscribe|api-?keys?|access-?keys?|hooks?|webhooks?|signin|callback|share|shared|activate|activation)$`)
)

// SanitizePath returns the decoded path for routing and the path that may
// be stored: no query, fragment, matrix parameters or userinfo, with
// segments that look like credentials masked.
func SanitizePath(raw string) (route, stored string) {
	// An absolute-form request target carries scheme, userinfo and host.
	if i := strings.Index(raw, "://"); i >= 0 && !strings.HasPrefix(raw, "/") {
		rest := raw[i+3:]
		if j := strings.IndexByte(rest, '/'); j >= 0 {
			raw = rest[j:]
		} else {
			raw = "/"
		}
	}
	if i := strings.IndexAny(raw, "?#"); i >= 0 {
		raw = raw[:i]
	}
	dec, err := url.PathUnescape(raw)
	if err != nil {
		dec = raw
	}
	// An encoded "?" or "#" is still a query to whoever wrote it.
	route = dec
	if i := strings.IndexAny(dec, "?#"); i >= 0 {
		dec = dec[:i]
	}
	if !strings.HasPrefix(dec, "/") {
		dec = "/" + dec
	}
	segs := strings.Split(dec, "/")
	for i, s := range segs {
		if j := strings.IndexByte(s, ';'); j >= 0 {
			s = s[:j]
		}
		if s != "" && (looksSecret(s) || (i > 0 && tokenWords.MatchString(segs[i-1]) && opaque(s))) {
			s = Redacted
		}
		segs[i] = s
	}
	return route, clean(strings.Join(segs, "/"), maxPath)
}

// looksSecret reports a segment that is a credential on its face.
func looksSecret(s string) bool {
	if jwtRE.MatchString(s) || emailRE.MatchString(s) || strings.Contains(s, "@") && strings.Contains(s, ":") {
		return true
	}
	if uuidRE.MatchString(s) || !tokenRE.MatchString(s) {
		return false
	}
	var digit, letter, sep int
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9':
			digit++
		case unicode.IsLetter(r):
			letter++
		default:
			sep++
		}
	}
	// A slug ("my-first-post-2024") and a hashed asset name
	// ("main-4f3a9c21.js") have separators; a long run mixing letters and
	// digits doesn't.
	return digit >= 3 && letter >= 1 && sep <= len(s)/10
}

// opaque reports a segment that isn't a plain word, so the one after
// "/reset/" is masked and "/reset/form" isn't.
func opaque(s string) bool {
	return len(s) >= 6 && strings.IndexFunc(s, func(r rune) bool { return (r < 'a' || r > 'z') && r != '-' }) >= 0
}

// Class is how badly a request is wanted.
type Class int

const (
	ClassSuccess Class = iota
	ClassClientError
	ClassImportant // 5xx or slow
)

// Config is the collection policy.
type Config struct {
	// Enabled is false when KUSO_REQUEST_LOG=off.
	Enabled bool
	// Slow marks a request as worth keeping whatever its status.
	Slow time.Duration
	// SampleEvery keeps one in this many of the rest.
	SampleEvery int
	// MaxPerMin caps stored requests per service and minute.
	MaxPerMin int
}

func envPositive(key string, def int) int {
	if n, err := strconv.Atoi(strings.TrimSpace(os.Getenv(key))); err == nil && n > 0 {
		return n
	}
	return def
}

// LoadConfig reads the KUSO_REQUEST_LOG* environment.
func LoadConfig() Config {
	return Config{
		Enabled:     !strings.EqualFold(strings.TrimSpace(os.Getenv("KUSO_REQUEST_LOG")), "off"),
		Slow:        time.Duration(envPositive("KUSO_REQUEST_LOG_SLOW_MS", 1000)) * time.Millisecond,
		SampleEvery: envPositive("KUSO_REQUEST_LOG_SAMPLE_EVERY", 10),
		MaxPerMin:   envPositive("KUSO_REQUEST_LOG_MAX_PER_MIN", 600),
	}
}

// Classify ranks r. A protocol upgrade lasts as long as its connection, so
// it is never "slow".
func (c Config) Classify(r Request) Class {
	switch {
	case r.Status >= 500 || (r.Duration >= c.Slow && r.Status != 101):
		return ClassImportant
	case r.Status >= 400:
		return ClassClientError
	default:
		return ClassSuccess
	}
}

// Room is how many requests of a class a service may store in a minute:
// successes and 4xx noise must not use up what a 5xx needs.
func (c Config) Room(k Class) int {
	switch k {
	case ClassImportant:
		return c.MaxPerMin
	case ClassClientError:
		return c.MaxPerMin * 3 / 4
	default:
		return c.MaxPerMin / 4
	}
}

// State is what Traefik's access log is set to.
type State struct {
	// Found: a Traefik pod exists where kuso looks for one.
	Found bool
	// Enabled: it writes a JSON access log to stdout.
	Enabled bool
	// ErrorsOnly: it logs a filtered subset, so successes aren't sampled.
	ErrorsOnly bool
}

// PodState reads a Traefik pod's access-log settings off its arguments.
func PodState(p *corev1.Pod) State {
	st := State{Found: true}
	on, jsonFormat, toFile := false, false, false
	for _, c := range p.Spec.Containers {
		for _, a := range append(append([]string{}, c.Command...), c.Args...) {
			key, val, hasVal := strings.Cut(strings.TrimLeft(strings.ToLower(a), "-"), "=")
			switch key {
			case "accesslog":
				on = on || !hasVal || val == "true"
			case "accesslog.format":
				jsonFormat = val == "json"
			case "accesslog.filepath":
				toFile = val != ""
			case "accesslog.filters.statuscodes", "accesslog.filters.minduration":
				st.ErrorsOnly = st.ErrorsOnly || val != ""
			}
		}
	}
	st.Enabled = on && jsonFormat && !toFile
	return st
}

// namespaces are where kuso and k3s installs put Traefik.
var namespaces = []string{"traefik", "kube-system"}

// Pods lists the running Traefik pods.
func Pods(ctx context.Context, kc *kube.Client) ([]corev1.Pod, error) {
	if kc == nil || kc.Clientset == nil {
		return nil, nil
	}
	for _, ns := range namespaces {
		l, err := kc.Clientset.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: "app.kubernetes.io/name=traefik"})
		if err != nil {
			return nil, fmt.Errorf("list traefik pods: %w", err)
		}
		if len(l.Items) > 0 {
			return l.Items, nil
		}
	}
	return nil, nil
}

// Detect reports whether Traefik writes the access log kuso reads.
func Detect(ctx context.Context, kc *kube.Client) (State, error) {
	pods, err := Pods(ctx, kc)
	if err != nil {
		return State{}, err
	}
	var out State
	for i := range pods {
		st := PodState(&pods[i])
		if st.Enabled || !out.Found {
			out = st
		}
	}
	return out, nil
}
