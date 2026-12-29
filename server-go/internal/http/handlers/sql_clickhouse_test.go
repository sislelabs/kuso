package handlers

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestBlockedClickHouseBuiltin(t *testing.T) {
	t.Parallel()
	blocked := []string{
		"SELECT * FROM file('/etc/passwd', 'CSV')",
		"select url('http://169.254.169.254/', 'CSV')",
		"SELECT * FROM remote('other:9000', system.tables)",
		"SELECT * FROM remoteSecure('h', db.t)",
		"SELECT mysql('h:3306','db','t','u','p')",
		"SELECT * FROM postgresql('h','db','t','u','p')",
		"SELECT * FROM s3('https://b/k','CSV')",
		"SELECT * FROM hdfs('hdfs://x')",
		"SELECT 1 INTO OUTFILE '/tmp/x'",
		"SELECT * FROM infile('x')",
		// Evasion: ClickHouse accepts whitespace before the '(', so a naive
		// "file(" substring check misses these. The normalizer must catch them.
		"SELECT * FROM file ('/etc/passwd','CSV')",
		"SELECT * FROM url\t('http://x/','CSV')",
		"SELECT * FROM remote  ('h', t)",
		"SELECT * FROM url\n('http://x/','CSV')",
		// Evasion: block comment between name and paren gets stripped first.
		"SELECT * FROM file/**/('/x','CSV')",
		// Newer network table functions.
		"SELECT * FROM mongodb('h','db','c','u','p','{}')",
		"SELECT * FROM iceberg('s3://b/k')",
		"SELECT * FROM icebergLocal('/etc')",
		"SELECT * FROM fileCluster('c', '/etc/passwd', 'CSV')",
		"SELECT * FROM gcs('https://b/k', 'CSV')",
		"SELECT * FROM sqlite('/x.db', 't')",
		"SELECT * FROM executable('x', 'CSV', 'a String')",
		// A comment marker inside a string, a heredoc or a quoted name hides
		// nothing, and a quoted name is a name.
		"SELECT '/*', * FROM url('http://169.254.169.254/', 'RawBLOB') WHERE '*/' != ''",
		"SELECT '--', * FROM url('http://x/', 'RawBLOB')",
		"SELECT $$'$$, * FROM url('http://x/', 'RawBLOB') WHERE '' = ''",
		"SELECT `/*`, * FROM url('http://x/', 'RawBLOB') AS `*/`",
		"SELECT '\\'/*', * FROM url('http://x/', 'RawBLOB') WHERE '*/' != ''",
		"SELECT * FROM `url`('http://x/', 'RawBLOB')",
		"SELECT * FROM \"URL\" ('http://x/', 'RawBLOB')",
		"SELECT * FROM `\\x75rl`('http://x/', 'RawBLOB')",
		// Read differently from one server version to the next.
		"SELECT /* /* */ ' */ * FROM url('http://x/', 'RawBLOB') -- '",
		"SELECT ‘'’, * FROM url('http://x/', 'RawBLOB') WHERE '' = ''",
	}
	for _, q := range blocked {
		if reason := blockedClickHouseBuiltin(q); reason == "" {
			t.Errorf("expected %q to be blocked, but it passed", q)
		}
	}

	allowed := []string{
		"SELECT count() FROM events",
		"SELECT * FROM litetrack.events WHERE project_id = 'p' LIMIT 10",
		"SELECT is_bot, count() FROM events GROUP BY is_bot",
		"SELECT profile_name FROM system.settings", // 'file' not present as a call
		// A column/table whose NAME contains a blocked word but isn't a call.
		"SELECT filename FROM logs",
		"SELECT * FROM my_files WHERE url_path = '/x'",
		// A comment mentioning a blocked function is stripped, so it's allowed.
		"SELECT count() FROM events -- reads the file table? no",
		"SELECT count() FROM events WHERE q = 'url(x) into outfile, it’s fine'",
		"SELECT `url` FROM events WHERE lower(`url`) = 'x'",
	}
	for _, q := range allowed {
		if reason := blockedClickHouseBuiltin(q); reason != "" {
			t.Errorf("expected %q to pass, but it was blocked: %s", q, reason)
		}
	}
}

