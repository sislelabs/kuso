"use client";

import { useEffect, useMemo, useState } from "react";
import { useInfiniteQuery } from "@tanstack/react-query";
import { RefreshCw } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Select } from "@/components/ui/select";
import { Skeleton } from "@/components/ui/skeleton";
import { QueryErrorState } from "@/components/shared/QueryErrorState";
import { TimeRangePicker } from "@/components/shared/TimeRangePicker";
import { useEnvironments } from "@/features/projects";
import { collectionNote, listRequests, REQUEST_LOG_DOC, type HTTPRequest, type RequestFilters } from "@/features/requests/api";
import { serviceEnvOptions } from "@/lib/env-group";
import { formatLatency } from "@/lib/format";
import { formatAbsoluteTime } from "@/lib/format-time";
import { cn } from "@/lib/utils";
import { ScrollX } from "@/components/ui/scroll-x";

const RANGES = ["1h", "24h", "7d"] as const;
const METHODS = ["GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS"];
const STATUSES = [
  { value: "4xx,5xx", label: "All errors" },
  { value: "5xx", label: "5xx" },
  { value: "4xx", label: "4xx" },
  { value: "3xx", label: "3xx" },
  { value: "2xx", label: "2xx" },
];
const DURATIONS = [
  { value: 0, label: "Any duration" },
  { value: 500, label: "500 ms or more" },
  { value: 1000, label: "1 s or more" },
  { value: 5000, label: "5 s or more" },
];

