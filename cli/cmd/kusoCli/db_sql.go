// `kuso db` SQL read/query subcommands — a thin CLI over the addon SQL
// browser surface. Read-only: list tables, introspect columns, page rows,
// and run an arbitrary read-only SELECT. The destructive grid-editor row
// mutations (insert/update/delete) are deliberately NOT exposed here.
//
//   kuso db tables  <project> <addon> [-o json]
//   kuso db columns <project> <addon> --table t [--schema s] [-o json]
//   kuso db rows    <project> <addon> --table t [--schema s] [--limit N] [-o json]
//   kuso db sql     <project> <addon> "SELECT ..." [--limit N] [-o json]
//
// Every subcommand is admin-gated server-side (same secret-bearing-read
// boundary as env values); you get a 403 otherwise. Registered onto the
// existing dbCmd (defined in db.go, same package) via init().

package kusoCli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"

	"kuso/pkg/kusoApi"

	"github.com/olekukonko/tablewriter"
	"github.com/spf13/cobra"
)

var (
	sqlSchema   string
	sqlTable    string
	sqlLimit    int
	sqlOffset   int
	sqlDatabase string // optional logical-DB override (multi-DB addons)
)

var dbTablesCmd = &cobra.Command{
	Use:   "tables <project> <addon>",
	Short: "List the addon database's user tables",
	Long: `List the base tables in an addon's database (pg_catalog and
information_schema are filtered out). Requires the project admin role.`,
	Args: cobra.ExactArgs(2),
	Example: `  kuso db tables shop db
  kuso db tables shop db -o json | jq -r '.[].name'`,
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		resp, err := api.SQLTables(args[0], args[1], sqlDatabase)
		if err := checkRespErr(resp, err); err != nil {
			return sqlErrHint(args[0], args[1], fmt.Errorf("list tables: %w", err))
		}
		var items []map[string]any
		if err := json.Unmarshal(resp.Body(), &items); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
		switch outputFormat {
		case "json":
			return jsonOut(items)
		case "table", "":
			t := tablewriter.NewWriter(os.Stdout)
			t.SetHeader([]string{"SCHEMA", "TABLE"})
			for _, it := range items {
				t.Append([]string{asString(it["schema"]), asString(it["name"])})
			}
			t.Render()
			return nil
		default:
			return fmt.Errorf("unsupported output format %q", outputFormat)
		}
	},
}

var dbColumnsCmd = &cobra.Command{
	Use:   "columns <project> <addon> <table> [--schema <schema>]",
	Short: "Show a table's columns, types, and primary key",
	Long: `Introspect one table's columns (name, type, nullability, default,
enum values) plus its primary key. --schema defaults to "public".
Requires the project admin role.`,
	Args: cobra.RangeArgs(2, 3),
	Example: `  kuso db columns shop db users
  kuso db columns shop db --table users --schema public -o json`,
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		table, err := tableArg(cmd, args)
		if err != nil {
			return err
		}
		resp, err := api.SQLColumns(args[0], args[1], sqlSchema, table, sqlDatabase)
		if err := checkRespErr(resp, err); err != nil {
			return sqlErrHint(args[0], args[1], fmt.Errorf("list columns: %w", err))
		}
		var data map[string]any
		if err := json.Unmarshal(resp.Body(), &data); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
		switch outputFormat {
		case "json":
			return jsonOut(data)
		case "table", "":
			pk := map[string]bool{}
			for _, c := range asAnySlice(data["primaryKey"]) {
				pk[asString(c)] = true
			}
			t := tablewriter.NewWriter(os.Stdout)
			t.SetHeader([]string{"COLUMN", "TYPE", "NULLABLE", "PK", "DEFAULT"})
			for _, cv := range asAnySlice(data["columns"]) {
				c, ok := cv.(map[string]any)
				if !ok {
					continue
				}
				name := asString(c["name"])
				pkMark := ""
				if pk[name] {
					pkMark = "yes"
				}
				t.Append([]string{
					name,
					sqlTypeText(c),
					boolText(c["nullable"]),
					pkMark,
					asString(c["default"]),
				})
			}
			t.Render()
			return nil
		default:
			return fmt.Errorf("unsupported output format %q", outputFormat)
		}
	},
}

