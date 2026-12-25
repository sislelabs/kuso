"use client";

import { Button } from "@/components/ui/button";
import { Select } from "@/components/ui/select";
import { useState } from "react";
import type { SQLColumn, SQLCellValue } from "@/features/projects";
import { inputKindFor, validateCell, toCellValue } from "./cellInput";

// CellEditor is a single grid cell that switches to a type-aware input on
// double-click. On commit it validates, then calls onSave with the { value,
// isNull } wire shape. NULL is a distinct, explicit state (dim "null" token,
// toggled with the ∅ button) — never conflated with an empty string.
export function CellEditor({
  col,
  value,
  isNull,
  onSave,
}: {
  col: SQLColumn;
  value: string;
  isNull: boolean;
  onSave: (v: SQLCellValue) => void;
}) {
  const [editing, setEditing] = useState(false);
  const [draft, setDraft] = useState(value);
  const [draftNull, setDraftNull] = useState(isNull);
  const [err, setErr] = useState<string | null>(null);
  const kind = inputKindFor(col);

  const begin = () => {
    setDraft(value);
    setDraftNull(isNull);
    setErr(null);
    setEditing(true);
  };

  const commit = () => {
    const e = validateCell(col, draft, draftNull);
    if (e) {
      setErr(e);
      return;
    }
    setEditing(false);
    // No-op if unchanged.
    if (draftNull === isNull && draft === value) return;
    onSave(toCellValue(col, draft, draftNull));
  };

  const cancel = () => {
    setEditing(false);
    setErr(null);
  };

  if (!editing) {
    return (
      <div
        className="cursor-text px-2 py-1 text-[var(--text-secondary)] hover:bg-[var(--bg-tertiary)]/40"
        onDoubleClick={begin}
        title="double-click to edit"
      >
        {isNull ? (
          <span className="italic text-[var(--text-tertiary)]">null</span>
        ) : value === "" ? (
          <span className="text-[var(--text-tertiary)]">&nbsp;</span>
        ) : value.length > 200 ? (
          value.slice(0, 200) + "…"
        ) : (
          value
        )}
      </div>
    );
  }

  return (
    <div className="flex flex-col gap-0.5 bg-[var(--bg-primary)] p-1">
      <div className="flex items-center gap-1">
        {col.nullable && (
          <button
            type="button"
            onClick={() => setDraftNull((n) => !n)}
            className={`shrink-0 rounded px-1 text-xs ${
              draftNull
                ? "bg-[var(--warning)]/20 text-[var(--warning)]"
                : "bg-[var(--bg-tertiary)] text-[var(--text-tertiary)]"
            }`}
            title="toggle NULL"
            aria-label="NULL"
            aria-pressed={draftNull}
          >
            ∅
          </button>
        )}
        {draftNull ? (
          <span className="flex-1 px-1 text-xs italic text-[var(--text-tertiary)]">null</span>
        ) : kind === "bool" ? (
          <Select
            size="sm"
            autoFocus
            aria-label={`${col.name} value`}
            value={draft}
            onChange={(e) => setDraft(e.target.value)}
            wrapperClassName="flex-1"
          >
            {draft === "" && <option value="">—</option>}
            <option value="true">true</option>
            <option value="false">false</option>
          </Select>
        ) : kind === "enum" ? (
          <Select
            size="sm"
            autoFocus
            aria-label={`${col.name} value`}
            value={draft}
            onChange={(e) => setDraft(e.target.value)}
            wrapperClassName="flex-1"
          >
            {!(col.enumValues ?? []).includes(draft) && <option value={draft}>{draft || "—"}</option>}
            {(col.enumValues ?? []).map((v) => (
              <option key={v} value={v}>
                {v}
              </option>
            ))}
          </Select>
        ) : kind === "json" ? (
          <textarea
            autoFocus
            aria-label={`${col.name} value`}
            value={draft}
            onChange={(e) => setDraft(e.target.value)}
            rows={3}
            spellCheck={false}
            onKeyDown={(e) => {
              if (e.key === "Escape") cancel();
            }}
            className="flex-1 resize-y rounded border bg-[var(--bg-primary)] px-1 py-0.5 font-mono text-xs"
          />
        ) : (
          <input
            autoFocus
            aria-label={`${col.name} value`}
            type={kind === "number" ? "text" : "text"}
            inputMode={kind === "number" ? "decimal" : undefined}
            value={draft}
            onChange={(e) => setDraft(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "Enter") commit();
              if (e.key === "Escape") cancel();
            }}
            className="flex-1 rounded border bg-[var(--bg-primary)] px-1 py-0.5 font-mono text-xs"
          />
        )}
      </div>
      {err && <span className="px-1 text-xs text-[var(--error)]">{err}</span>}
      <div className="flex justify-end gap-1">
        <Button size="xs" variant="ghost" onClick={cancel} title="Cancel (Esc)">
          Cancel
        </Button>
        <Button size="xs" onClick={commit} title="Save (Enter)">
          Save
        </Button>
      </div>
    </div>
  );
}
