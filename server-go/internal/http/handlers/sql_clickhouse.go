package handlers

// ClickHouse support for the read-only SQL query runner (POST /sql/query).
//
// The Postgres path (pgConn + database/sql + a read-only tx) doesn't apply to
// ClickHouse: there's no information_schema-style read-only transaction and the
// dangerous builtins differ. Instead we run the query over ClickHouse's HTTP
// interface (8123) — the same interface `kuso db connect` tunnels — with:
//   - readonly=2 (allow SELECT + change settings, forbid all writes/DDL),
//   - a hard max_execution_time, and
//   - a builtin denylist for the file()/url()/remote()/*(...) table functions
//     that would let a SELECT read the filesystem or reach the network.
//
// Only the raw query runner is wired for ClickHouse. The row/column data
// browser (SQLRows/SQLColumns/…) stays Postgres-only — it's built on
// pg_catalog/information_schema introspection that has no clean CH analogue.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/addons"
	"kuso/server/internal/httpx"
)

// chConnInfo is the HTTP connection detail for a ClickHouse addon, read from
// its <release>-conn secret.
type chConnInfo struct {
	baseURL  string // http://host:port
	user     string
	password string
	database string
	// external: the host came from a user-supplied conn value
	// (spec.external), so it may point anywhere in the cluster.
	external bool
}

// chHTTPClient picks the client for info. External addons go through the
// SSRF-safe client: their CLICKHOUSE_HOST is user input, and with the
// in-cluster default client it reached prometheus, the registry or any
// other in-cluster HTTP service. Managed addons live in-cluster by
// definition, so they keep the plain client.
func chHTTPClient(info chConnInfo, timeout time.Duration) *http.Client {
	if info.external {
		return httpx.SSRFSafeNoRedirectClient(timeout)
	}
	return http.DefaultClient
}

// chErrorText returns a non-200 ClickHouse response body only when it
// looks like a ClickHouse error ("Code: N. DB::Exception: …" or the
// X-ClickHouse-Exception-Code header). Anything else is some other HTTP
// server's body, which must not be echoed back to the caller.
func chErrorText(resp *http.Response, body []byte) string {
	msg := strings.TrimSpace(string(body))
	if resp.Header.Get("X-ClickHouse-Exception-Code") != "" || strings.HasPrefix(msg, "Code: ") {
		if len(msg) > 4096 {
			msg = msg[:4096]
		}
		return msg
	}
	return fmt.Sprintf("clickhouse: unexpected HTTP %d from the server (not a ClickHouse response)", resp.StatusCode)
}

// clickhouseConnInfo returns (info, true) if the addon's conn secret looks like
// a ClickHouse addon (has CLICKHOUSE_HOST), else (_, false). Mirrors how the
// CLI's localDSNFromSecret discriminates by which canonical key is present.
func (h *BackupsHandler) clickhouseConnInfo(ctx context.Context, project, addon string) (chConnInfo, bool, error) {
	// Ownership-checked resolution + per-project execution namespace —
	// same rationale as pgConn (see ownedAddon).
	cr, ns, err := h.ownedAddon(ctx, project, addon)
	if err != nil {
		return chConnInfo{}, false, err
	}
	connSecret := addons.ConnSecretName(cr.Name)
	sec, err := h.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, connSecret, metav1.GetOptions{})
	if err != nil {
		return chConnInfo{}, false, err
	}
	host := string(sec.Data["CLICKHOUSE_HOST"])
	if host == "" {
		return chConnInfo{}, false, nil // not a clickhouse addon
	}
	host = addons.QualifyInClusterHost(host, ns)
	port := string(sec.Data["CLICKHOUSE_HTTP_PORT"])
	if port == "" {
		port = "8123"
	}
	info := chConnInfo{
		baseURL:  fmt.Sprintf("http://%s:%s", host, port),
		user:     valueOr(string(sec.Data["CLICKHOUSE_USER"]), "default"),
		password: string(sec.Data["CLICKHOUSE_PASSWORD"]),
		database: string(sec.Data["CLICKHOUSE_DATABASE"]),
		external: cr.Spec.External != nil,
	}
	return info, true, nil
}

