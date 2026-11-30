"use client";

import { useState } from "react";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { headersToText, parseHeaders, pathError } from "@/features/services/domainRules";
import { cn } from "@/lib/utils";
import type { DomainRules } from "@/types/projects";
import { Code, monoInputClass } from "./_primitives";
import { hostError, normalizeHostInput } from "./domainHelpers";

export interface RoutingDraft {
  path: string;
  stripPath: boolean;
  redirectTo: string;
  headers: string;
}

export function draftOf(rules: DomainRules): RoutingDraft {
  return {
    path: rules.path ?? "",
    stripPath: rules.stripPath ?? false,
    redirectTo: rules.redirectTo ?? "",
    headers: headersToText(rules.headers),
  };
}

export type ParsedRouting = { ok: true; rules: DomainRules } | { ok: false; error: string };

export function parseRouting(d: RoutingDraft): ParsedRouting {
  const problem = pathError(d.path.trim());
  if (problem) return { ok: false, error: problem };
  const path = d.path.trim().replace(/\/$/, "");
  const redirectTo = d.redirectTo.trim() ? normalizeHostInput(d.redirectTo) : "";
  const redirectProblem = redirectTo ? hostError(redirectTo) : null;
  if (redirectProblem) return { ok: false, error: redirectProblem };
  if (path && redirectTo) return { ok: false, error: "A redirect applies to the whole host. Clear the path first" };
  const headers = parseHeaders(d.headers);
  if (!headers.ok) return headers;
  return {
    ok: true,
    rules: {
      ...(path ? { path, ...(d.stripPath ? { stripPath: true } : {}) } : {}),
      ...(redirectTo ? { redirectTo } : {}),
      ...(Object.keys(headers.headers).length > 0 ? { headers: headers.headers } : {}),
    },
  };
}

// RoutingFields edits how one exact host is routed. ownHost is the
// environment's generated host, which always serves the whole app.
export function RoutingFields({
  id,
  draft,
  onChange,
  ownHost = false,
}: {
  id: string;
  draft: RoutingDraft;
  onChange: (d: RoutingDraft) => void;
  ownHost?: boolean;
}) {
  const label = "block text-[13px] font-medium text-[var(--text-primary)]";
  const hint = "text-xs text-[var(--text-secondary)]";
  return (
    <div className="space-y-4">
      {!ownHost && (
        <div className="space-y-2">
          <label htmlFor={`${id}-path`} className={label}>
            Path
          </label>
          <p id={`${id}-path-hint`} className={hint}>
            Serve only this path and everything under it. Other services in this project can serve the rest of the host.
          </p>
          <Input
            id={`${id}-path`}
            value={draft.path}
            onChange={(e) => onChange({ ...draft, path: e.target.value })}
            placeholder="e.g. /api"
            spellCheck={false}
            autoComplete="off"
            aria-describedby={`${id}-path-hint`}
            className={monoInputClass}
          />
          {draft.path.trim() !== "" && draft.path.trim() !== "/" && (
            <label className="flex items-center gap-2 text-xs text-[var(--text-primary)]">
              <input
                type="checkbox"
                checked={draft.stripPath}
                onChange={(e) => onChange({ ...draft, stripPath: e.target.checked })}
                className="accent-[var(--accent)]"
              />
              Remove the path before the request reaches the app
            </label>
          )}
        </div>
      )}
      <div className="space-y-2">
        <label htmlFor={`${id}-redirect`} className={label}>
          Redirect to
        </label>
        <p id={`${id}-redirect-hint`} className={hint}>
          Send every request to another hostname, keeping the path and query.
        </p>
        <Input
          id={`${id}-redirect`}
          value={draft.redirectTo}
          onChange={(e) => onChange({ ...draft, redirectTo: e.target.value })}
          placeholder="e.g. example.com"
          spellCheck={false}
          autoComplete="off"
          aria-describedby={`${id}-redirect-hint`}
          className={monoInputClass}
        />
      </div>
      <div className="space-y-2">
        <label htmlFor={`${id}-headers`} className={label}>
          Response headers
        </label>
        <p id={`${id}-headers-hint`} className={hint}>
          One per line, as <Code>Name: value</Code>. Set on every response.
        </p>
        <textarea
          id={`${id}-headers`}
          value={draft.headers}
          onChange={(e) => onChange({ ...draft, headers: e.target.value })}
          placeholder={"X-Frame-Options: DENY\nReferrer-Policy: no-referrer"}
          rows={3}
          spellCheck={false}
          aria-describedby={`${id}-headers-hint`}
          className={cn(
            monoInputClass,
            "w-full rounded-md border border-[var(--border-subtle)] bg-[var(--bg-primary)] px-3 py-2 text-[var(--text-primary)] placeholder:text-[var(--text-tertiary)] focus-visible:border-[var(--accent)] focus-visible:outline-none",
          )}
        />
      </div>
    </div>
  );
}

export function RoutingForm({
  host,
  rules,
  ownHost,
  pending,
  onCancel,
  onSave,
}: {
  host: string;
  rules: DomainRules;
  ownHost: boolean;
  pending: boolean;
  onCancel: () => void;
  // Resolves to an error message, or null on success.
  onSave: (rules: DomainRules) => Promise<string | null>;
}) {
  const [draft, setDraft] = useState(() => draftOf(rules));
  const [error, setError] = useState<string | null>(null);
  return (
    <form
      aria-label={`Routing for ${host}`}
      onSubmit={(e) => {
        e.preventDefault();
        const parsed = parseRouting(draft);
        if (!parsed.ok) {
          setError(parsed.error);
          return;
        }
        void onSave(parsed.rules).then(setError);
      }}
      className="mt-3 space-y-4 rounded-md border border-[var(--border-default)] bg-[var(--bg-primary)]/50 p-4"
    >
      <RoutingFields
        id={`routing-${host}`}
        draft={draft}
        ownHost={ownHost}
        onChange={(d) => {
          setDraft(d);
          setError(null);
        }}
      />
      {error && (
        <p role="alert" className="text-xs text-[var(--error)]">
          {error}
        </p>
      )}
      <div className="flex items-center justify-end gap-2">
        <Button type="button" variant="ghost" size="sm" onClick={onCancel} disabled={pending}>
          Cancel
        </Button>
        <Button type="submit" size="sm" disabled={pending}>
          {pending ? "Saving…" : "Save routing"}
        </Button>
      </div>
    </form>
  );
}
