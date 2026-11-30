"use client";

import { Select } from "@/components/ui/select";
import { useState } from "react";
import { X } from "lucide-react";
import { Dialog, DialogContent, DialogTitle } from "@/components/ui/dialog";
import { insertSQLRow, type SQLColumn, type SQLCellValue } from "@/features/projects";
import { Button } from "@/components/ui/button";
import { useMutation } from "@tanstack/react-query";
import { toast } from "sonner";
import { toastError } from "@/lib/errors";
import { inputKindFor, validateCell, toCellValue } from "./cellInput";

// Per-field draft state. omit=true means "don't send this column" → the DB
// applies its default (or NULL). That's distinct from sending an explicit
// NULL, which a column with a non-null default needs to actually be nulled.
interface FieldState {
  raw: string;
  isNull: boolean;
  omit: boolean;
}

export function InsertRowDialog({
  project,
  addon,
  schema,
  table,
  database,
  columns,
  onClose,
  onInserted,
}: {
  database?: string;
  project: string;
  addon: string;
  schema: string;
  table: string;
  columns: SQLColumn[];
  onClose: () => void;
  onInserted: () => void;
}) {
  const [fields, setFields] = useState<Record<string, FieldState>>(() => {
    const init: Record<string, FieldState> = {};
    for (const c of columns) {
      // Default to omitting columns that have a DB default (incl. serial
      // PKs) so the common case "just fill the real columns" works.
      init[c.name] = { raw: "", isNull: false, omit: !!c.default };
    }
    return init;
  });
  const [errs, setErrs] = useState<Record<string, string>>({});

  const set = (name: string, patch: Partial<FieldState>) =>
    setFields((f) => ({ ...f, [name]: { ...f[name], ...patch } }));

  const insert = useMutation({
    mutationFn: () => {
      const values: Record<string, SQLCellValue> = {};
      const nextErrs: Record<string, string> = {};
      for (const c of columns) {
        const fs = fields[c.name];
        if (fs.omit) continue;
        const e = validateCell(c, fs.raw, fs.isNull);
        if (e) nextErrs[c.name] = e;
        else values[c.name] = toCellValue(c, fs.raw, fs.isNull);
      }
      if (Object.keys(nextErrs).length) {
        setErrs(nextErrs);
        throw new Error("Fix the highlighted fields");
      }
      setErrs({});
      return insertSQLRow(project, addon, schema, table, values, database);
    },
    onSuccess: () => {
      toast.success("Row inserted");
      onInserted();
    },
    onError: (e) => toastError(e, "Insert failed"),
  });

  // A half-filled row survives a stray click outside; Escape and the
  // buttons still close it.
  const dirty = Object.values(fields).some((f) => f.raw !== "" || f.isNull);

  return (
    <Dialog
      open
      disablePointerDismissal={dirty}
      onOpenChange={(open) => {
        if (!open) onClose();
      }}
    >
      <DialogContent
        showCloseButton={false}
        className="flex max-h-[80vh] max-w-lg flex-col gap-0 overflow-hidden rounded-lg bg-[var(--bg-primary)] p-0 sm:max-w-lg"
      >
          <header className="flex items-center justify-between border-b border-[var(--border-subtle)] px-4 py-3">
            <DialogTitle className="text-sm font-medium text-[var(--text-primary)]">
              Insert a row into <span className="font-mono">{schema === "public" ? table : `${schema}.${table}`}</span>
            </DialogTitle>
            <button type="button" onClick={onClose} aria-label="Close">
              <X className="h-4 w-4 text-[var(--text-tertiary)]" />
            </button>
          </header>

          <div className="min-h-0 flex-1 space-y-2 overflow-y-auto p-4">
            {columns.map((c) => {
              const fs = fields[c.name];
              const kind = inputKindFor(c);
              return (
                <div key={c.name} className="grid grid-cols-[140px_1fr] items-start gap-2">
                  <p className="pt-1.5 font-mono text-xs text-[var(--text-secondary)]">
                    {c.name}
                    <span className="block text-xs text-[var(--text-tertiary)]">
                      {c.dataType}
                      {c.default ? " · has default" : c.nullable ? " · nullable" : " · required"}
                    </span>
                  </p>
                  <div className="space-y-0.5">
                    <div className="flex items-center gap-1">
                      <label className="flex items-center gap-1 font-mono text-xs text-[var(--text-tertiary)]">
                        <input
                          type="checkbox"
                          checked={fs.omit}
                          onChange={(e) => set(c.name, { omit: e.target.checked })}
                        />
                        default
                      </label>
                      {!fs.omit && c.nullable && (
                        <button
                          type="button"
                          onClick={() => set(c.name, { isNull: !fs.isNull })}
                          className={`rounded px-1 text-xs ${
                            fs.isNull
                              ? "bg-[var(--warning-subtle)] text-[var(--warning)]"
                              : "bg-[var(--bg-tertiary)] text-[var(--text-tertiary)]"
                          }`}
                        >
                          null
                        </button>
                      )}
                    </div>
                    {!fs.omit && !fs.isNull &&
                      (kind === "bool" || kind === "enum" ? (
                        <Select
                          size="sm"
                          aria-label={c.name}
                          value={fs.raw}
                          onChange={(e) => set(c.name, { raw: e.target.value })}
                          className="font-mono"
                        >
                          <option value="">—</option>
                          {(kind === "bool" ? ["true", "false"] : c.enumValues ?? []).map((v) => (
                            <option key={v} value={v}>
                              {v}
                            </option>
                          ))}
                        </Select>
                      ) : kind === "json" ? (
                        <textarea
                          aria-label={c.name}
                          value={fs.raw}
                          onChange={(e) => set(c.name, { raw: e.target.value })}
                          rows={2}
                          spellCheck={false}
                          placeholder="{}"
                          className="w-full resize-y rounded border border-[var(--border-subtle)] bg-[var(--bg-primary)] px-1.5 py-1 font-mono text-xs"
                        />
                      ) : (
                        <input
                          aria-label={c.name}
                          value={fs.raw}
                          onChange={(e) => set(c.name, { raw: e.target.value })}
                          inputMode={kind === "number" ? "decimal" : undefined}
                          className="w-full rounded border border-[var(--border-subtle)] bg-[var(--bg-primary)] px-1.5 py-1 font-mono text-xs"
                        />
                      ))}
                    {errs[c.name] && (
                      <span className="text-xs text-[var(--error)]">{errs[c.name]}</span>
                    )}
                  </div>
                </div>
              );
            })}
          </div>

          <footer className="flex justify-end gap-2 border-t border-[var(--border-subtle)] px-4 py-3">
            <Button size="sm" variant="ghost" onClick={onClose}>
              Cancel
            </Button>
            <Button size="sm" onClick={() => insert.mutate()} disabled={insert.isPending}>
              {insert.isPending ? "Inserting…" : "Insert"}
            </Button>
          </footer>
      </DialogContent>
    </Dialog>
  );
}