var dbRowsCmd = &cobra.Command{
	Use:   "rows <project> <addon> <table> [--schema <schema>] [--limit N]",
	Short: "Page rows from a single table",
	Long: `Fetch a page of rows from one table. --schema defaults to "public",
--limit defaults to the server's page size (100, max 1000). Renders a
table by default; wide tables wrap badly, so -o json is often nicer (and
is the stable shape for scripts). Requires the project admin role.`,
	Args: cobra.RangeArgs(2, 3),
	Example: `  kuso db rows shop db --table users
  kuso db rows shop db --table users --limit 10 -o json | jq '.rows'`,
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		table, err := tableArg(cmd, args)
		if err != nil {
			return err
		}
		resp, err := api.SQLRows(args[0], args[1], sqlSchema, table, sqlLimit, sqlOffset, sqlDatabase)
		if err := checkRespErr(resp, err); err != nil {
			return sqlErrHint(args[0], args[1], fmt.Errorf("fetch rows: %w", err))
		}
		var data map[string]any
		if err := json.Unmarshal(resp.Body(), &data); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
		switch outputFormat {
		case "json":
			return jsonOut(data)
		case "table", "":
			// Same {columns, rows, truncated} wire shape as `db sql`;
			// same renderer, same JSON fallback for odd shapes.
			if !renderSQLTable(os.Stdout, data) {
				return jsonOut(data)
			}
			return nil
		default:
			return fmt.Errorf("unsupported output format %q", outputFormat)
		}
	},
}

var dbSQLCmd = &cobra.Command{
	Use:   "sql <project> <addon> <query> [--limit N]",
	Short: "Run a read-only SELECT against an addon database",
	Long: `Run an arbitrary read-only SELECT against an addon's database. The
query executes inside a read-only transaction server-side; writes and a
handful of high-blast-radius builtins (pg_read_file, dblink, COPY, …) are
rejected. --limit caps the returned rows (default 100, max 1000).
A query of "-" is read from stdin.

With -o json, numeric and boolean columns come back as JSON numbers and
booleans, SQL NULL as null, and "types" names each column's type.

Requires the project admin role.`,
	Args: cobra.ExactArgs(3),
	Example: `  kuso db sql shop db "SELECT 1 AS ok"
  kuso db sql shop db "SELECT id, email FROM users" --limit 20
  kuso db sql shop db "SELECT count(*) FROM users" -o json
  kuso db sql shop db - < report.sql`,
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		query := args[2]
		if query == "-" {
			b, err := io.ReadAll(sqlStdin)
			if err != nil {
				return fmt.Errorf("read stdin: %w", err)
			}
			query = string(b)
		}
		resp, err := api.SQLQuery(args[0], args[1], kusoApi.SQLQueryRequest{
			Query: query,
			Limit: sqlLimit,
		}, sqlDatabase)
		if err := checkRespErr(resp, err); err != nil {
			return sqlErrHint(args[0], args[1], fmt.Errorf("run query: %w", err))
		}
		var data map[string]any
		if err := json.Unmarshal(resp.Body(), &data); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
		switch outputFormat {
		case "json":
			typedSQLRows(data)
			return jsonOut(data)
		case "table", "":
			if !renderSQLTable(os.Stdout, data) {
				return jsonOut(data)
			}
			return nil
		default:
			return fmt.Errorf("unsupported output format %q", outputFormat)
		}
	},
}

var sqlStdin io.Reader = os.Stdin

// sqlErrHint adds the next step to a db read error: the addons that do
// exist when the named one doesn't, and the write paths when a write hit
// the read-only transaction.
func sqlErrHint(project, addon string, err error) error {
	var ae *apiError
	if !errors.As(err, &ae) {
		return err
	}
	switch {
	case ae.status == http.StatusNotFound:
		resp, lerr := api.GetAddonsForProject(project)
		if lerr != nil || resp.StatusCode() >= 300 {
			return err
		}
		names := shortServiceNames(resp.Body(), project)
		if len(names) == 0 {
			return fmt.Errorf("%w\n%s has no addons", err, project)
		}
		return fmt.Errorf("%w\naddons in %s: %s", err, project, strings.Join(names, ", "))
	case strings.Contains(ae.msg, "25006") || strings.Contains(ae.msg, "read-only transaction"):
		return fmt.Errorf("%w\ndb sql only reads. To write, open a client on a tunnel: kuso db connect %s %s --exec\nor run a job in the app's image: kuso run %s <service> -- <command>", err, project, addon, project)
	}
	return err
}

