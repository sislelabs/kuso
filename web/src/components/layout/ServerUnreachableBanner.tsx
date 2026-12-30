"use client";

import { useEffect, useState } from "react";
import { CloudOff } from "lucide-react";
import { api, getUnreachableSince, onUnreachable } from "@/lib/api-client";

// A restart answers again within a few seconds: not worth a banner.
const SHOW_AFTER_MS = 10_000;
const PROBE_MS = 5_000;

// ServerUnreachableBanner: requests have stopped reaching kuso-server, so
// every status on the page is the last one read. It probes on its own, as
// a page without a poll would never learn the server is back.
export function ServerUnreachableBanner() {
  const [since, setSince] = useState(getUnreachableSince);
  const [now, setNow] = useState(0);
  useEffect(() => onUnreachable(setSince), []);
  useEffect(() => {
    if (since === null) return;
    const tick = window.setInterval(() => {
      setNow(Date.now());
      api("/api/auth/session").catch(() => undefined);
    }, PROBE_MS);
    return () => window.clearInterval(tick);
  }, [since]);
  if (since === null || now - since < SHOW_AFTER_MS) return null;
  return (
    <div
      role="status"
      className="flex shrink-0 items-start gap-2 border-b border-[var(--border-subtle)] bg-[var(--warning-subtle)] px-4 py-2 text-[13px] text-[var(--text-primary)]"
    >
      <CloudOff className="mt-0.5 h-4 w-4 shrink-0 text-[var(--warning)]" aria-hidden />
      <p>
        kuso isn&apos;t answering. This page shows what was last known and updates when the server is back. Your apps keep
        running.
      </p>
    </div>
  );
}
