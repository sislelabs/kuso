"use client";

import { Fragment, useDeferredValue, useEffect, useMemo, useRef, useState } from "react";
import { ArrowRight, EyeOff } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { EmptyState } from "@/components/shared/EmptyState";
import { cn } from "@/lib/utils";
import {
  SEVERITIES,
  countBySeverity,
  filterFindings,
  isFixable,
  safeHttpUrl,
  sortFindings,
  type Severity,
  type VulnFinding,
} from "@/features/vulns";
import { SEVERITY_TONE, SeverityBadge } from "./SeverityBadge";

function VulnIdCell({ f }: { f: VulnFinding }) {
  const href = safeHttpUrl(f.primaryURL);
  if (!href) return <span className="font-mono text-xs">{f.vulnId}</span>;
  return (
    <a
      href={href}
      target="_blank"
      rel="noopener noreferrer"
      className="font-mono text-xs text-[var(--accent)] underline-offset-2 hover:underline"
    >
      {f.vulnId}
    </a>
  );
}

function IgnoredMark() {
  return (
    <span
      className="inline-flex items-center gap-0.5 text-xs text-[var(--text-tertiary)]"
      title="Ignored: excluded from the deploy gate and alerts"
    >
      <EyeOff aria-hidden className="h-3 w-3" /> Ignored
    </span>
  );
}

// A module path wraps at its slashes, never mid-word.
function PackageName({ name }: { name: string }) {
  return name.split("/").map((part, i) => (
    <Fragment key={i}>
      {i > 0 && (
        <>
          /<wbr />
        </>
      )}
      {part}
    </Fragment>
  ));
}

function Versions({ f }: { f: VulnFinding }) {
  return (
    <span className="font-mono text-xs break-words">
      {f.installedVersion}{" "}
      <ArrowRight aria-label="fixed in" className="inline h-3 w-3 align-[-1px] text-[var(--text-tertiary)]" />{" "}
      {isFixable(f) ? (
        <span className="text-[var(--success)]">{f.fixedVersion}</span>
      ) : (
        <span className="text-[var(--text-tertiary)]">no fix</span>
      )}
    </span>
  );
}

function FilterChip({
  active,
  onClick,
  children,
  className,
}: {
  active: boolean;
  onClick: () => void;
  children: React.ReactNode;
  className?: string;
}) {
  return (
    <button
      type="button"
      aria-pressed={active}
      onClick={onClick}
      className={cn(
        "inline-flex items-center gap-1 rounded-md border px-2 py-0.5 text-xs transition-colors",
        active
          ? "border-[var(--border-strong)] bg-[var(--bg-tertiary)] text-[var(--text-primary)]"
          : "border-[var(--border-subtle)] text-[var(--text-secondary)] hover:border-[var(--border-strong)]",
        className,
      )}
    >
      {children}
    </button>
  );
}

// A base image can carry 500+ findings, 15k DOM nodes if all are drawn.
const FIRST_ROWS = 100;

