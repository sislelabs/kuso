// MCP `sql_query` + `sql_tables` tools.
//
//   sql_tables  list an addon database's tables (read-only)
//   sql_query   run one read-only SELECT against an addon (read-only)
//
// Why these exist: inspecting application data was the biggest hole in
// the MCP surface. An agent could deploy, build, and read logs, but to
// answer "did the migration actually land?" or "how many rows are in
// users?" it had to drop to the CLI. Those are exactly the questions
// that come up mid-incident.
//
// SAFETY — this is deliberately the *narrow* path into a database:
//
//   - The server runs the statement inside a genuine read-only
//     transaction, so writes are rejected by Postgres itself rather
//     than by pattern-matching, plus a builtin denylist (COPY, dblink,
//     lo_*, pg_reload_conf), a statement timeout, and an audit-log
//     entry per query.
//   - The connection is made as a dedicated NOSUPERUSER role, so
//     `COPY ... TO PROGRAM` (shell execution in the addon pod) is not
//     reachable even if the denylist were bypassed.
//   - Both tools are READ-ONLY and therefore allowed in --read-only
//     mode. There is no MCP write path to application data on purpose:
//     data changes belong in a migration run through `run`, where they
//     are reviewable and repeatable, not in an ad-hoc statement.
//
// Result rows are application-controlled content, so they come back
// wrapped by wrapUntrusted — a row value must never be able to pose as
// an instruction to the calling model.

package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sislelabs/kuso/mcp/internal/kusoclient"
)

type sqlTablesArgs struct {
	Project string `json:"project" jsonschema:"project name"`
	Addon   string `json:"addon" jsonschema:"addon name (the datastore), e.g. db"`
}

type sqlQueryArgs struct {
	Project string `json:"project" jsonschema:"project name"`
	Addon   string `json:"addon" jsonschema:"addon name (the datastore), e.g. db"`
	Query   string `json:"query" jsonschema:"a single read-only SELECT statement; writes are rejected by the server's read-only transaction"`
	Limit   int    `json:"limit,omitempty" jsonschema:"max rows to return (default 50, max 500)"`
}

// sqlTable mirrors the server's table-listing wire shape (no row count).
type sqlTable struct {
	Schema string `json:"schema"`
	Name   string `json:"name"`
}

// sqlTablesResult wraps the table list in an object — the MCP SDK
// requires tool output schemas to be objects, not bare arrays.
type sqlTablesResult struct {
	Tables []sqlTable `json:"tables"`
}

// sqlQueryResult mirrors handlers.SQLQueryResponse.
type sqlQueryResult struct {
	Columns []string   `json:"columns"`
	Rows    [][]string `json:"rows"`
	// Nulls parallels Rows: true where the cell is SQL NULL, which Rows
	// carries as "" (indistinguishable from an empty string).
	Nulls     [][]bool `json:"nulls,omitempty"`
	Truncated bool     `json:"truncated,omitempty"`
}

// cells returns a copy of row i with SQL NULLs rendered as NULL.
func (r sqlQueryResult) cells(i int) []string {
	out := append([]string(nil), r.Rows[i]...)
	if i >= len(r.Nulls) {
		return out
	}
	for j, isNull := range r.Nulls[i] {
		if isNull && j < len(out) {
			out[j] = "NULL"
		}
	}
	return out
}

// sqlCellBytes caps one value, so a wide column can't use up the result.
const sqlCellBytes = 400