// ServiceRequestsPanel lists the HTTP requests recorded at the ingress:
// errors and slow ones always, the rest sampled.
export function ServiceRequestsPanel({
  project,
  service,
  defaultEnv = "",
}: {
  project: string;
  service: string;
  defaultEnv?: string;
}) {
  const [since, setSince] = useState<(typeof RANGES)[number]>("24h");
  const [pickedEnv, setEnv] = useState(defaultEnv);
  const [status, setStatus] = useState("");
  const [method, setMethod] = useState("");
  const [minMs, setMinMs] = useState(0);
  const [pathInput, setPath] = useState("");
  const [path, setSearchedPath] = useState("");
  useEffect(() => {
    const t = setTimeout(() => setSearchedPath(pathInput), 300);
    return () => clearTimeout(t);
  }, [pathInput]);
  const envs = useEnvironments(project);
  const envOptions = useMemo(() => serviceEnvOptions(envs.data ?? [], `${project}-${service}`), [envs.data, project, service]);
  const env = envOptions.length < 2 ? "" : pickedEnv;
  const filters: RequestFilters = { since, env, status, method, path, minMs };
  const filtered = !!(status || method || path.trim() || minMs);

  const query = useInfiniteQuery({
    queryKey: ["projects", project, "services", service, "requests", filters],
    queryFn: ({ pageParam }) => listRequests(project, service, filters, pageParam),
    initialPageParam: undefined as number | undefined,
    getNextPageParam: (last) => last.nextBeforeId,
    enabled: !!project && !!service,
    retry: false,
    meta: { skipGlobalErrorToast: true },
  });
  const rows = query.data?.pages.flatMap((p) => p.requests) ?? [];
  const collection = query.data?.pages[0]?.collection;
  const note = collectionNote(collection);

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="min-w-0">
          <h2 className="text-sm font-semibold text-[var(--text-primary)]">Requests</h2>
          <p className="text-xs text-[var(--text-secondary)]">
            {collection?.enabled && !collection.errorsOnly
              ? `Every error and every request over ${formatLatency(collection.slowMs)}, plus 1 in ${collection.sampleEvery} of the rest. Query strings are never stored.`
              : "Errors and slow requests recorded at the ingress. Query strings are never stored."}
          </p>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          {envOptions.length > 1 && (
            <Select size="sm" value={env} onChange={(e) => setEnv(e.target.value)} aria-label="Environment" wrapperClassName="w-auto">
              <option value="">All environments</option>
              {envOptions.map((o) => (
                <option key={o.value} value={o.value}>
                  {o.label}
                </option>
              ))}
            </Select>
          )}
          <TimeRangePicker presets={RANGES} value={since} onChange={setSince} ariaLabel="Requests time range" />
          <Button
            type="button"
            variant="outline"
            size="sm"
            onClick={() => void query.refetch()}
            disabled={query.isFetching}
            aria-label="Refresh requests"
          >
            <RefreshCw className={cn("h-3.5 w-3.5", query.isFetching && "animate-spin")} />
          </Button>
        </div>
      </div>

      <div className="flex flex-wrap items-center gap-2" role="group" aria-label="Filter requests">
        <Select size="sm" value={status} onChange={(e) => setStatus(e.target.value)} aria-label="Status" wrapperClassName="w-auto">
          <option value="">Any status</option>
          {STATUSES.map((s) => (
            <option key={s.value} value={s.value}>
              {s.label}
            </option>
          ))}
        </Select>
        <Select size="sm" value={method} onChange={(e) => setMethod(e.target.value)} aria-label="Method" wrapperClassName="w-auto">
          <option value="">Any method</option>
          {METHODS.map((m) => (
            <option key={m} value={m}>
              {m}
            </option>
          ))}
        </Select>
        <Select
          size="sm"
          value={String(minMs)}
          onChange={(e) => setMinMs(Number(e.target.value))}
          aria-label="Duration"
          wrapperClassName="w-auto"
        >
          {DURATIONS.map((d) => (
            <option key={d.value} value={d.value}>
              {d.label}
            </option>
          ))}
        </Select>
        <Input
          value={pathInput}
          onChange={(e) => setPath(e.target.value)}
          placeholder="Path contains…"
          aria-label="Path contains"
          spellCheck={false}
          className="h-8 w-full font-mono text-xs sm:w-56"
        />
      </div>

      {note && (
        <p role="status" className="rounded-md border border-[var(--border-subtle)] bg-[var(--bg-tertiary)]/50 px-3 py-2 text-xs text-[var(--text-secondary)]">
          {note}
          {collection?.enabled === false && (
            <>
              {" "}
              <a
                href={REQUEST_LOG_DOC}
                target="_blank"
                rel="noreferrer"
                className="text-[var(--link)] underline underline-offset-2"
              >
                How to turn it on<span className="sr-only"> (opens in a new tab)</span>
              </a>
            </>
          )}
        </p>
      )}

      {query.isPending ? (
        <div className="space-y-2" role="status" aria-label="Loading requests">
          {[0, 1, 2, 3].map((i) => (
            <Skeleton key={i} className="h-8 w-full" />
          ))}
        </div>
      ) : query.isError ? (
        <QueryErrorState what="requests" error={query.error} onRetry={() => void query.refetch()} />
      ) : rows.length === 0 ? (
        <p className="py-6 text-center text-xs text-[var(--text-secondary)]">
          {filtered ? "No recorded request matches these filters." : "No requests recorded in this window."}
        </p>
      ) : (
        <>
          <ScrollX label="Requests" className="rounded-md border border-[var(--border-subtle)]">
            <table className="w-full min-w-[560px] text-left text-xs">
              <thead className="bg-[var(--bg-tertiary)]/50 text-[var(--text-secondary)]">
                <tr>
                  <th className="px-3 py-1.5 font-medium">Time</th>
                  <th className="px-3 py-1.5 font-medium">Status</th>
                  <th className="px-3 py-1.5 font-medium">Method</th>
                  <th className="px-3 py-1.5 font-medium">Path</th>
                  <th className="px-3 py-1.5 text-right font-medium">Duration</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-[var(--border-subtle)]">
                {rows.map((r) => (
                  <RequestRow key={r.id} r={r} showEnv={!env && envOptions.length > 1} slowMs={collection?.slowMs} />
                ))}
              </tbody>
            </table>
          </ScrollX>
          {query.hasNextPage && (
            <div className="flex justify-center">
              <Button
                type="button"
                variant="outline"
                size="sm"
                onClick={() => void query.fetchNextPage()}
                disabled={query.isFetchingNextPage}
              >
                {query.isFetchingNextPage ? "Loading…" : "Older requests"}
              </Button>
            </div>
          )}
        </>
      )}
    </div>
  );
}

function statusTone(status: number): string {
  if (status >= 500) return "text-[var(--error)]";
  if (status >= 400) return "text-[var(--warning)]";
  return "text-[var(--text-secondary)]";
}

function RequestRow({ r, showEnv, slowMs }: { r: HTTPRequest; showEnv: boolean; slowMs?: number }) {
  return (
    <tr>
      <td className="px-3 py-1.5 whitespace-nowrap text-[var(--text-secondary)]">{formatAbsoluteTime(r.ts, { seconds: true })}</td>
      <td className={cn("px-3 py-1.5 font-mono", statusTone(r.status))}>{r.status}</td>
      <td className="px-3 py-1.5 font-mono text-[var(--text-secondary)]">{r.method}</td>
      <td className="px-3 py-1.5">
        <span className="font-mono break-all text-[var(--text-primary)]" title={`${r.host}${r.path}`}>
          {r.path}
        </span>
        <span className="ml-2 text-[var(--text-tertiary)]">
          {[r.host, showEnv ? r.env : "", r.sampled ? "sampled" : ""].filter(Boolean).join(" · ")}
        </span>
      </td>
      <td
        className={cn(
          "px-3 py-1.5 text-right font-mono whitespace-nowrap",
          slowMs && r.durationMs >= slowMs ? "text-[var(--warning)]" : "text-[var(--text-secondary)]",
        )}
      >
        {formatLatency(r.durationMs)}
      </td>
    </tr>
  );
}