// typedSQLRows rewrites the string cells of a query result in place: SQL
// NULL becomes null, and a cell of a numeric or boolean column (by the
// server's "types") becomes a JSON number or boolean. Numbers stay exact
// (json.Number), so an INT8 past 2^53 or a NUMERIC keeps its digits.
func typedSQLRows(data map[string]any) {
	types := asAnySlice(data["types"])
	nulls := asAnySlice(data["nulls"])
	for r, rv := range asAnySlice(data["rows"]) {
		cells := asAnySlice(rv)
		rowNulls := []any(nil)
		if r < len(nulls) {
			rowNulls = asAnySlice(nulls[r])
		}
		for c, cell := range cells {
			if c < len(rowNulls) {
				if isNull, _ := rowNulls[c].(bool); isNull {
					cells[c] = nil
					continue
				}
			}
			s, ok := cell.(string)
			if !ok || c >= len(types) {
				continue
			}
			switch sqlTypeClass(asString(types[c])) {
			case "number":
				if validJSONNumber(s) {
					cells[c] = json.Number(s)
				}
			case "bool":
				if b, err := strconv.ParseBool(s); err == nil {
					cells[c] = b
				}
			}
		}
	}
}

// sqlTypeClass sorts a Postgres (lib/pq) or ClickHouse type name into
// "number", "bool" or "" for everything kept as text.
func sqlTypeClass(t string) string {
	for _, w := range []string{"Nullable(", "LowCardinality("} {
		if strings.HasPrefix(t, w) && strings.HasSuffix(t, ")") {
			t = t[len(w) : len(t)-1]
		}
	}
	switch strings.ToUpper(t) {
	case "INT2", "INT4", "INT8", "FLOAT4", "FLOAT8", "NUMERIC", "OID":
		return "number"
	case "BOOL":
		return "bool"
	}
	for _, p := range []string{"Int", "UInt", "Float", "Decimal"} {
		if strings.HasPrefix(t, p) {
			return "number"
		}
	}
	return ""
}

func validJSONNumber(s string) bool {
	if s == "" || !(s[0] == '-' || s[0] >= '0' && s[0] <= '9') {
		return false
	}
	var n json.Number
	return json.Unmarshal([]byte(s), &n) == nil
}

// renderSQLTable renders the SQL-browser wire shape {columns, rows,
// truncated} as a table to w. Returns false when data isn't that shape
// (missing rows key, empty columns) so the caller can fall back to JSON
// — we never silently drop a differently-shaped response. Shared by
// `db sql` and `db rows`, which speak the same shape.
func renderSQLTable(w io.Writer, data map[string]any) bool {
	cols := asAnySlice(data["columns"])
	if _, ok := data["rows"]; !ok || len(cols) == 0 {
		return false
	}
	header := make([]string, len(cols))
	for i, c := range cols {
		header[i] = asString(c)
	}
	t := tablewriter.NewWriter(w)
	t.SetHeader(header)
	for _, rv := range asAnySlice(data["rows"]) {
		cells := asAnySlice(rv)
		row := make([]string, len(header))
		for i := range header {
			if i < len(cells) {
				row[i] = asString(cells[i])
			}
		}
		t.Append(row)
	}
	t.Render()
	if b, ok := data["truncated"].(bool); ok && b {
		fmt.Fprintln(os.Stderr, truncatedHint(len(asAnySlice(data["rows"]))))
	}
	return true
}

// sqlTypeText renders a column's display type, preferring the enum type
// name (udtName) for USER-DEFINED columns so an enum shows as its type
// rather than a bare "USER-DEFINED".
func sqlTypeText(c map[string]any) string {
	dt := asString(c["dataType"])
	if dt == "USER-DEFINED" {
		if udt := asString(c["udtName"]); udt != "" {
			return udt
		}
	}
	return dt
}

// asAnySlice coerces a decoded JSON value to []any, returning nil for
// any other shape (absent key, null, wrong type) so callers can range
// over it safely.
func asAnySlice(v any) []any {
	if arr, ok := v.([]any); ok {
		return arr
	}
	return nil
}

