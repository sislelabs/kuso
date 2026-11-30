"use client";

import { useState } from "react";
import { useQuery, useMutation, useQueryClient } from "@tanstack/react-query";
import { ChevronLeft, ChevronRight, Plus, Trash2, ArrowUp, ArrowDown } from "lucide-react";
import {
  getSQLColumns,
  getSQLRows,
  updateSQLRow,
  deleteSQLRow,
  type SQLColumn,
  type SQLCellValue,
} from "@/features/projects";
import { Skeleton } from "@/components/ui/skeleton";
import { toast } from "sonner";
import { toastError } from "@/lib/errors";
import { CellEditor } from "./CellEditor";
import { InsertRowDialog } from "./InsertRowDialog";
import { ConfirmDialog } from "@/components/shared/ConfirmDialog";
import { ScrollX } from "@/components/ui/scroll-x";
import { QueryErrorState } from "@/components/shared/QueryErrorState";

const PAGE = 100;

// TableGrid renders the paginated, sortable, inline-editable data grid for a
// single table. Editing/insert/delete are gated on the table having a PK
// (server enforces it too); PK-less tables render read-only with a banner.
export function TableGrid({
  project,
  addon,
  schema,
  table,
  database,
}: {
  project: string;
  addon: string;
  schema: string;
  table: string;
  database?: string;
}) {
  const qc = useQueryClient();
  const [page, setPage] = useState(0);
  const [orderBy, setOrderBy] = useState<string>("");
  const [dir, setDir] = useState<"asc" | "desc">("asc");
  const [insertOpen, setInsertOpen] = useState(false);
  const [pendingDelete, setPendingDelete] = useState<Record<string, SQLCellValue> | null>(null);

  // Reset paging/sort when the selected table changes.
  const tableKey = `${schema}.${table}`;
  const [lastKey, setLastKey] = useState(tableKey);
  if (lastKey !== tableKey) {
    setLastKey(tableKey);
    setPage(0);
    setOrderBy("");
    setDir("asc");
  }

  const cols = useQuery({
    queryKey: ["addons", project, addon, database ?? "", "sql", "columns", schema, table],
    queryFn: () => getSQLColumns(project, addon, schema, table, database),
    staleTime: 60_000,
  });

  // With no sort chosen, order by the first primary-key column: an
  // unordered SELECT can come back in a different order after an edit,
  // and row identity here is positional.
  const effectiveOrder = orderBy || (cols.data?.primaryKey?.[0] ?? "");
  const rows = useQuery({
    queryKey: ["addons", project, addon, database ?? "", "sql", "rows", schema, table, page, effectiveOrder, dir],
    queryFn: () =>
      getSQLRows(project, addon, {
        schema,
        table,
        database,
        limit: PAGE,
        offset: page * PAGE,
        orderBy: effectiveOrder || undefined,
        dir: effectiveOrder ? dir : undefined,
      }),
    staleTime: 10_000,
    // Keep the previous page on screen while paging/sorting the SAME
    // table only: another table's rows under this table's header and PK
    // would let an edit or delete hit the wrong row.
    placeholderData: (prev, prevQuery) => {
      const k = prevQuery?.queryKey;
      return k && k[3] === (database ?? "") && k[6] === schema && k[7] === table ? prev : undefined;
    },
  });

  const editable = cols.data?.editable ?? false;
  // Row actions wait for the real rows of the current page/sort.
  const rowActions = editable && !rows.isPlaceholderData;
  const pk = cols.data?.primaryKey ?? [];
  const colByName = new Map<string, SQLColumn>((cols.data?.columns ?? []).map((c) => [c.name, c]));

  const invalidate = () =>
    qc.invalidateQueries({ queryKey: ["addons", project, addon, database ?? "", "sql", "rows", schema, table] });

  const del = useMutation({
    mutationFn: (pkVals: Record<string, SQLCellValue>) =>
      deleteSQLRow(project, addon, schema, table, pkVals, database),
    onSuccess: () => {
      setPendingDelete(null);
      toast.success("Row deleted");
      invalidate();
    },
    onError: (e) => toastError(e, "Delete failed"),
  });

  const update = useMutation({
    mutationFn: (v: {
      pk: Record<string, SQLCellValue>;
      set: Record<string, SQLCellValue>;
    }) => updateSQLRow(project, addon, schema, table, v.pk, v.set, database),
    onSuccess: () => {
      toast.success("Saved");
      invalidate();
    },
    onError: (e) => toastError(e, "Update failed"),
  });

  // Build the PK value map for a given displayed row. Throws if a PK column
  // isn't in the result set (shouldn't happen with SELECT *, but a silent
  // partial PK would produce an opaque server 422 — fail loud instead).
  const pkOf = (rowIdx: number): Record<string, SQLCellValue> => {
    const r = rows.data!;
    const map: Record<string, SQLCellValue> = {};
    for (const col of pk) {
      const ci = r.columns.indexOf(col);
      if (ci < 0) throw new Error(`primary-key column "${col}" missing from result`);
      map[col] = { value: r.rows[rowIdx][ci], isNull: r.nulls[rowIdx][ci] };
    }
    return map;
  };

  // Resolve a row's PK, toasting + returning null on the (shouldn't-happen)
  // missing-column case so callers never fire a malformed write.
  const safePkOf = (rowIdx: number): Record<string, SQLCellValue> | null => {
    try {
      return pkOf(rowIdx);
    } catch (e) {
      toastError(e, "Couldn't resolve the primary key");
      return null;
    }
  };

  const rowKey = (rowIdx: number): string => {
    const r = rows.data;
    if (!r || pk.length === 0) return String(rowIdx);
    const parts: (string | null)[] = [];
    for (const col of pk) {
      const ci = r.columns.indexOf(col);
      if (ci < 0) return String(rowIdx);
      parts.push(r.nulls[rowIdx][ci] ? null : r.rows[rowIdx][ci]);
    }
    return JSON.stringify(parts);
  };

  const toggleSort = (col: string) => {
    if (orderBy !== col) {
      setOrderBy(col);
      setDir("asc");
    } else if (dir === "asc") {
      setDir("desc");
    } else {
      setOrderBy("");
    }
    setPage(0);
  };

  if (cols.isPending || (rows.isPending && !rows.data)) {
    return <Skeleton className="m-3 h-64" />;
  }
  if (rows.isError) {
    return (
      <QueryErrorState className="m-3" what="rows" error={rows.error} onRetry={() => void rows.refetch()} />
    );
  }

  const data = rows.data!;
  const total = data.total;
  const pages = Math.max(1, Math.ceil(total / PAGE));

  return (
    <div className="flex min-h-0 min-w-0 flex-1 flex-col">
      {/* toolbar */}
      <div className="flex items-center justify-between border-b border-[var(--border-subtle)] px-3 py-2">
        <div className="flex items-center gap-2 text-xs text-[var(--text-secondary)]">
          <span className="font-mono text-[var(--text-primary)]">
            {schema === "public" ? table : `${schema}.${table}`}
          </span>
          <span className="text-[var(--text-tertiary)]">· {total} {total === 1 ? "row" : "rows"}</span>
          {!editable && (
            <span className="rounded bg-[var(--bg-tertiary)] px-1.5 py-0.5 text-xs text-[var(--text-secondary)]">
              Read-only: no primary key
            </span>
          )}
        </div>
        {editable && (
          <button
            type="button"
            onClick={() => setInsertOpen(true)}
            className="flex h-7 items-center gap-1 rounded-md border border-[var(--border-subtle)] px-2.5 text-xs font-medium text-[var(--text-secondary)] hover:bg-[var(--bg-tertiary)] hover:text-[var(--text-primary)]"
          >
            <Plus className="h-3 w-3" /> Insert row
          </button>
        )}
      </div>

      {/* grid */}
      <ScrollX label="Table rows" className="min-h-0 flex-1 overflow-y-auto">
        <table className="w-full text-left font-mono text-xs">
          <thead className="sticky top-0 bg-[var(--bg-secondary)] text-[var(--text-tertiary)]">
            <tr>
              {editable && (
                <th className="w-8 border-b border-[var(--border-subtle)] px-2 py-1.5">
                  <span className="sr-only">Row actions</span>
                </th>
              )}
              {data.columns.map((c) => (
                <th
                  key={c}
                  className="border-b border-[var(--border-subtle)] px-2 py-1 font-medium"
                  aria-sort={orderBy === c ? (dir === "asc" ? "ascending" : "descending") : undefined}
                  title={colByName.get(c)?.dataType}
                >
                  <button
                    type="button"
                    onClick={() => toggleSort(c)}
                    className="inline-flex min-h-6 items-center gap-1 rounded-sm hover:text-[var(--text-secondary)]"
                  >
                    {pk.includes(c) && <span className="text-[var(--warning)]">★</span>}
                    {c}
                    {orderBy === c &&
                      (dir === "asc" ? (
                        <ArrowUp className="h-3 w-3" />
                      ) : (
                        <ArrowDown className="h-3 w-3" />
                      ))}
                  </button>
                </th>
              ))}
            </tr>
          </thead>
          <tbody>
            {data.rows.map((row, ri) => (
              <tr
                // Keyed by primary key so an open cell editor stays with its
                // row (and its draft) if a refetch reorders the page.
                key={rowKey(ri)}
                className="group border-b border-[var(--border-subtle)] last:border-b-0 hover:bg-[var(--bg-tertiary)]/30"
              >
                {editable && (
                  <td className="px-2 py-1 align-top">
                    {rowActions && (
                      <button
                        type="button"
                        onClick={() => {
                          const k = safePkOf(ri);
                          if (k) setPendingDelete(k);
                        }}
                        className="opacity-0 transition-opacity group-hover:opacity-100 focus-visible:opacity-100 [@media(hover:none)]:opacity-100"
                        title="Delete row"
                        aria-label="Delete row"
                      >
                        <Trash2 className="h-3 w-3 text-[var(--error)] hover:text-[var(--error)]" />
                      </button>
                    )}
                  </td>
                )}
                {row.map((cell, ci) => {
                  const colName = data.columns[ci];
                  const col = colByName.get(colName);
                  const isNull = data.nulls[ri][ci];
                  return (
                    <td key={ci} className="border-l border-[var(--border-subtle)]/40 px-0 py-0 align-top first:border-l-0">
                      {rowActions && col && !pk.includes(colName) ? (
                        <CellEditor
                          col={col}
                          value={cell}
                          isNull={isNull}
                          onSave={(v) => {
                            const k = safePkOf(ri);
                            if (k) update.mutate({ pk: k, set: { [colName]: v } });
                          }}
                        />
                      ) : (
                        <div className="px-2 py-1 text-[var(--text-secondary)]">
                          {isNull ? (
                            <span className="italic text-[var(--text-tertiary)]">null</span>
                          ) : cell.length > 200 ? (
                            cell.slice(0, 200) + "…"
                          ) : (
                            cell
                          )}
                        </div>
                      )}
                    </td>
                  );
                })}
              </tr>
            ))}
            {data.rows.length === 0 && (
              <tr>
                <td
                  colSpan={data.columns.length + (editable ? 1 : 0)}
                  className="px-3 py-6 text-center text-[var(--text-tertiary)]"
                >
                  no rows
                </td>
              </tr>
            )}
          </tbody>
        </table>
      </ScrollX>

      {/* pagination */}
      <footer className="flex items-center justify-between border-t border-[var(--border-subtle)] bg-[var(--bg-secondary)] px-3 py-1.5 text-xs text-[var(--text-tertiary)] tabular-nums">
        <span>
          {total === 0 ? "0" : `${page * PAGE + 1}–${page * PAGE + data.rows.length}`} of {total}
          <span className="ml-2">· {data.elapsed}</span>
        </span>
        <div className="flex items-center gap-2">
          <button
            type="button"
            disabled={page === 0}
            onClick={() => setPage((p) => Math.max(0, p - 1))}
            aria-label="Previous page"
            className="disabled:opacity-30"
          >
            <ChevronLeft className="h-4 w-4" />
          </button>
          <span>
            {page + 1} / {pages}
          </span>
          <button
            type="button"
            disabled={page + 1 >= pages}
            onClick={() => setPage((p) => p + 1)}
            aria-label="Next page"
            className="disabled:opacity-30"
          >
            <ChevronRight className="h-4 w-4" />
          </button>
        </div>
      </footer>

      <ConfirmDialog
        open={pendingDelete !== null}
        title={`Delete this row from ${schema === "public" ? table : `${schema}.${table}`}?`}
        body={
          pendingDelete && (
            <p className="font-mono text-xs">
              {Object.entries(pendingDelete)
                .map(([k, v]) => `${k} = ${v.isNull ? "NULL" : String(v.value)}`)
                .join(", ")}
            </p>
          )
        }
        confirmLabel="Delete row"
        pending={del.isPending}
        onConfirm={() => {
          if (pendingDelete) del.mutate(pendingDelete);
        }}
        onCancel={() => setPendingDelete(null)}
      />

      {insertOpen && cols.data && (
        <InsertRowDialog
          project={project}
          addon={addon}
          database={database}
          schema={schema}
          table={table}
          columns={cols.data.columns}
          onClose={() => setInsertOpen(false)}
          onInserted={() => {
            setInsertOpen(false);
            invalidate();
          }}
        />
      )}
    </div>
  );
}