export function FindingsTable({
  findings,
  onIgnore,
}: {
  findings: readonly VulnFinding[];
  // Omitted for read-only viewers and for platform images.
  onIgnore?: (f: VulnFinding) => void;
}) {
  const [severities, setSeverities] = useState<ReadonlySet<Severity>>(new Set());
  const [fixableOnly, setFixableOnly] = useState(false);
  const [showIgnored, setShowIgnored] = useState(true);

  const [query, setQuery] = useState("");
  const search = useDeferredValue(query);
  const [showAll, setShowAll] = useState(false);
  const firstRevealed = useRef<HTMLTableRowElement>(null);
  // The button that revealed them is gone, so focus moves to the rows.
  useEffect(() => {
    if (showAll) firstRevealed.current?.focus();
  }, [showAll]);

  const sorted = useMemo(() => sortFindings(findings), [findings]);
  const visible = useMemo(
    () => filterFindings(sorted, { severities, fixableOnly, showIgnored, query: search }),
    [sorted, severities, fixableOnly, showIgnored, search],
  );
  const counts = useMemo(
    () => countBySeverity(filterFindings(findings, { severities: new Set(), fixableOnly, showIgnored, query: search })),
    [findings, fixableOnly, showIgnored, search],
  );

  const rows = showAll ? visible : visible.slice(0, FIRST_ROWS);

  const toggleSeverity = (s: Severity) =>
    setSeverities((prev) => {
      const next = new Set(prev);
      if (next.has(s)) next.delete(s);
      else next.add(s);
      return next;
    });

  return (
    <section className="space-y-3">
      <div className="flex flex-wrap items-center gap-1.5">
        {SEVERITIES.map((s) => (
          <FilterChip
            key={s}
            active={severities.has(s)}
            onClick={() => toggleSeverity(s)}
            className={severities.has(s) ? SEVERITY_TONE[s].text : undefined}
          >
            {s.charAt(0) + s.slice(1).toLowerCase()} <span className="tabular-nums text-[var(--text-tertiary)]">{counts[s]}</span>
          </FilterChip>
        ))}
        <span className="mx-1 h-4 w-px bg-[var(--border-subtle)]" />
        <FilterChip active={fixableOnly} onClick={() => setFixableOnly((v) => !v)}>
          Fixable only
        </FilterChip>
        <FilterChip active={showIgnored} onClick={() => setShowIgnored((v) => !v)}>
          Show ignored
        </FilterChip>
        {findings.length > FIRST_ROWS && (
          <Input
            type="search"
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            aria-label="Filter findings"
            placeholder="Filter by CVE, package or title"
            className="h-8 w-full text-[13px] sm:ml-auto sm:w-64"
          />
        )}
      </div>

      {findings.length === 0 ? (
        <EmptyState size="sm" title="No known vulnerabilities in this image" />
      ) : visible.length === 0 ? (
        <EmptyState size="sm" title="No findings match these filters" />
      ) : (
        <div className="@container overflow-hidden rounded-md border border-[var(--border-subtle)]">
          <Table label="Vulnerabilities">
            <TableHeader>
              <TableRow>
                <TableHead className="w-24 @max-md:hidden">Severity</TableHead>
                <TableHead className="@max-3xl:hidden">Vulnerability</TableHead>
                <TableHead className="w-full">Package and title</TableHead>
                <TableHead className="@max-3xl:hidden">Installed → fixed</TableHead>
                {onIgnore && (
                  <TableHead className="w-20">
                    <span className="sr-only">Actions</span>
                  </TableHead>
                )}
              </TableRow>
            </TableHeader>
            <TableBody>
              {rows.map((f, i) => (
                <TableRow
                  ref={i === FIRST_ROWS ? firstRevealed : undefined}
                  tabIndex={i === FIRST_ROWS ? -1 : undefined}
                  key={`${f.vulnId}|${f.pkgName}|${f.installedVersion}|${f.target ?? ""}`}
                  className={cn(f.ignored && "opacity-60")}
                >
                  <TableCell className="@max-md:hidden">
                    <SeverityBadge severity={f.severity} />
                  </TableCell>
                  <TableCell className="@max-3xl:hidden">
                    <VulnIdCell f={f} />
                    {f.ignored && <IgnoredMark />}
                  </TableCell>
                  <TableCell className="min-w-40 space-y-0.5 whitespace-normal">
                    <div className="flex flex-wrap items-center gap-x-2 text-xs @3xl:hidden">
                      <span className="@md:hidden">
                        <SeverityBadge severity={f.severity} />
                      </span>
                      <VulnIdCell f={f} />
                      {f.ignored && <IgnoredMark />}
                    </div>
                    <div className="break-words font-mono text-xs" title={f.target}>
                      <PackageName name={f.pkgName} />{" "}
                      <span className="font-sans text-[var(--text-tertiary)]">{f.pkgType}</span>
                    </div>
                    {f.title && <div className="line-clamp-2 text-xs text-[var(--text-secondary)]" title={f.title}>{f.title}</div>}
                    <div className="@3xl:hidden">
                      <Versions f={f} />
                    </div>
                  </TableCell>
                  <TableCell className="min-w-44 whitespace-normal @max-3xl:hidden">
                    <Versions f={f} />
                  </TableCell>
                  {onIgnore && (
                    <TableCell className="text-right">
                      {!f.ignored && (
                        <Button variant="ghost" size="xs" onClick={() => onIgnore(f)}>
                          Ignore…
                        </Button>
                      )}
                    </TableCell>
                  )}
                </TableRow>
              ))}
            </TableBody>
          </Table>
          {rows.length < visible.length && (
            <div className="flex flex-wrap items-center justify-between gap-2 border-t border-[var(--border-subtle)] px-3 py-2 text-xs text-[var(--text-secondary)]">
              <span>
                Showing the first {rows.length} of {visible.length}, most severe first.
              </span>
              <Button variant="outline" size="xs" onClick={() => setShowAll(true)}>
                Show all {visible.length}
              </Button>
            </div>
          )}
        </div>
      )}
    </section>
  );
}
