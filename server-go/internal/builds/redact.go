package builds

import (
	"context"
	"errors"
	"log/slog"
	"regexp"
	"sort"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/failures"
	"kuso/server/internal/kube"
)

// minRedactLen is the shortest secret value scrubbed from log excerpts.
// Shorter values ("true", "5432", "prod") match ordinary log text far
// more often than they leak anything.
const minRedactLen = 6

const redactedMarker = "[redacted]"

// secretValuesForBuild returns the values of every Secret the build's
// service can read — its managed secret, the shared secrets, each env's
// envFromSecrets (addon conns included) and secretKeyRefs, and the
// build's own secret-ref build env — so log excerpts can be scrubbed
// before they are archived or sent to notification channels. A value
// spanning several lines also contributes each line, since logs split
// it. The error says what could not be read; the values are then what
// could be.
func (s *Service) secretValuesForBuild(ctx context.Context, ns string, b *kube.KusoBuild) ([]string, error) {
	if s == nil || s.Kube == nil || s.Kube.Clientset == nil || b == nil {
		return nil, nil
	}
	project := b.Spec.Project
	short := strings.TrimPrefix(b.Spec.Service, project+"-")
	names := map[string]bool{kube.ServiceSecretName(project, short): true}
	for _, n := range kube.SharedSecretNames(project) {
		names[n] = true
	}
	for _, v := range b.Spec.BuildEnv {
		if sec, _, ok := ParseBuildEnvSecretRef(v); ok {
			names[sec] = true
		}
	}
	envs, unread := s.serviceEnvs(ctx, ns, project, short)
	for i := range envs {
		for _, n := range envs[i].Spec.EnvFromSecrets {
			names[n] = true
		}
		for _, ev := range envs[i].Spec.EnvVars {
			if n := secretKeyRefName(ev.ValueFrom); n != "" {
				names[n] = true
			}
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	seen := map[string]bool{}
	var out []string
	add := func(v string) {
		v = strings.TrimSpace(v)
		if len(v) >= minRedactLen && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	for n := range names {
		sec, err := s.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, n, metav1.GetOptions{})
		if err != nil {
			if !apierrors.IsNotFound(err) {
				unread = errors.Join(unread, err)
			}
			continue
		}
		for k, raw := range sec.Data {
			if connIdentityKey(k) {
				continue
			}
			v := string(raw)
			add(v)
			if strings.Contains(v, "\n") {
				for _, line := range strings.Split(v, "\n") {
					add(line)
				}
			}
		}
	}
	return out, unread
}

// connIdentityRE matches the connection fields addon conn Secrets carry
// beside their credentials (POSTGRES_USER, REDIS_HOST, MYSQL_DB…). Their
// values are words like "postgres" or "app", and scrubbing them blanked
// every package name and path containing one.
var connIdentityRE = regexp.MustCompile(`(?i)(^|_)(HOST|HOSTNAME|PORT|USER|USERNAME|DB|DATABASE|REGION|BUCKET|ENDPOINT)$`)

func connIdentityKey(k string) bool {
	return connIdentityRE.MatchString(k) && !IsSensitiveBuildEnvKey(k)
}

func secretKeyRefName(valueFrom map[string]any) string {
	ref, _ := valueFrom["secretKeyRef"].(map[string]any)
	name, _ := ref["name"].(string)
	return name
}

// BuildLogRedactor returns what the build log archive applies, for the
// live log stream of the named build: its pods print build args (a RUN
// step naming one shows it expanded) and may echo anything they read.
func (s *Service) BuildLogRedactor(ctx context.Context, ns, buildName string) func(string) string {
	if s == nil || s.Kube == nil {
		return func(l string) string { return l }
	}
	withheld := func(string) string { return redactedMarker + " (build secrets could not be read)" }
	b, err := s.Kube.GetKusoBuild(ctx, ns, buildName)
	if err != nil {
		return withheld
	}
	values, err := s.secretValuesForBuild(ctx, ns, b)
	if err != nil {
		slog.Default().Warn("builds: live log withheld", "build", buildName, "err", err)
		return withheld
	}
	return func(l string) string { return redactLog(l, values) }
}

// logWithheldNote is stored in place of a log kuso could not redact.
const logWithheldNote = "kuso: this log is not kept. The secrets the build used could not be read while it was saved, so they could not be blanked in it.\n"

var secretReadRetry = time.Second

// secretValuesToStore is secretValuesForBuild for text that is kept or sent
// out: it tries again for a moment, and known=false means a log line may
// hold a secret that is not in values.
func (s *Service) secretValuesToStore(ctx context.Context, ns string, b *kube.KusoBuild) (values []string, known bool) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	values, err := s.secretValuesForBuild(ctx, ns, b)
	for try := 0; err != nil && try < 2 && ctx.Err() == nil; try++ {
		select {
		case <-ctx.Done():
		case <-time.After(secretReadRetry):
		}
		values, err = s.secretValuesForBuild(ctx, ns, b)
	}
	if err == nil {
		return values, true
	}
	slog.Default().Warn("builds: log withheld, its secrets could not be read", "build", b.Name, "err", err)
	return values, false
}

// redactSecrets replaces every occurrence of a known secret value in s.
// Longest values first, so a secret that contains another is replaced
// whole rather than leaving its remainder behind.
func redactSecrets(s string, values []string) string {
	if s == "" || len(values) == 0 {
		return s
	}
	sorted := append([]string(nil), values...)
	sort.Slice(sorted, func(i, j int) bool { return len(sorted[i]) > len(sorted[j]) })
	for _, v := range sorted {
		if len(v) >= minRedactLen {
			s = strings.ReplaceAll(s, v, redactedMarker)
		}
	}
	return s
}

// redactLog redacts a log and keeps its colours, unless a colour code
// splits a secret: whoever strips or renders the codes would join it again.
func redactLog(s string, values []string) string {
	s = redactSecrets(s, values)
	plain := failures.StripEscapes(s)
	if clean := redactSecrets(plain, values); clean != plain {
		return clean
	}
	return s
}

func redactLines(lines []string, values []string) []string {
	if len(values) == 0 {
		return lines
	}
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = redactSecrets(l, values)
	}
	return out
}