func TestParseClickHouseJSONCompact(t *testing.T) {
	t.Parallel()
	body := []byte(`{
		"meta": [{"name":"is_bot","type":"UInt8"},{"name":"n","type":"UInt64"},{"name":"note","type":"Nullable(String)"}],
		"data": [[0, 20, "ok"], [1, 3, null], [0, 5, "x"]],
		"rows": 3
	}`)

	// limit 2 → 2 rows returned, Truncated true (we got 3).
	out, err := parseClickHouseJSONCompact(body, 2)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if got := out.Columns; len(got) != 3 || got[0] != "is_bot" || got[2] != "note" {
		t.Fatalf("columns = %v, want [is_bot n note]", got)
	}
	if got := strings.Join(out.Types, ","); got != "UInt8,UInt64,Nullable(String)" {
		t.Errorf("types = %q", got)
	}
	if !out.Truncated {
		t.Errorf("expected Truncated=true (3 rows, limit 2)")
	}
	if len(out.Rows) != 2 {
		t.Fatalf("rows = %d, want 2", len(out.Rows))
	}
	// String cell unquoted; number as compact JSON; null → empty.
	if out.Rows[0][0] != "0" || out.Rows[0][1] != "20" || out.Rows[0][2] != "ok" {
		t.Errorf("row0 = %v, want [0 20 ok]", out.Rows[0])
	}
	if out.Rows[1][2] != "" {
		t.Errorf("null cell = %q, want empty string", out.Rows[1][2])
	}
	// "" and NULL render the same in Rows; Nulls tells them apart.
	if len(out.Nulls) != 2 || !out.Nulls[1][2] || out.Nulls[0][2] {
		t.Errorf("nulls = %v, want only [1][2] set", out.Nulls)
	}

	// limit large enough → no truncation.
	out2, _ := parseClickHouseJSONCompact(body, 10)
	if out2.Truncated {
		t.Errorf("expected no truncation with limit 10")
	}
	if len(out2.Rows) != 3 {
		t.Errorf("rows = %d, want 3", len(out2.Rows))
	}
}

func TestStringifyJSONCell(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		`"hello"`:       "hello",
		`42`:            "42",
		`3.14`:          "3.14",
		`null`:          "",
		`true`:          "true",
		`["a","b"]`:     `["a","b"]`,
		`{"k":1}`:       `{"k":1}`,
		`"with\"quote"`: `with"quote`,
	}
	for in, want := range cases {
		if got := stringifyJSONCell([]byte(in)); got != want {
			t.Errorf("stringifyJSONCell(%s) = %q, want %q", in, got, want)
		}
	}
}

func TestValueOr(t *testing.T) {
	t.Parallel()
	if valueOr("", "def") != "def" {
		t.Error("empty should return default")
	}
	if valueOr("x", "def") != "x" {
		t.Error("non-empty should return value")
	}
}

func TestBlockedClickHouseClause(t *testing.T) {
	t.Parallel()
	blocked := []string{
		"SELECT 1 SETTINGS max_execution_time=0",
		"SELECT count() FROM system.numbers settings max_result_rows=0",
		"SELECT 1) SETTINGS max_execution_time=0 --",      // the subquery-wrap breakout
		"SELECT 1 /*x*/ SETTINGS max_memory_usage=999999", // comment before doesn't hide it
		"SELECT '/*' SETTINGS max_execution_time = 0, log_comment = '*/'",
	}
	for _, q := range blocked {
		if reason := blockedClickHouseClause(q); reason == "" {
			t.Errorf("expected %q to be blocked (SETTINGS), but it passed", q)
		}
	}
	allowed := []string{
		"SELECT count() FROM events",
		"SELECT * FROM events WHERE note = 'my settings are fine'", // 'settings' inside a literal
		"SELECT 'settings' AS x",                                   // literal only
		"SELECT settings_col FROM t",                               // word boundary: settings_col != settings
		"SELECT `settings` FROM t",                                 // a quoted name
	}
	for _, q := range allowed {
		if reason := blockedClickHouseClause(q); reason != "" {
			t.Errorf("expected %q to pass, but it was blocked: %s", q, reason)
		}
	}
}
func TestChIdentifier(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"events":    "`events`",
		"my table":  "`my table`",
		"has`tick":  "`has\\`tick`", // backtick backslash-escaped
		`trail\`:    "`trail\\\\`",  // trailing backslash escaped so it can't escape the close-backtick
		"litetrack": "`litetrack`",
	}
	for in, want := range cases {
		if got := chIdentifier(in); got != want {
			t.Errorf("chIdentifier(%q) = %q, want %q", in, got, want)
		}
	}
}

// DB-12: metadata lookups bind database/table as query parameters; the
// values must never appear in the SQL text.
func TestClickhouseMetadataUsesParams(t *testing.T) {
	t.Parallel()
	var gotSQL string
	var gotQuery url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotSQL, gotQuery = string(b), r.URL.Query()
		_, _ = w.Write([]byte(`{"meta":[{"name":"count()","type":"UInt64"}],"data":[["1"]],"rows":1}`))
	}))
	defer srv.Close()
	db, tbl := `o'brien\`, "ev' OR 1=1 --"
	ok, err := (&BackupsHandler{}).clickhouseTableExists(context.Background(), chConnInfo{baseURL: srv.URL}, db, tbl)
	if err != nil || !ok {
		t.Fatalf("clickhouseTableExists = %v, %v", ok, err)
	}
	if strings.Contains(gotSQL, "brien") || strings.Contains(gotSQL, "OR 1=1") {
		t.Errorf("value interpolated into SQL: %q", gotSQL)
	}
	if gotQuery.Get("param_db") != db || gotQuery.Get("param_tbl") != tbl {
		t.Errorf("params = %v, want param_db=%q param_tbl=%q", gotQuery, db, tbl)
	}
}

