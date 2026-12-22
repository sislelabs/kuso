"use client";

// Route-segment error boundary for the authed app. Next.js renders
// this in place of the page subtree when a render throws below the
// (app) layout — the DashboardShell + AuthGate stay mounted, so this
// is a scoped fallback (nav chrome intact) rather than a whole-page
// blank. reset() re-attempts the failed render; the Home link is the
// escape hatch when a retry keeps throwing. global-error.tsx is the
// coarser net for errors that escape the layout itself.
import { useEffect } from "react";
import Link from "next/link";
import { Button } from "@/components/ui/button";
import { AlertTriangle } from "lucide-react";
import { isChunkError } from "@/lib/chunk-error";

export default function AppError({
  error,
  reset,
}: {
  error: Error & { digest?: string };
  reset: () => void;
}) {
  useEffect(() => {
    console.error("App route error:", error);
  }, [error]);

  // A page whose code didn't load can't be rendered again without a reload.
  const stale = isChunkError(error);

  return (
    <div className="flex min-h-[60vh] items-center justify-center p-8">
      <div className="w-full max-w-md rounded-md border border-[var(--error)]/40 bg-[var(--bg-elevated)] p-6 text-center shadow-[var(--shadow-lg)]">
        <div className="mb-3 flex items-center justify-center gap-2">
          <AlertTriangle className="h-4 w-4 text-[var(--error)]" />
          <p className="text-xs text-[var(--text-secondary)] font-medium">
            Something broke
          </p>
        </div>
        <h1 className="text-section-heading">{stale ? "This page couldn't load" : "This view failed to render"}</h1>
        <p className="mt-2 break-words text-xs text-[var(--text-secondary)]">
          {stale
            ? "Either the connection dropped, or kuso was updated since you opened this page and needs a reload."
            : error?.message || "An unexpected error occurred."}
        </p>
        {error?.digest && (
          <p className="mt-1 font-mono text-xs text-[var(--text-tertiary)]">
            digest: {error.digest}
          </p>
        )}
        <div className="mt-5 flex items-center justify-center gap-2">
          <Button size="sm" onClick={() => (stale ? window.location.reload() : reset())}>
            {stale ? "Reload page" : "Try again"}
          </Button>
          <Link
            href="/"
            className="inline-flex h-7 items-center rounded-sm px-3 text-[0.8rem] font-medium text-[var(--text-secondary)] hover:bg-muted hover:text-foreground"
          >
            Back home
          </Link>
        </div>
      </div>
    </div>
  );
}
