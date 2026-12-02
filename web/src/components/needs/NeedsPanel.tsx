"use client";

import { useState } from "react";
import Link from "next/link";
import { BellOff, CheckCircle2, ChevronDown } from "lucide-react";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover";
import { CopyButton } from "@/components/ui/copy-button";
import { cn } from "@/lib/utils";
import { relativeTime } from "@/lib/format";
import { toastError } from "@/lib/errors";
import { useDismissNeed, useNeeds, useRestoreNeed, type NeedItem, type NeedSeverity } from "@/features/needs";
import { FixButton } from "./FixButton";

const SEVERITY: Record<NeedSeverity, { label: string; dot: string; text: string }> = {
  critical: { label: "Now", dot: "bg-[var(--danger)]", text: "text-[var(--danger)]" },
  high: { label: "Soon", dot: "bg-[var(--warning)]", text: "text-[var(--warning)]" },
  medium: { label: "This week", dot: "bg-[var(--building)]", text: "text-[var(--text-secondary)]" },
  low: { label: "When you can", dot: "bg-[var(--border-strong)]", text: "text-[var(--text-tertiary)]" },
};

const COLLAPSED = 5;

// NeedsPanel is the "Needs you" list: everything to act on, most urgent
// first, each with its fix. It renders nothing while loading or on a
// server too old to have the list.
export function NeedsPanel({ project, className }: { project?: string; className?: string }) {
  const [all, setAll] = useState(false);
  const [expanded, setExpanded] = useState(false);
  const q = useNeeds({ project, all });
  if (!q.data) return null;
  const { items, hidden, partial } = q.data;
  const shown = expanded ? items : items.slice(0, COLLAPSED);

  return (
    <section aria-label="Needs you" className={cn("mb-6 overflow-hidden rounded-lg border border-[var(--border-default)] bg-[var(--bg-elevated)]", className)}>
      <header className="flex flex-wrap items-center gap-x-3 gap-y-1 border-b border-[var(--border-subtle)] px-4 py-2.5">
        <h2 className="font-heading text-[14px] font-semibold text-[var(--text-primary)]">Needs you</h2>
        <span className="text-[12px] text-[var(--text-tertiary)]">
          {items.length === 0 ? "Nothing to do" : `${q.data.total} thing${q.data.total === 1 ? "" : "s"}, most urgent first`}
        </span>
        {hidden > 0 && (
          <button
            type="button"
            onClick={() => setAll((v) => !v)}
            className="ml-auto text-[12px] text-[var(--text-secondary)] underline-offset-2 hover:text-[var(--text-primary)] hover:underline"
          >
            {all ? "Hide dismissed" : `Show ${hidden} dismissed`}
          </button>
        )}
      </header>
      {partial && partial.length > 0 && (
        <p className="border-b border-[var(--border-subtle)] px-4 py-2 text-[12px] text-[var(--warning)]">
          Couldn&apos;t check {partial.join(", ")} just now, so something may be missing.
        </p>
      )}
      {items.length === 0 ? (
        <p className="flex items-center gap-2 px-4 py-3 text-[13px] text-[var(--text-secondary)]">
          <CheckCircle2 className="size-4 text-[var(--success)]" aria-hidden />
          Everything you can see is running, backed up and has room to grow.
        </p>
      ) : (
        <ul className="divide-y divide-[var(--border-subtle)]">
          {shown.map((it) => (
            <NeedRow key={it.id} item={it} />
          ))}
        </ul>
      )}
      {items.length > COLLAPSED && (
        <button
          type="button"
          onClick={() => setExpanded((v) => !v)}
          className="flex w-full items-center justify-center gap-1 border-t border-[var(--border-subtle)] py-2 text-[12px] text-[var(--text-secondary)] hover:bg-[var(--bg-tertiary)] hover:text-[var(--text-primary)]"
        >
          <ChevronDown className={cn("size-3.5 transition-transform", expanded && "rotate-180")} aria-hidden />
          {expanded ? "Show fewer" : `Show ${items.length - COLLAPSED} more`}
        </button>
      )}
    </section>
  );
}

function where(it: NeedItem): string {
  const parts = [it.project ?? "kuso", it.service ?? it.addon ?? it.node].filter(Boolean);
  const env = it.env && it.env !== "production" ? ` (${it.env})` : "";
  return parts.join(" / ") + env;
}

