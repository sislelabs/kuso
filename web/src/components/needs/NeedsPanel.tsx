"use client";

import { useEffect, useId, useState, useSyncExternalStore, type ReactNode } from "react";
import Link from "next/link";
import { BellOff, CheckCircle2, ChevronDown } from "lucide-react";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover";
import { CopyButton } from "@/components/ui/copy-button";
import { Skeleton } from "@/components/ui/skeleton";
import { cn } from "@/lib/utils";
import { relativeTime } from "@/lib/format";
import { toastError } from "@/lib/errors";
import { useDismissNeed, useNeeds, useRestoreNeed, type NeedFix, type NeedItem, type NeedSeverity } from "@/features/needs";
import { FixButton } from "./FixButton";

const SEVERITY: Record<NeedSeverity, { label: string; dot: string; text: string }> = {
  critical: { label: "Now", dot: "bg-[var(--danger)]", text: "text-[var(--danger)]" },
  high: { label: "Soon", dot: "bg-[var(--warning)]", text: "text-[var(--warning)]" },
  medium: { label: "This week", dot: "bg-[var(--building)]", text: "text-[var(--text-secondary)]" },
  low: { label: "When you can", dot: "bg-[var(--border-strong)]", text: "text-[var(--text-tertiary)]" },
};

// Rows shown before "Show more": three on wide screens, two on phones, so
// the list doesn't push the projects a screen down.
const COLLAPSED = 3;
const COLLAPSED_SMALL = 2;

// The last item count, per viewer, sizes the loading placeholder so the
// page below doesn't jump when the list lands.
const countKey = (project?: string) => `kuso.needs.count${project ? `.${project}` : ""}`;
const noSubscribe = () => () => {};

function readCount(project?: string): number | null {
  try {
    const v = localStorage.getItem(countKey(project));
    const n = v === null ? NaN : Number.parseInt(v, 10);
    return Number.isFinite(n) && n >= 0 ? n : null;
  } catch {
    return null;
  }
}

function writeCount(project: string | undefined, n: number) {
  try {
    localStorage.setItem(countKey(project), String(n));
  } catch {
    // Storage can be blocked; the placeholder falls back to its default.
  }
}

const frame = "mb-6 overflow-hidden rounded-lg border border-[var(--border-default)] bg-[var(--bg-elevated)]";
const headerRow = "flex flex-wrap items-center gap-x-3 gap-y-1 border-b border-[var(--border-subtle)] px-4 py-2.5";
const allClearRow = "flex items-center gap-2 px-4 py-3 text-[13px] text-[var(--text-secondary)]";
const moreRow = "flex w-full items-center justify-center gap-1 border-t border-[var(--border-subtle)] py-2 text-[12px] text-[var(--text-secondary)]";

// NeedsPanel is the "Needs you" list: everything to act on, most urgent
// first, each with its fix. While loading it holds the space the list
// took last time; it renders nothing on a server too old to have the list.
export function NeedsPanel({ project, className }: { project?: string; className?: string }) {
  const [all, setAll] = useState(false);
  const [expanded, setExpanded] = useState(false);
  const listId = useId();
  const q = useNeeds({ project, all });
  const lastCount = useSyncExternalStore(noSubscribe, () => readCount(project), () => null);
  const count = !all ? q.data?.items.length : undefined;
  useEffect(() => {
    if (count !== undefined) writeCount(project, count);
  }, [project, count]);
  if (q.isPending) return <NeedsPlaceholder count={lastCount ?? COLLAPSED + 1} className={className} />;
  if (!q.data) return null;
  const { items, hidden, partial } = q.data;
  const shown = expanded ? items : items.slice(0, COLLAPSED);
  const more = items.length - COLLAPSED;
  const moreSmall = items.length - COLLAPSED_SMALL;

  return (
    <section aria-label="Needs you" className={cn(frame, className)}>
      <header className={headerRow}>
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
        <p className={allClearRow}>
          <CheckCircle2 className="size-4 text-[var(--success)]" aria-hidden />
          Everything you can see is running, backed up and has room to grow.
        </p>
      ) : (
        <ul id={listId} className="divide-y divide-[var(--border-subtle)]">
          {shown.map((it, i) => (
            <NeedRow key={it.id} item={it} className={!expanded && i >= COLLAPSED_SMALL ? "max-sm:hidden" : undefined} />
          ))}
        </ul>
      )}
      {moreSmall > 0 && (
        <button
          type="button"
          aria-expanded={expanded}
          aria-controls={listId}
          onClick={() => setExpanded((v) => !v)}
          className={cn(moreRow, "hover:bg-[var(--bg-tertiary)] hover:text-[var(--text-primary)]", more <= 0 && "sm:hidden")}
        >
          <ChevronDown className={cn("size-3.5 transition-transform", expanded && "rotate-180")} aria-hidden />
          {expanded ? (
            "Show fewer"
          ) : (
            <>
              <span className="sm:hidden">Show {moreSmall} more</span>
              {more > 0 && <span className="max-sm:hidden">Show {more} more</span>}
            </>
          )}
        </button>
      )}
    </section>
  );
}

