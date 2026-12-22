"use client";

import { usePathname, useRouter } from "next/navigation";
import { useEffect } from "react";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { classifyError, errorMessage } from "@/lib/error-kind";
import { useSession, usePending } from "../hooks";

export function AuthGate({ children }: { children: React.ReactNode }) {
  const pathname = usePathname();
  const router = useRouter();
  const { data, isPending, isError, error, isFetching, refetch } = useSession();
  const pending = usePending();
  // A failed re-check of a session already loaded changes nothing on
  // screen: unmounting the page would drop whatever is typed in it.
  const unverified = isError && data === undefined;

  useEffect(() => {
    if (isPending) return;
    // unverified here means a NETWORK or SERVER failure — useSession maps
    // 401/403 to `data === null` and only throws for everything else.
    // Bouncing to /login on a transient outage would strand a valid
    // session, so errors get a retry screen below instead of a redirect.
    if (unverified) return;
    if (data === null) {
      // Keep the query string: ?service=web&tab=variables is where the
      // user actually was.
      const next = encodeURIComponent(pathname + window.location.search);
      router.replace(`/login?next=${next}`);
      return;
    }
    // Pending users are authenticated but have zero perms — funnel
    // them to a single "awaiting access" page so they don't bounce
    // off every guarded route. Skip the redirect when they're
    // already on the page.
    if (pending && pathname !== "/awaiting-access") {
      router.replace("/awaiting-access");
    } else if (!pending && pathname === "/awaiting-access") {
      // Access was granted while they waited.
      router.replace("/projects");
    }
  }, [data, isPending, unverified, pathname, router, pending]);

  // Loading — session not yet resolved.
  if (isPending) return <AuthSkeleton />;

  // Network/server failure — the session may still be perfectly valid,
  // we just couldn't verify it. Offer a retry instead of dumping the
  // user on /login (which would read as "you were logged out").
  if (unverified) return <AuthError error={error} retrying={isFetching} onRetry={() => void refetch()} />;

  // Unauthenticated → effect above redirects to /login. Render
  // nothing in the meantime so we don't flash the app shell.
  if (data === null) return null;

  // Pending users have a session but zero perms. The effect above is
  // pushing them to /awaiting-access, but useEffect runs AFTER render
  // — if we let {children} mount here we'd flash the entire app shell
  // (sidebar, top-nav popovers, settings pages) for one paint. Block
  // synchronously instead. Exception: when they're already on the
  // awaiting-access page, render so it can show.
  if (pending && pathname !== "/awaiting-access") {
    return <AuthSkeleton />;
  }

  return <>{children}</>;
}

// AuthError renders when the session check failed for a non-auth
// reason (network down, server 5xx mid-roll). The session itself may
// still be valid, so we keep the user where they are and let them
// retry rather than redirecting to /login.
function AuthError({ error, retrying, onRetry }: { error: unknown; retrying: boolean; onRetry: () => void }) {
  const unreachable = classifyError(error) === "network";
  return (
    <main className="flex h-dvh items-center justify-center p-4">
      <div role="alert" className="max-w-sm text-center">
        <h1 className="mb-2 text-lg font-semibold">
          {unreachable ? "Can't reach the server" : "The server couldn't check your session"}
        </h1>
        <p className="mb-4 text-sm text-[var(--text-secondary)]">
          {unreachable
            ? "Check your connection, or the server may be restarting. You are still signed in."
            : `It answered with an error (${errorMessage(error)}). It may be restarting; you are still signed in.`}
        </p>
        <Button size="sm" onClick={onRetry} disabled={retrying}>
          {retrying ? "Retrying…" : "Retry"}
        </Button>
      </div>
    </main>
  );
}

// AuthSkeleton renders the top bar + content placeholder while the auth
// gate is in flight. Same shape regardless of which gate state we're
// in (loading, redirecting unauth, redirecting pending) so the user
// sees a consistent "still figuring it out" frame instead of a blink.
function AuthSkeleton() {
  return (
    <div role="status" aria-label="Loading" className="flex h-dvh flex-col">
      <div className="flex h-12 shrink-0 items-center gap-3 border-b border-[var(--border-subtle)] px-3">
        <Skeleton className="size-6" />
        <Skeleton className="h-8 w-44" />
        <Skeleton className="ml-auto h-8 w-20 sm:w-64" />
      </div>
      <div className="min-h-0 flex-1 p-6 lg:p-8">
        <Skeleton className="mb-4 h-8 w-48" />
        <Skeleton className="h-32 w-full" />
      </div>
    </div>
  );
}