func valueOr(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

// chFuncCallRe matches a name, quoted or not, followed by an open paren,
// i.e. a function call; ClickHouse accepts `file ('x')` too.
var chFuncCallRe = regexp.MustCompile("(?:`([^`]*)`|([a-z0-9_]+))\\s*\\(")

// blockedFunctions maps a lowercased ClickHouse function name to the reason it
// is denied. These reach the filesystem or the network (SSRF / local file
// read), which readonly mode does NOT block (readonly only stops writes).
var blockedFunctions = map[string]string{
	"file":                    "filesystem access (file table function)",
	"url":                     "outbound network (url table function)",
	"urlcluster":              "outbound network (urlCluster table function)",
	"remote":                  "outbound network (remote table function)",
	"remotesecure":            "outbound network (remoteSecure table function)",
	"cluster":                 "outbound network (cluster table function)",
	"clusterallreplicas":      "outbound network (clusterAllReplicas table function)",
	"mysql":                   "outbound network (mysql table function)",
	"postgresql":              "outbound network (postgresql table function)",
	"mongodb":                 "outbound network (mongodb table function)",
	"redis":                   "outbound network (redis table function)",
	"jdbc":                    "outbound network (jdbc table function)",
	"odbc":                    "outbound network (odbc table function)",
	"s3":                      "outbound network (s3 table function)",
	"s3cluster":               "outbound network (s3Cluster table function)",
	"hdfs":                    "outbound network (hdfs table function)",
	"hdfscluster":             "outbound network (hdfsCluster table function)",
	"azureblobstorage":        "outbound network (azureBlobStorage table function)",
	"deltalake":               "outbound network (deltaLake table function)",
	"iceberg":                 "outbound network (iceberg table function)",
	"filecluster":             "filesystem access (fileCluster function)",
	"executable":              "filesystem access (executable function)",
	"sqlite":                  "filesystem access (sqlite function)",
	"catboostevaluate":        "filesystem access (catboostEvaluate function)",
	"gcs":                     "outbound network (gcs table function)",
	"gcscluster":              "outbound network (gcsCluster table function)",
	"cosn":                    "outbound network (cosn table function)",
	"oss":                     "outbound network (oss table function)",
	"azureblobstoragecluster": "outbound network (azureBlobStorageCluster table function)",
	"icebergs3":               "outbound network (icebergS3 table function)",
	"icebergs3cluster":        "outbound network (icebergS3Cluster table function)",
	"icebergazure":            "outbound network (icebergAzure table function)",
	"icebergazurecluster":     "outbound network (icebergAzureCluster table function)",
	"iceberghdfs":             "outbound network (icebergHDFS table function)",
	"iceberghdfscluster":      "outbound network (icebergHDFSCluster table function)",
	"iceberglocal":            "outbound network (icebergLocal table function)",
	"icebergcluster":          "outbound network (icebergCluster table function)",
	"deltalakes3":             "outbound network (deltaLakeS3 table function)",
	"deltalakes3cluster":      "outbound network (deltaLakeS3Cluster table function)",
	"deltalakeazure":          "outbound network (deltaLakeAzure table function)",
	"deltalakeazurecluster":   "outbound network (deltaLakeAzureCluster table function)",
	"deltalakelocal":          "outbound network (deltaLakeLocal table function)",
	"deltalakecluster":        "outbound network (deltaLakeCluster table function)",
	"hudi":                    "outbound network (hudi table function)",
	"hudicluster":             "outbound network (hudiCluster table function)",
	"paimon":                  "outbound network (paimon table function)",
	"paimons3":                "outbound network (paimonS3 table function)",
	"paimonazure":             "outbound network (paimonAzure table function)",
	"paimonhdfs":              "outbound network (paimonHDFS table function)",
	"paimonlocal":             "outbound network (paimonLocal table function)",
	"paimoncluster":           "outbound network (paimonCluster table function)",
	"paimons3cluster":         "outbound network (paimonS3Cluster table function)",
	"paimonazurecluster":      "outbound network (paimonAzureCluster table function)",
	"paimonhdfscluster":       "outbound network (paimonHDFSCluster table function)",
	"arrowflight":             "outbound network (arrowFlight table function)",
	"ytsaurus":                "outbound network (ytsaurus table function)",
	"input":                   "input() table function",
}

// chSettingsRe matches the bareword SETTINGS keyword, not a quoted name.
var chSettingsRe = regexp.MustCompile("(?i)(?:^|[^`\\w])settings(?:[^`\\w]|$)")

// chFileClauseRe matches the keywords that read or write a server file.
var chFileClauseRe = regexp.MustCompile("(?:^|[^`\\w])(infile|outfile)(?:[^`\\w]|$)")

// blockedClickHouseClause rejects query-level clauses the read browser must not
// allow. Today that's a SETTINGS clause: under readonly=2 the user can raise
// settings other than readonly, and combined with the subquery LIMIT wrap a
// crafted `…) SETTINGS max_execution_time=0 --` would remove our resource caps
// (unbounded scan → DoS).
func blockedClickHouseClause(q string) string {
	code, refused := sqlCode(q, dialectClickHouse)
	if refused != "" {
		return refused
	}
	if chSettingsRe.MatchString(code) {
		return "query-level SETTINGS is not allowed in the SQL browser"
	}
	return ""
}

// blockedClickHouseBuiltin rejects the SELECT-shaped table functions that reach
// the filesystem or the network. readonly=2 already forbids table functions, so
// this is defence-in-depth.
func blockedClickHouseBuiltin(q string) string {
	code, refused := sqlCode(q, dialectClickHouse)
	if refused != "" {
		return refused
	}
	code = strings.ToLower(code)
	for _, m := range chFuncCallRe.FindAllStringSubmatch(code, -1) {
		if m[1] == "?" {
			return "an escaped function name"
		}
		if reason, bad := blockedFunctions[m[1]+m[2]]; bad {
			return reason
		}
	}
	switch m := chFileClauseRe.FindStringSubmatch(code); {
	case m == nil:
	case m[1] == "infile":
		return "filesystem access (INFILE)"
	default:
		return "filesystem access (INTO OUTFILE)"
	}
	return ""
}

// runClickHouseQuery executes a read-only query over the ClickHouse HTTP
// interface and returns the columns + string rows, capped at `limit`. It sets
// readonly=2 + max_execution_time server-side so a hostile query can't write
// or run unbounded. Uses JSONCompact so we get typed columns without guessing
// delimiters.
func (h *BackupsHandler) runClickHouseQuery(ctx context.Context, info chConnInfo, query string, limit int) (SQLQueryResponse, int, error) {
	// We enforce the row cap by wrapping the user's query in
	// `SELECT * FROM (…) LIMIT n`. That's precise (URL max_result_rows only
	// caps at block granularity), but it also means the user string is
	// concatenated inside our parens — so a query like `SELECT 1) SETTINGS
	// max_execution_time=0 --` could close the subquery early and append an
	// OUTER settings clause. Under readonly=2 a user may raise settings other
	// than `readonly` itself, so that would defeat our max_execution_time /
	// max_result_rows caps (an unbounded scan → DoS). A read browser never
	// needs a query-level SETTINGS clause, so we reject it outright, which
	// closes the breakout regardless of how the query is shaped.
	if reason := blockedClickHouseClause(query); reason != "" {
		return SQLQueryResponse{}, http.StatusForbidden, fmt.Errorf("query rejected: %s", reason)
	}
	wrapped := fmt.Sprintf("SELECT * FROM (\n%s\n) LIMIT %d", strings.TrimRight(strings.TrimSpace(query), ";"), limit+1)

	q := url.Values{}
	if info.database != "" {
		q.Set("database", info.database)
	}
	q.Set("default_format", "JSONCompact")
	// readonly=2: SELECT-only + may set session settings, but no INSERT/ALTER/
	// CREATE/DROP/etc. max_execution_time bounds runtime. max_result_rows is a
	// second belt on top of our LIMIT wrap.
	q.Set("readonly", "2")
	q.Set("max_execution_time", "5")
	q.Set("max_result_rows", fmt.Sprintf("%d", limit+1))
	q.Set("result_overflow_mode", "break")

	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, info.baseURL+"/?"+q.Encode(), strings.NewReader(wrapped))
	if err != nil {
		return SQLQueryResponse{}, http.StatusBadGateway, err
	}
	req.Header.Set("Content-Type", "text/plain")
	if info.user != "" {
		req.Header.Set("X-ClickHouse-User", info.user)
	}
	if info.password != "" {
		req.Header.Set("X-ClickHouse-Key", info.password)
	}

	resp, err := chHTTPClient(info, 0).Do(req)
	if err != nil {
		return SQLQueryResponse{}, http.StatusBadGateway, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20)) // 8 MiB cap
	if resp.StatusCode != http.StatusOK {
		// ClickHouse returns a plaintext error body; surface it as a 422 so the
		// client shows the DB message (bad SQL, readonly violation, etc.).
		return SQLQueryResponse{}, http.StatusUnprocessableEntity, fmt.Errorf("%s", chErrorText(resp, body))
	}

	out, err := parseClickHouseJSONCompact(body, limit)
	if err != nil {
		return SQLQueryResponse{}, http.StatusBadGateway, err
	}
	return out, http.StatusOK, nil
}

