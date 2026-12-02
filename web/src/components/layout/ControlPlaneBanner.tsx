"use client";

import { useEffect, useState } from "react";
import { DatabaseZap } from "lucide-react";
import { getControlPlaneDBDown, onControlPlaneDB } from "@/lib/api-client";

// ControlPlaneBanner: kuso-server is up but can't reach its own Postgres.
// Pages read from the cluster still load; saving, history and logs can't.
export function ControlPlaneBanner() {
  const [down, setDown] = useState(getControlPlaneDBDown);
  useEffect(() => onControlPlaneDB(setDown), []);
  if (!down) return null;
  return (
    <div
      role="status"
      className="flex shrink-0 items-start gap-2 border-b border-[var(--border-subtle)] bg-[var(--warning-subtle)] px-4 py-2 text-[13px] text-[var(--text-primary)]"
    >
      <DatabaseZap className="mt-0.5 h-4 w-4 shrink-0 text-[var(--warning)]" aria-hidden />
      <p>
        kuso can&apos;t reach its control-plane database. Pages read from the cluster still work; changes, history and logs
        can&apos;t be saved or shown until it is back.
      </p>
    </div>
  );
}