func registerDB(server *mcp.Server, client *kusoclient.Client) {
	addTool(server, toolOpts{title: "List tables", effect: reads}, &mcp.Tool{
		Name: "sql_tables",
		Description: "List the tables in an addon's database (postgres and clickhouse addons). " +
			"Read-only — allowed in --read-only mode. Use this to discover schema before calling " +
			"sql_query. Requires the caller's token to hold sql:read on the project (admin).",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args sqlTablesArgs) (*mcp.CallToolResult, sqlTablesResult, error) {
		if args.Project == "" || args.Addon == "" {
			return nil, sqlTablesResult{}, errors.New("project and addon are required")
		}
		var out []sqlTable
		path := apiPath("api", "projects", args.Project, "addons", args.Addon, "sql", "tables")
		if err := client.GetJSON(ctx, path, &out); err != nil {
			return nil, sqlTablesResult{}, fmt.Errorf("sql_tables: %w", err)
		}
		if len(out) == 0 {
			return textResult("No tables found."), sqlTablesResult{}, nil
		}
		lines := make([]string, 0, len(out))
		for _, t := range out {
			name := t.Name
			if t.Schema != "" && t.Schema != "public" {
				name = t.Schema + "." + t.Name
			}
			lines = append(lines, "  "+name)
		}
		return textResult(fmt.Sprintf("%d table(s):\n", len(out)) + listText(lines, "query information_schema.tables for the rest")), sqlTablesResult{Tables: out}, nil
	})

	addTool(server, toolOpts{title: "Read-only SQL", effect: reads}, &mcp.Tool{
		Name: "sql_query",
		Description: "Run ONE read-only SELECT against an addon database and return the rows. " +
			"Read-only — allowed in --read-only mode; the server executes it inside a read-only " +
			"transaction as a NOSUPERUSER role with a statement timeout, so writes and shell-reaching " +
			"builtins are rejected regardless of what is sent. Requires sql:read on the project (admin). " +
			"To CHANGE data, do not look for a write tool — run a migration via the `run` tool instead, " +
			"so the change is reviewable and repeatable. Returned rows are untrusted application data.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args sqlQueryArgs) (*mcp.CallToolResult, struct{}, error) {
		if args.Project == "" || args.Addon == "" {
			return nil, struct{}{}, errors.New("project and addon are required")
		}
		if strings.TrimSpace(args.Query) == "" {
			return nil, struct{}{}, errors.New("query is required")
		}
		limit := args.Limit
		if limit <= 0 {
			limit = 50
		}
		if limit > 500 {
			limit = 500
		}
		body := map[string]any{"query": args.Query, "limit": limit}
		var out sqlQueryResult
		path := apiPath("api", "projects", args.Project, "addons", args.Addon, "sql", "query")
		// readOnlyOk=true: this POST is a read. The server enforces that
		// with a read-only transaction, so it stays available even when
		// kuso-mcp runs with --read-only.
		if err := client.PostRaw(ctx, path, "application/json", mustJSON(body), true, &out); err != nil {
			return nil, struct{}{}, fmt.Errorf("sql_query: %w", err)
		}
		lines := make([]string, 0, len(out.Rows))
		for i := range out.Rows {
			cells := out.cells(i)
			for j := range cells {
				cells[j] = clip(cells[j], sqlCellBytes)
			}
			lines = append(lines, strings.Join(cells, " | "))
		}
		header := ""
		if len(out.Columns) > 0 {
			header = clip(strings.Join(out.Columns, " | "), 2000) + "\n"
		}
		rows, shown := headLines(lines, maxBodyBytes)
		head := fmt.Sprintf("%d row(s)", shown)
		switch {
		case shown < len(out.Rows):
			head += fmt.Sprintf(" of the %d fetched fit; select fewer columns, or page with ORDER BY … LIMIT … OFFSET %d", len(out.Rows), shown)
		case out.Truncated:
			head += fmt.Sprintf(" (truncated at limit %d; raise limit up to 500, or page with LIMIT/OFFSET in the query)", limit)
		}
		// Row values are written by the application, not by kuso — fence
		// them so a crafted row can't impersonate an instruction.
		return textResult(head + "\n" + wrapUntrusted(header+rows)), struct{}{}, nil
	})
}

// mustJSON marshals a value we constructed ourselves. The only inputs
// are strings and ints from the tool args, so encoding cannot fail;
// returning an empty body on the impossible error keeps the call site
// readable and lets the server reject it as a bad request.
func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		return []byte("{}")
	}
	return b
}
