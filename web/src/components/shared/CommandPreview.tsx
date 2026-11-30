"use client";

import { parseCommand } from "@/lib/command";

// CommandPreview shows, under a command field, the argv that will be
// stored: quoting and the shell wrap are visible before saving.
export function CommandPreview({ value, id }: { value: string; id?: string }) {
  if (!value.trim()) return null;
  const parsed = parseCommand(value);
  if (parsed.kind === "error") {
    return (
      <p id={id} role="alert" className="mt-1 text-xs text-[var(--error)]">
        {parsed.error}.
      </p>
    );
  }
  return (
    <p id={id} className="mt-1 text-xs break-words text-[var(--text-secondary)]">
      Stored as{" "}
      {parsed.argv.map((w, i) => (
        <span key={i}>
          <code className="rounded bg-[var(--bg-tertiary)] px-1 py-px font-mono whitespace-pre-wrap text-[var(--text-primary)]">
            {w === "" ? "(empty)" : w}
          </code>{" "}
        </span>
      ))}
    </p>
  );
}
