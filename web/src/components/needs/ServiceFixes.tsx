"use client";

import { useNeeds } from "@/features/needs";
import { FixButton } from "./FixButton";

// ServiceFixes shows the one-click fixes the "Needs you" list offers for a
// crashing or stuck service environment. envName is the env CR name.
export function ServiceFixes({ project, service, envName }: { project: string; service: string; envName?: string }) {
  const q = useNeeds({ project });
  const item = q.data?.items.find(
    (it) =>
      it.service === service &&
      (it.kind === "crashing" || it.kind === "rollout-failing" || it.kind === "memory-filling") &&
      (!envName || envName.endsWith(`-${it.env ?? "production"}`)),
  );
  const fixes = item?.fixes.filter((f) => f.playbook && f.target) ?? [];
  if (fixes.length === 0) return null;
  return (
    <div className="flex flex-wrap items-center gap-2 empty:hidden" role="group" aria-label="Fixes">
      {fixes.map((f) =>
        f.playbook && f.target ? <FixButton key={f.label} playbook={f.playbook} target={f.target} label={f.label} safe={f.safe} size="sm" /> : null,
      )}
    </div>
  );
}
