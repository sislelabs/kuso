"use client";

import { Lock, Send } from "lucide-react";
import { useProductionRule } from "@/features/auth";
import { setRequestMode, useRequestMode } from "@/lib/requestMode";
import { Button } from "@/components/ui/button";

// Says why the controls below are read-only, and lets an editor ask for the
// change instead: in request mode the controls open and what the production
// rule refuses becomes a change request. Nothing for anyone the rule doesn't
// hold.
export function ProductionGateNote({ project, env, className }: { project: string; env?: string; className?: string }) {
  const reason = useProductionRule(project, env);
  const requesting = useRequestMode(project);
  if (!reason) return null;
  return (
    <div className={className}>
      <div
        role="note"
        className="flex flex-wrap items-center gap-x-3 gap-y-2 rounded-md border border-[var(--border-subtle)] bg-[var(--bg-secondary)] px-3 py-2 text-xs text-[var(--text-secondary)]"
      >
        {requesting ? (
          <Send aria-hidden className="h-3.5 w-3.5 shrink-0" />
        ) : (
          <Lock aria-hidden className="h-3.5 w-3.5 shrink-0" />
        )}
        <span className="min-w-0 flex-1 basis-60">
          {requesting
            ? "Requesting changes: what you change in production is sent to the project admins, and made when one approves it."
            : reason}
        </span>
        <Button size="sm" variant="secondary" onClick={() => setRequestMode(project, !requesting)}>
          {requesting ? "Stop requesting" : "Request changes"}
        </Button>
      </div>
    </div>
  );
}
