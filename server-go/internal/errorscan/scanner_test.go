package errorscan

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

// TestTickQueryUsesPositionalPlaceholders is the regression guard for the
// bug that made this whole package a no-op.
//
// The driver is lib/pq (see internal/db), which does NOT translate `?`
// into $N — it forwards the byte to Postgres, which rejects the statement
// at parse time. tick() logged "errorscan: query log lines" at Warn and
// returned on every single tick, so ErrorEvent was never populated and the
// dashboard's error feed stayed permanently empty. Nothing failed loudly
// because the scanner is best-effort by design.
//
// We scan the package source rather than executing the query so the guard
// runs without a live Postgres, which is exactly the condition under which
// the original bug slipped through (this package had zero tests).
func TestTickQueryUsesPositionalPlaceholders(t *testing.T) {
	t.Parallel()

	fset := token.NewFileSet()
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatalf("list package files: %v", err)
	}

	var checked int
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			// Only SQL-looking literals: they name the quoted table.
			if !strings.Contains(lit.Value, `"LogLine"`) &&
				!strings.Contains(strings.ToUpper(lit.Value), "SELECT ") {
				return true
			}
			checked++
			if strings.Contains(lit.Value, "?") {
				t.Errorf("%s: SQL literal uses a `?` placeholder, which lib/pq "+
					"passes through literally and Postgres rejects. Use $1, $2, …:\n%s",
					fset.Position(lit.Pos()), lit.Value)
			}
			return true
		})
	}
	if checked == 0 {
		t.Fatal("no SQL literals found to check — the guard is not actually scanning anything")
	}
}

// TestFingerprintFor_CollapsesNoisyVariants is the property the whole
// aggregation depends on: the same code path hit twice with different
// request IDs / counters must land on ONE fingerprint, or the dashboard
// shows N groups of 1 instead of 1 group of N.
func TestFingerprintFor_CollapsesNoisyVariants(t *testing.T) {
	t.Parallel()

	a := fingerprintFor(`ERROR request 12345 failed for user "alice" id 9f3c1a7ebc含`)
	b := fingerprintFor(`ERROR request 67890 failed for user "bob" id 4a2b8d9efa含`)
	if a != b {
		t.Errorf("noisy variants produced different fingerprints: %q vs %q", a, b)
	}

	// Genuinely different code paths must NOT collapse together.
	c := fingerprintFor("ERROR failed to open socket")
	if a == c {
		t.Errorf("distinct messages collapsed to the same fingerprint %q", a)
	}

	if len(a) != 16 {
		t.Errorf("fingerprint length = %d, want 16 hex chars", len(a))
	}
}

// TestTruncateProducesValidUTF8 guards against byte-slicing a multi-byte
// rune in half. Both truncators cut at a byte offset; a log line with
// non-ASCII text (any non-English app log) can land a cut mid-rune, which
// produces an invalid UTF-8 string. Postgres text columns reject invalid
// UTF-8 outright, so the INSERT would fail and the event would be lost.
func TestTruncateProducesValidUTF8(t *testing.T) {
	t.Parallel()

	// "é" is 2 bytes; 200 of them straddles the 250-byte message cap
	// and the 4096-byte raw cap at a non-boundary offset.
	msg := truncateForMessage("x" + strings.Repeat("é", 200))
	if !utf8.ValidString(msg) {
		t.Errorf("truncateForMessage produced invalid UTF-8 (byte-sliced mid-rune)")
	}

	raw := truncateForRaw("x" + strings.Repeat("é", 4000))
	if !utf8.ValidString(raw) {
		t.Errorf("truncateForRaw produced invalid UTF-8 (byte-sliced mid-rune)")
	}
}

func TestTruncateForMessage_ShortLineUnchanged(t *testing.T) {
	t.Parallel()

	const line = "ERROR something broke"
	if got := truncateForMessage("  " + line + "  "); got != line {
		t.Errorf("truncateForMessage(%q) = %q, want trimmed %q", line, got, line)
	}
}

func TestFingerprintFor_IgnoresVolatileTokens(t *testing.T) {
	t.Parallel()
	prefix := strings.Repeat("x", 256)
	pairs := []struct {
		name string
		a, b string
	}{
		{"timestamps and ids", "2026-11-08T19:40:05Z ERROR x order_id=1006", "2026-11-08T21:02:59Z ERROR x order_id=99999999"},
		{"durations and addresses", "ERROR redis: slow reply (250ms) from 10.0.0.12:6379", "ERROR redis: slow reply (1520ms) from 10.42.1.7:6380"},
		{"go durations and pointers", "ERROR job 5m0s over budget at 0xc0001a2b30", "ERROR job 12m30s over budget at 0xc00ff00"},
		{"uuids", "ERROR lost req 3f2c9a1e-7b6d-4c1a-9e2f-0a1b2c3d4e5f", "ERROR lost req 00000000-1111-2222-3333-444444444444"},
		// LongLineIsStable guards the 256-char truncation: a stack trace
		// whose tail differs per occurrence must still fingerprint
		// identically, otherwise every panic becomes its own group.
		{"LongLineIsStable", prefix + "tail-one", prefix + "tail-two"},
	}
	for _, p := range pairs {
		if fingerprintFor(p.a) != fingerprintFor(p.b) {
			t.Errorf("%s: split into two groups:\n  %s\n  %s", p.name, p.a, p.b)
		}
	}
}
