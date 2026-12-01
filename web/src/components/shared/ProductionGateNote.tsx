"use client";

import { Lock } from "lucide-react";
import { useProductionGate } from "@/features/auth";

// Says why the controls below are read-only; nothing for anyone the
// production rule doesn't hold.
export function ProductionGateNote({ project, env, className }: { project: string; env?: string; className?: string }) {
  const reason = useProductionGate(project, env);
  if (!reason) return null;
  return (
    <div className={className}>
      <p
        role="note"
        className="flex items-start gap-2 rounded-md border border-[var(--border-subtle)] bg-[var(--bg-secondary)] px-3 py-2 text-xs text-[var(--text-secondary)]"
      >
        <Lock aria-hidden className="mt-px h-3.5 w-3.5 shrink-0" />
        <span>{reason}</span>
      </p>
    </div>
  );
}
