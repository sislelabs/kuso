package main

import (
	"flag"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"
)

// options are the command-line flags, each defaulting to its env var.
type options struct {
	addr      string
	dbDSN     string
	namespace string
	activator bool
}

func parseOptions() options {
	addr := flag.String("addr", envOr("KUSO_HTTP_ADDR", ":3000"), "HTTP listen address")
	// Postgres DSN. v0.9 retired SQLite — single backend, single
	// connection pool, native concurrent writes. The install script
	// provisions a kuso-postgres StatefulSet and writes the DSN into
	// a Secret; the deploy yaml mounts it as KUSO_DB_DSN.
	dbDSN := flag.String("db-dsn", envOr("KUSO_DB_DSN", "postgres://kuso:kuso@kuso-postgres:5432/kuso?sslmode=disable"), "Postgres DSN")
	namespace := flag.String("namespace", envOr("KUSO_NAMESPACE", "kuso"), "Kubernetes namespace for Kuso CRs")
	// --activator runs this same image as the scale-to-zero request-
	// holding proxy instead of the full control plane. It needs only a
	// kube client + an HTTP listener — no DB, no router. traefik routes
	// scaled-to-zero traffic here; the activator wakes the target and
	// proxies the held request (see docs/design/SCALE_TO_ZERO.md).
	activatorMode := flag.Bool("activator", envOr("KUSO_ACTIVATOR", "") == "true", "run as the scale-to-zero activator proxy")
	flag.Parse()
	return options{addr: *addr, dbDSN: *dbDSN, namespace: *namespace, activator: *activatorMode}
}

// parseTTL accepts the same "<seconds>s" form the TS server's
// JWT_EXPIRESIN env honours, plus standard Go duration strings. Empty
// string → zero, which auth.NewIssuer interprets as the default 10h.
func parseTTL(s string) time.Duration {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	if d, err := time.ParseDuration(s); err == nil {
		return d
	}
	// Fall back to the TS-style "<n>s" — already handled by ParseDuration
	// since it accepts "36000s". If we got here, the input was garbage —
	// let auth use its default and log it once.
	slog.Warn("auth: JWT_EXPIRESIN unparsable, using default", "value", s)
	return 0
}

func envInt(key string, fallback int) int {
	v := os.Getenv(key)
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		return fallback
	}
	return n
}

func envOr(key, fallback string) string {
	if v, ok := os.LookupEnv(key); ok && strings.TrimSpace(v) != "" {
		return v
	}
	return fallback
}

// parseLogLevel maps KUSO_LOG_LEVEL onto a slog.Level. Unset or
// unrecognized values fall back to Info rather than erroring — a typo
// in an env var must not change what the server logs by surprise.
func parseLogLevel(s string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

// redactDSN returns the DSN with the password (between `:` and `@` in
// the URI form) replaced by `***`. Used in error logging so a
// boot-time failure shows enough of the DSN to diagnose without
// leaking credentials.
func redactDSN(dsn string) string {
	at := strings.LastIndex(dsn, "@")
	if at <= 0 {
		return dsn
	}
	prefix := dsn[:at]
	colon := strings.LastIndex(prefix, ":")
	if colon <= len("postgres://") {
		return dsn
	}
	return prefix[:colon] + ":***" + dsn[at:]
}
