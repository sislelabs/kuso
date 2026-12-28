"use client";

import { Check, X } from "lucide-react";
import { kt } from "@/lib/toast";
import { toastError } from "@/lib/errors";
import { relativeTime } from "@/lib/format";
import { QueryErrorState } from "@/components/shared/QueryErrorState";
import { useChangeRequests, useDecideChangeRequest, type ChangeRequest } from "@/features/change-requests";

// The body as the approval replays it, indented when it is JSON.
function prettyBody(body: string): string {
  try {
    return JSON.stringify(JSON.parse(body), null, 2);
  } catch {
    return body;
  }
}

// Production changes waiting for a project admin, and the ones decided
// lately. Approving makes the change as the admin, with every check run
// again; a request whose target changed since is not applied.
export function ChangeRequestsCard({ project, isProjectAdmin, me }: { project: string; isProjectAdmin: boolean; me?: string }) {
  const list = useChangeRequests(project);
  const decide = useDecideChangeRequest(project);
  const items = list.data ?? [];

  const act = (cr: ChangeRequest, decision: "approve" | "reject") =>
    decide.mutate(
      { id: cr.id, decision },
      {
        onSuccess: (res) => kt.success(res.status === "applied" ? `Applied: ${cr.summary}` : `Request ${res.status}`),
        onError: (e) => toastError(e, decision === "approve" ? "Couldn't apply the request" : "Couldn't decline the request"),
      },
    );

  return (
    <div className="space-y-3">
      {list.isError ? (
        <QueryErrorState what="change requests" error={list.error} onRetry={() => void list.refetch()} />
      ) : list.isPending ? null : items.length === 0 ? (
        <p className="rounded-xl border border-dashed border-[var(--border-default)] bg-[var(--bg-secondary)]/60 px-3 py-6 text-center text-sm text-[var(--text-secondary)]">
          No change requests. An editor sends a production change here with &ldquo;Request changes&rdquo; on the page they want to
          change, or &ldquo;Request this change&rdquo; when one is refused.
        </p>
      ) : (
        <ul className="overflow-hidden rounded-md border border-[var(--border-subtle)]">
          {items.map((cr) => {
            const pending = cr.status === "pending";
            const mine = me !== undefined && cr.requestedBy === me;
            return (
              <li
                key={cr.id}
                className="flex flex-wrap items-center gap-x-3 gap-y-1 border-b border-[var(--border-subtle)] bg-[var(--bg-secondary)]/40 px-3 py-2 last:border-b-0"
              >
                <span className="min-w-0 text-sm text-[var(--text-primary)]">{cr.summary}</span>
                <span className="text-xs text-[var(--text-secondary)]">
                  asked by {cr.requesterName} {relativeTime(cr.createdAt)}
                </span>
                <span className="ml-auto text-xs text-[var(--text-tertiary)]">
                  {pending ? `expires ${relativeTime(cr.expiresAt)}` : `${cr.status}${cr.deciderName ? ` by ${cr.deciderName}` : ""}`}
                </span>
                {cr.reason && <span className="basis-full text-xs text-[var(--text-secondary)]">&ldquo;{cr.reason}&rdquo;</span>}
                <details className="basis-full text-xs text-[var(--text-secondary)]">
                  <summary className="cursor-pointer select-none">Details</summary>
                  <code className="mt-1 block break-all font-mono">
                    {cr.method} {cr.path}
                    {cr.query ? `?${cr.query}` : ""}
                  </code>
                  {cr.body?.trim() && (
                    <pre tabIndex={0} role="region" aria-label="Request body" className="mt-1 max-h-48 overflow-auto rounded bg-[var(--bg-tertiary)] px-2 py-1 font-mono">
                      {prettyBody(cr.body)}
                    </pre>
                  )}
                </details>
                {cr.resultMessage && cr.status === "failed" && (
                  <span className="basis-full text-xs text-[var(--danger)]">{cr.resultMessage}</span>
                )}
                {pending && (isProjectAdmin || mine) && (
                  <span className="flex basis-full justify-end gap-2">
                    {isProjectAdmin && (
                      <button
                        type="button"
                        onClick={() => act(cr, "approve")}
                        disabled={decide.isPending}
                        className="inline-flex items-center gap-1 rounded px-2 py-1 text-xs text-[var(--text-primary)] hover:bg-[var(--bg-tertiary)] disabled:opacity-40"
                      >
                        <Check className="h-3.5 w-3.5" aria-hidden />
                        Approve and apply
                      </button>
                    )}
                    <button
                      type="button"
                      onClick={() => act(cr, "reject")}
                      disabled={decide.isPending}
                      className="inline-flex items-center gap-1 rounded px-2 py-1 text-xs text-[var(--text-secondary)] hover:bg-[var(--bg-tertiary)] disabled:opacity-40"
                    >
                      <X className="h-3.5 w-3.5" aria-hidden />
                      {isProjectAdmin ? "Decline" : "Withdraw"}
                    </button>
                  </span>
                )}
              </li>
            );
          })}
        </ul>
      )}
    </div>
  );
}