// NeedsPlaceholder has the loaded panel's shape for `count` items: the
// header, the collapsed rows and the "Show more" bar.
function NeedsPlaceholder({ count, className }: { count: number; className?: string }) {
  const rows = Math.min(count, COLLAPSED);
  return (
    <section aria-label="Needs you" aria-busy="true" className={cn(frame, className)}>
      <header className={headerRow}>
        <h2 className="font-heading text-[14px] font-semibold text-[var(--text-primary)]">Needs you</h2>
        <Skeleton className="h-3 w-40 rounded" />
      </header>
      {rows === 0 ? (
        <div className={allClearRow}>
          <Skeleton className="h-5 w-72 rounded" />
        </div>
      ) : (
        <ul className="divide-y divide-[var(--border-subtle)]">
          {Array.from({ length: rows }, (_, i) => (
            <li key={i} className={cn("flex h-[200px] gap-3 px-4 py-3 sm:h-[126px]", i >= COLLAPSED_SMALL && "max-sm:hidden")}>
              <Skeleton className="mt-1.5 size-2 shrink-0 rounded-full" />
              <div className="flex-1">
                <Skeleton className="h-3.5 w-2/3 rounded" />
                <Skeleton className="mt-2 h-3 w-1/3 rounded" />
                <Skeleton className="mt-3 h-3 w-5/6 rounded" />
                <Skeleton className="mt-4 h-6 w-32 rounded-md" />
              </div>
            </li>
          ))}
        </ul>
      )}
      {count > COLLAPSED_SMALL && (
        <div className={cn(moreRow, count <= COLLAPSED && "sm:hidden")} aria-hidden>
          <span className="invisible">Show more</span>
        </div>
      )}
    </section>
  );
}

function where(it: NeedItem): string {
  const parts = [it.project ?? "kuso", it.service ?? it.addon ?? it.node].filter(Boolean);
  const env = it.env && it.env !== "production" ? ` (${it.env})` : "";
  return parts.join(" / ") + env;
}

// A fix with nothing to press or copy is advice, so it reads as a line
// of text rather than sitting among the buttons.
const isAction = (f: NeedFix) => !!((f.playbook && f.target) || f.link || f.cli);

// withCode renders `backticked` spans in server text as code.
function withCode(text: string): ReactNode[] {
  return text.split(/`([^`\n]+)`/).map((part, i) =>
    i % 2 === 1 ? (
      <code key={i} className="rounded bg-[var(--bg-tertiary)] px-1 py-px font-mono text-[0.92em]">
        {part}
      </code>
    ) : (
      part
    ),
  );
}

function NeedRow({ item, className }: { item: NeedItem; className?: string }) {
  const sev = SEVERITY[item.severity];
  const actions = item.fixes.filter(isAction);
  const hints = item.fixes.filter((f) => !isAction(f));
  return (
    <li className={cn("px-4 py-3", item.hidden && "opacity-60", className)}>
      <div className="flex min-w-0 items-start gap-3">
        <span aria-hidden className={cn("mt-1.5 size-2 shrink-0 rounded-full", sev.dot)} />
        <div className="min-w-0 flex-1">
          <p className="text-[13px] font-medium text-[var(--text-primary)] [overflow-wrap:anywhere]">{withCode(item.title)}</p>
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
          {item.cause && <p className="mt-1.5 text-[12.5px] text-[var(--text-secondary)] [overflow-wrap:anywhere]">{withCode(item.cause)}</p>}
          {hints.map((f) => (
            <p key={f.label} className="mt-1.5 text-[12.5px] text-[var(--text-secondary)] [overflow-wrap:anywhere]">
              <span className="font-medium text-[var(--text-primary)]">{f.label}.</span>
              {f.note && <> {withCode(f.note)}</>}
            </p>
          ))}
          {item.impact && <p className="mt-0.5 text-[12.5px] text-[var(--text-secondary)]">{item.impact}</p>}
          <div className="mt-2 flex flex-wrap items-center gap-2">
            {actions.map((f) =>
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
              ) : null,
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
        aria-label={`Dismiss: ${item.title.replaceAll("`", "")}`}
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