var dbDatabasesCmd = &cobra.Command{
	Use:   "databases <project> <addon>",
	Short: "List the logical databases on a postgres addon's server",
	Long: `One postgres addon is one SERVER, which can hold many logical
databases (multi-tenant platforms create one per tenant). List them here,
then aim any other db subcommand at one with --database.`,
	Args: cobra.ExactArgs(2),
	Example: `  kuso db databases shop stores
  kuso db tables shop stores --database store_acme
  kuso db sql shop stores "SELECT count(*) FROM orders" --database store_acme`,
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		resp, err := api.SQLDatabases(args[0], args[1])
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("list databases: %w", err)
		}
		var out struct {
			Databases []string `json:"databases"`
		}
		if err := json.Unmarshal(resp.Body(), &out); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
		switch outputFormat {
		case "json":
			return jsonOut(out.Databases)
		case "table", "":
			t := tablewriter.NewWriter(os.Stdout)
			t.SetHeader([]string{"DATABASE"})
			for _, d := range out.Databases {
				t.Append([]string{d})
			}
			t.Render()
			return nil
		default:
			return fmt.Errorf("unsupported output format %q", outputFormat)
		}
	},
}

func init() {
	dbColumnsCmd.Flags().StringVar(&sqlSchema, "schema", "public", "table schema")
	dbColumnsCmd.Flags().StringVar(&sqlTable, "table", "", "table name (or give it as the third argument)")

	dbRowsCmd.Flags().StringVar(&sqlSchema, "schema", "public", "table schema")
	dbRowsCmd.Flags().StringVar(&sqlTable, "table", "", "table name (or give it as the third argument)")
	dbRowsCmd.Flags().IntVar(&sqlLimit, "limit", 0, "max rows to return (0 = server default 100, max 1000)")
	// The client and server have always taken an offset; the sole caller
	// passed a literal 0, so tables past the 1000-row cap were
	// unpageable from the CLI.
	dbRowsCmd.Flags().IntVar(&sqlOffset, "offset", 0, "rows to skip (paging: --limit 1000 --offset 1000)")

	dbSQLCmd.Flags().IntVar(&sqlLimit, "limit", 0, "max rows to return (0 = server default 100, max 1000)")

	// -o output format for the SQL read subcommands. dbCmd doesn't define a
	// persistent --output (it's a connection command group), so scope the
	// flag to each SQL subcommand that renders structured output.
	for _, c := range []*cobra.Command{dbTablesCmd, dbColumnsCmd, dbRowsCmd, dbSQLCmd, dbDatabasesCmd} {
		c.Flags().StringVarP(&outputFormat, "output", "o", "table", "output format [table, json]")
	}
	// --database on every read subcommand: aim it at one logical DB of a
	// multi-DB addon (see `kuso db databases`). Empty = the addon default.
	for _, c := range []*cobra.Command{dbTablesCmd, dbColumnsCmd, dbRowsCmd, dbSQLCmd} {
		c.Flags().StringVar(&sqlDatabase, "database", "", "logical database to target (default: the addon's own)")
	}

	dbCmd.AddCommand(dbTablesCmd)
	dbCmd.AddCommand(dbColumnsCmd)
	dbCmd.AddCommand(dbRowsCmd)
	dbCmd.AddCommand(dbSQLCmd)
	dbCmd.AddCommand(dbDatabasesCmd)
}

// tableArg is the table from the third positional or --table; agents
// reach for `kuso db columns <p> <addon> users` first.
func tableArg(cmd *cobra.Command, args []string) (string, error) {
	if len(args) < 3 {
		if sqlTable == "" {
			return "", asUsage(fmt.Errorf("name the table: %s %s %s <table>", cmd.CommandPath(), args[0], args[1]))
		}
		return sqlTable, nil
	}
	if sqlTable != "" && sqlTable != args[2] {
		return "", asUsage(fmt.Errorf("table given twice: %q and --table %q", args[2], sqlTable))
	}
	return args[2], nil
}

// truncatedHint says the result was cut at n rows and how to see more:
// a larger --limit up to the server's 1000, past that a narrower query.
func truncatedHint(n int) string {
	if n >= 1000 {
		return fmt.Sprintf("[kuso] showing the first %d rows, the most one query returns; narrow it with WHERE, or page with LIMIT/OFFSET in the query", n)
	}
	return fmt.Sprintf("[kuso] showing the first %d rows; pass a larger --limit (up to 1000) to fetch more", n)
}