// parseClickHouseJSONCompact turns a ClickHouse JSONCompact body into the
// shared SQLQueryResponse (string columns + string rows). We requested limit+1
// rows; if we got more than `limit`, mark Truncated and drop the extra.
func parseClickHouseJSONCompact(body []byte, limit int) (SQLQueryResponse, error) {
	var doc struct {
		Meta []struct {
			Name string `json:"name"`
			Type string `json:"type"`
		} `json:"meta"`
		Data [][]json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return SQLQueryResponse{}, fmt.Errorf("parse clickhouse response: %w", err)
	}
	out := SQLQueryResponse{Columns: make([]string, len(doc.Meta)), Types: make([]string, len(doc.Meta))}
	for i, m := range doc.Meta {
		out.Columns[i], out.Types[i] = m.Name, m.Type
	}
	rows := doc.Data
	if len(rows) > limit {
		out.Truncated = true
		rows = rows[:limit]
	}
	out.Rows = make([][]string, 0, len(rows))
	out.Nulls = make([][]bool, 0, len(rows))
	for _, r := range rows {
		sr := make([]string, len(r))
		nr := make([]bool, len(r))
		for i, cell := range r {
			sr[i] = stringifyJSONCell(cell)
			nr[i] = strings.TrimSpace(string(cell)) == "null"
		}
		out.Rows = append(out.Rows, sr)
		out.Nulls = append(out.Nulls, nr)
	}
	return out, nil
}