function NeedRow({ item }: { item: NeedItem }) {
  const sev = SEVERITY[item.severity];
  return (
    <li className={cn("px-4 py-3", item.hidden && "opacity-60")}>
      <div className="flex min-w-0 items-start gap-3">
        <span aria-hidden className={cn("mt-1.5 size-2 shrink-0 rounded-full", sev.dot)} />
        <div className="min-w-0 flex-1">
          <p className="text-[13px] font-medium text-[var(--text-primary)] [overflow-wrap:anywhere]">{item.title}</p>
          <p className="mt-0.5 text-[12px] text-[var(--text-tertiary)]">
            <span className={cn("font-medium", sev.text)}>{sev.label}</span>
            <span className="px-1.5">·</span>
            {where(item)}
            {item.since && (
              <>
                <span className="px-1.5">·</span>
                since {relativeTime(item.since)}
              </>
            )}
          </p>
          {item.cause && <p className="mt-1.5 text-[12.5px] text-[var(--text-secondary)] [overflow-wrap:anywhere]">{item.cause}</p>}
          {item.impact && <p className="mt-0.5 text-[12.5px] text-[var(--text-secondary)]">{item.impact}</p>}
          <div className="mt-2 flex flex-wrap items-center gap-2">
            {item.fixes.map((f) =>
              f.playbook && f.target ? (
                <FixButton key={f.label} playbook={f.playbook} target={f.target} label={f.label} safe={f.safe} />
              ) : f.link ? (
                <Link
                  key={f.label}
                  href={f.link}
                  className="inline-flex h-6 items-center rounded-md border border-[var(--border-subtle)] px-2 text-xs font-medium text-[var(--text-primary)] hover:bg-[var(--bg-tertiary)]"
                  title={f.note}
                >
                  {f.label}
                </Link>
              ) : f.cli ? (
                <span key={f.label} className="inline-flex h-6 max-w-full items-center gap-1 rounded-md bg-[var(--bg-tertiary)] pl-2 font-mono text-[11px] text-[var(--text-secondary)]" title={f.label}>
                  <span className="truncate">{f.cli}</span>
                  <CopyButton value={f.cli} size="xs" />
                </span>
              ) : (
                <span key={f.label} className="text-xs text-[var(--text-secondary)]" title={f.note}>
                  {f.label}
                </span>
              ),
            )}
            <DismissMenu item={item} />
          </div>
        </div>
      </div>
    </li>
  );
}

function DismissMenu({ item }: { item: NeedItem }) {
  const dismiss = useDismissNeed();
  const restore = useRestoreNeed();
  if (item.hidden) {
    return (
      <button
        type="button"
        onClick={() => restore.mutate(item.id, { onError: (e) => toastError(e, "Couldn't show it again") })}
        className="ml-auto text-xs text-[var(--text-tertiary)] hover:text-[var(--text-primary)]"
      >
        Show again
      </button>
    );
  }
  const pick = (forDuration?: string) =>
    dismiss.mutate({ id: item.id, for: forDuration }, { onError: (e) => toastError(e, "Couldn't dismiss it") });
  const option = "block w-full rounded px-2 py-1.5 text-left text-[13px] text-[var(--text-primary)] hover:bg-[var(--bg-tertiary)]";
  return (
    <Popover>
      <PopoverTrigger
        aria-label={`Dismiss: ${item.title}`}
        className="ml-auto inline-flex h-6 items-center gap-1 rounded-md px-1.5 text-xs text-[var(--text-tertiary)] hover:bg-[var(--bg-tertiary)] hover:text-[var(--text-primary)]"
      >
        <BellOff className="size-3.5" aria-hidden />
        Dismiss
      </PopoverTrigger>
      <PopoverContent className="w-56 p-1">
        <button type="button" className={option} onClick={() => pick("1h")}>
          Snooze 1 hour
        </button>
        <button type="button" className={option} onClick={() => pick("1d")}>
          Snooze 1 day
        </button>
        <button type="button" className={option} onClick={() => pick("7d")}>
          Snooze 1 week
        </button>
        <button type="button" className={option} onClick={() => pick()}>
          Dismiss until it happens again
        </button>
      </PopoverContent>
    </Popover>
  );
}