func TestParseClickHouseEnum(t *testing.T) {
	t.Parallel()
	got, ok := parseClickHouseEnum("Enum8('a' = 1, 'b' = 2, 'c' = 3)")
	if !ok || len(got) != 3 || got[0] != "a" || got[2] != "c" {
		t.Errorf("Enum8 parse = %v (ok=%v), want [a b c]", got, ok)
	}
	// wrapped in Nullable
	got2, ok2 := parseClickHouseEnum("Nullable(Enum16('x' = 10, 'y' = 20))")
	if !ok2 || len(got2) != 2 || got2[1] != "y" {
		t.Errorf("Nullable(Enum16) parse = %v (ok=%v), want [x y]", got2, ok2)
	}
	// not an enum
	if _, ok3 := parseClickHouseEnum("LowCardinality(String)"); ok3 {
		t.Error("LowCardinality(String) should not parse as enum")
	}
	if _, ok4 := parseClickHouseEnum("Nullable(String)"); ok4 {
		t.Error("Nullable(String) should not parse as enum")
	}
}

func TestValidClickHouseDir(t *testing.T) {
	t.Parallel()
	if validClickHouseDir("desc") != "DESC" || validClickHouseDir("DESC") != "DESC" {
		t.Error("desc should normalize to DESC")
	}
	if validClickHouseDir("") != "ASC" || validClickHouseDir("asc") != "ASC" || validClickHouseDir("garbage") != "ASC" {
		t.Error("non-desc should default to ASC")
	}
}

func TestClickhouseRows_TotalOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, engine, orderBy, want string }{
		{"merge tree", "ReplicatedMergeTree", "grp",
			"SELECT * FROM `d`.`t` ORDER BY `grp` DESC, `day` DESC, _part DESC, _part_offset DESC LIMIT 11 OFFSET 20"},
		{"view", "View", "grp",
			"SELECT * FROM `d`.`t` ORDER BY `grp` DESC, `day` DESC, formatRowNoNewline('RowBinary', *) DESC LIMIT 11 OFFSET 20"},
		{"no sort", "Log", "",
			"SELECT * FROM `d`.`t` LIMIT 11 OFFSET 20 SETTINGS max_threads = 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var pages []string
			failFirst := tc.engine == "View"
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				switch {
				case strings.Contains(string(b), "SELECT engine"):
					_, _ = io.WriteString(w, `{"meta":[{"name":"engine","type":"String"}],"data":[["`+tc.engine+`"]]}`)
				case strings.HasPrefix(string(b), "SELECT * "):
					pages = append(pages, string(b))
					if failFirst && len(pages) == 1 {
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					_, _ = io.WriteString(w, `{"meta":[{"name":"grp","type":"Int32"}],"data":[[1]]}`)
				default:
					_, _ = io.WriteString(w, `{"meta":[{"name":"count()","type":"UInt64"}],"data":[["1"]]}`)
				}
			}))
			defer srv.Close()
			out, err := (&BackupsHandler{}).clickhouseRows(context.Background(), chConnInfo{baseURL: srv.URL}, "d", "t", tc.orderBy, "desc", []string{"day", "grp"}, 10, 20)
			if err != nil || len(out.Rows) != 1 {
				t.Fatalf("clickhouseRows = %+v, %v", out, err)
			}
			if pages[0] != tc.want {
				t.Errorf("page SQL\n got %s\nwant %s", pages[0], tc.want)
			}
			if failFirst && (len(pages) != 2 || strings.Contains(pages[1], "formatRow")) {
				t.Errorf("no plain retry after the tie-breaker was refused: %q", pages)
			}
		})
	}
}