// stringifyJSONCell renders one JSONCompact cell as a plain string: JSON
// strings are unquoted; everything else (numbers, bools, nulls, nested
// arrays/objects) is passed through as its compact JSON text. Matches the
// "browsing, not aggregating" contract of stringifyCell on the pg path.
func stringifyJSONCell(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "null" {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	return trimmed
}

// ---------------------------------------------------------------------------
// Structured data browser (read-only) for ClickHouse addons.
//
// ClickHouse maps onto the browser's "schema.table" model as database.table.
// It supports full READ (tables, columns, paginated rows) but NOT the editor's
// row-write model: UPDATE/DELETE in ClickHouse are asynchronous, partition-
// rewriting ALTER … mutations, not transactional single-row edits, and there's
// no RETURNING. So CH tables are surfaced as read-only (Editable=false, same as
// a Postgres table with no primary key), and the write endpoints reject CH with
// a clear message rather than faking a dangerous mutation.
// ---------------------------------------------------------------------------

// chSelect runs a read query (readonly=2) and returns the parsed JSONCompact
// result. Shared by the introspection helpers below and the rows browser.
func (h *BackupsHandler) chSelect(ctx context.Context, info chConnInfo, sqlText string) (SQLQueryResponse, error) {
	return h.chSelectParams(ctx, info, sqlText, nil)
}

// chSelectParams is chSelect with ClickHouse query parameters: each
// params[k] binds to a {k:Type} placeholder in sqlText, sent as the
// param_k URL value so values never enter the SQL text.
func (h *BackupsHandler) chSelectParams(ctx context.Context, info chConnInfo, sqlText string, params map[string]string) (SQLQueryResponse, error) {
	q := url.Values{}
	for k, v := range params {
		q.Set("param_"+k, v)
	}
	if info.database != "" {
		q.Set("database", info.database)
	}
	q.Set("default_format", "JSONCompact")
	q.Set("readonly", "2")
	q.Set("max_execution_time", "10")

	reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, info.baseURL+"/?"+q.Encode(), strings.NewReader(sqlText))
	if err != nil {
		return SQLQueryResponse{}, err
	}
	req.Header.Set("Content-Type", "text/plain")
	if info.user != "" {
		req.Header.Set("X-ClickHouse-User", info.user)
	}
	if info.password != "" {
		req.Header.Set("X-ClickHouse-Key", info.password)
	}
	resp, err := chHTTPClient(info, 0).Do(req)
	if err != nil {
		return SQLQueryResponse{}, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if resp.StatusCode != http.StatusOK {
		return SQLQueryResponse{}, fmt.Errorf("%s", chErrorText(resp, body))
	}
	return parseClickHouseJSONCompact(body, 1<<30)
}

// chIdentifier quotes a ClickHouse identifier (database/table/column) with
// backticks. ClickHouse processes backslash escapes inside backtick-quoted
// identifiers (like string literals), so a trailing `\` would escape the
// closing backtick and break out — we must escape backslash BEFORE the
// backtick. pq.QuoteIdentifier (double-quotes) is
// wrong for ClickHouse. Callers still pass only allowlisted (exists-checked)
// identifiers; this is belt-and-suspenders.
func chIdentifier(id string) string {
	id = strings.ReplaceAll(id, "\\", "\\\\")
	id = strings.ReplaceAll(id, "`", "\\`")
	return "`" + id + "`"
}

// clickhouseTableExists confirms database.table is a real table.
func (h *BackupsHandler) clickhouseTableExists(ctx context.Context, info chConnInfo, database, table string) (bool, error) {
	out, err := h.chSelectParams(ctx, info,
		"SELECT count() FROM system.tables WHERE database = {db:String} AND name = {tbl:String}",
		map[string]string{"db": database, "tbl": table})
	if err != nil {
		return false, err
	}
	if len(out.Rows) == 0 || len(out.Rows[0]) == 0 {
		return false, nil
	}
	return out.Rows[0][0] != "0" && out.Rows[0][0] != "", nil
}

// clickhouseColumns introspects a table via system.columns and returns the
// shared columnsResponse. Nullability + enum values are derived from the CH
// type string. Editable is always false — see the file header.
func (h *BackupsHandler) clickhouseColumns(ctx context.Context, info chConnInfo, database, table string) (columnsResponse, error) {
	res, err := h.chSelectParams(ctx, info, `SELECT name, type, default_expression, is_in_primary_key, position
		FROM system.columns
		WHERE database = {db:String} AND table = {tbl:String}
		ORDER BY position`,
		map[string]string{"db": database, "tbl": table})
	if err != nil {
		return columnsResponse{}, err
	}
	var out columnsResponse
	for _, r := range res.Rows {
		if len(r) < 5 {
			continue
		}
		name, chType, def, isPK, pos := r[0], r[1], r[2], r[3], r[4]
		ci := columnInfo{
			Name:     name,
			DataType: chType,
			UDTName:  chType,
			Nullable: strings.Contains(chType, "Nullable("),
			Default:  def,
		}
		if n, perr := strconv.Atoi(pos); perr == nil {
			ci.Ordinal = n
		}
		if vals, ok := parseClickHouseEnum(chType); ok {
			ci.IsEnum = true
			ci.EnumValues = vals
		}
		out.Columns = append(out.Columns, ci)
		if isPK == "1" {
			out.PrimaryKey = append(out.PrimaryKey, name)
		}
	}
	// ClickHouse tables are not row-editable via this browser (async ALTER
	// mutations, no single-row transactional writes). Surface as read-only.
	out.Editable = false
	return out, nil
}

// parseClickHouseEnum extracts the labels of an Enum8/Enum16 type, e.g.
// Enum8('a' = 1, 'b' = 2) → ["a","b"]. Handles the enum wrapped in
// Nullable(...) / LowCardinality(...) too, since we scan for "Enum".
func parseClickHouseEnum(chType string) ([]string, bool) {
	i := strings.Index(chType, "Enum")
	if i < 0 {
		return nil, false
	}
	open := strings.Index(chType[i:], "(")
	if open < 0 {
		return nil, false
	}
	rest := chType[i+open+1:]
	end := strings.LastIndex(rest, ")")
	if end < 0 {
		return nil, false
	}
	var labels []string
	for _, part := range strings.Split(rest[:end], ",") {
		part = strings.TrimSpace(part)
		// each part is 'label' = N — take the quoted label
		if q1 := strings.Index(part, "'"); q1 >= 0 {
			if q2 := strings.Index(part[q1+1:], "'"); q2 >= 0 {
				labels = append(labels, part[q1+1:q1+1+q2])
			}
		}
	}
	return labels, len(labels) > 0
}

// clickhouseTieBreak returns the ORDER BY expressions that make a sorted page
// order total (see pageOrder). A ClickHouse primary key isn't unique, so
// MergeTree tables tie on the row's physical position after it. Views and the
// other engines have no such column and tie on the whole row's content.
func (h *BackupsHandler) clickhouseTieBreak(ctx context.Context, info chConnInfo, database, table, orderBy string, pk []string) []string {
	var out []string
	for _, c := range pk {
		if c != orderBy {
			out = append(out, chIdentifier(c))
		}
	}
	res, err := h.chSelectParams(ctx, info,
		"SELECT engine FROM system.tables WHERE database = {db:String} AND name = {tbl:String}",
		map[string]string{"db": database, "tbl": table})
	if err == nil && len(res.Rows) == 1 && len(res.Rows[0]) == 1 && strings.HasSuffix(res.Rows[0][0], "MergeTree") {
		return append(out, "_part", "_part_offset")
	}
	return append(out, "formatRowNoNewline('RowBinary', *)")
}

// clickhouseRows renders a paginated single-table read. dir/orderBy are already
// validated (orderBy must be a real column). Returns the shared rowsResponse.
func (h *BackupsHandler) clickhouseRows(ctx context.Context, info chConnInfo, database, table, orderBy, dir string, pk []string, limit, offset int) (rowsResponse, error) {
	q := chIdentifier(database) + "." + chIdentifier(table)
	// limit+1 to detect truncation, matching the pg path.
	page := func(order []string) string {
		var b strings.Builder
		fmt.Fprintf(&b, "SELECT * FROM %s", q)
		for i, expr := range order {
			sep := ", "
			if i == 0 {
				sep = " ORDER BY "
			}
			fmt.Fprintf(&b, "%s%s %s", sep, expr, validClickHouseDir(dir))
		}
		fmt.Fprintf(&b, " LIMIT %d OFFSET %d", limit+1, offset)
		if len(order) == 0 {
			// Parallel readers return an unsorted scan in a different
			// order each time.
			b.WriteString(" SETTINGS max_threads = 1")
		}
		return b.String()
	}
	var order []string
	if orderBy != "" {
		order = append([]string{chIdentifier(orderBy)}, h.clickhouseTieBreak(ctx, info, database, table, orderBy, pk)...)
	}
	res, err := h.chSelect(ctx, info, page(order))
	if err != nil && len(order) > 1 && ctx.Err() == nil {
		// The tie-breaker must not make a table unreadable.
		res, err = h.chSelect(ctx, info, page(order[:1]))
	}
	if err != nil {
		return rowsResponse{}, err
	}
	out := rowsResponse{Columns: res.Columns, Rows: [][]string{}, Nulls: [][]bool{}}
	for i, r := range res.Rows {
		if i >= limit {
			out.Truncated = true
			break
		}
		nulls := make([]bool, len(r))
		if i < len(res.Nulls) {
			copy(nulls, res.Nulls[i])
		}
		out.Rows = append(out.Rows, r)
		out.Nulls = append(out.Nulls, nulls)
	}

	// Total row count for pagination.
	cnt, cerr := h.chSelect(ctx, info, "SELECT count() FROM "+q)
	if cerr == nil && len(cnt.Rows) > 0 && len(cnt.Rows[0]) > 0 {
		if n, perr := strconv.Atoi(cnt.Rows[0][0]); perr == nil {
			out.Total = n
		}
	}
	return out, nil
}

func validClickHouseDir(dir string) string {
	if strings.EqualFold(strings.TrimSpace(dir), "desc") {
		return "DESC"
	}
	return "ASC"
}
