"use client";

import { forecastText, useCapacity, useProjectCost } from "@/features/needs";
import { FixButton } from "./FixButton";

const cell = "flex min-w-0 flex-col gap-0.5 px-4 py-2.5";
const label = "text-[11px] text-[var(--text-tertiary)]";
const value = "text-[13px] text-[var(--text-primary)]";

// AddonCostAndCapacity shows what an addon costs a month and when its disk
// fills at the current growth. addon is the short name.
export function AddonCostAndCapacity({ project, addon }: { project: string; addon: string }) {
  const cost = useProjectCost(project);
  const capacity = useCapacity(project);
  const estimate = cost.data?.addons.find((a) => a.addon === addon);
  const disk = capacity.data?.volumes.find((v) => v.addon === addon);
  if (!estimate && !disk) return null;
  const soon = disk?.fullAt !== undefined && disk.days <= 30;
  return (
    <section aria-label="Cost and disk" className="grid grid-cols-1 divide-y divide-[var(--border-subtle)] rounded-md border border-[var(--border-subtle)] bg-[var(--bg-secondary)] sm:grid-cols-2 sm:divide-x sm:divide-y-0">
      {estimate && (
        <div className={cell} title={cost.data?.note}>
          <span className={label}>{cost.data?.priced ? "Cost per month (estimate)" : "Reserves"}</span>
          <span className={value}>{estimate.text}</span>
        </div>
      )}
      {disk && (
        <div className={cell} title={capacity.data?.note}>
          <span className={label}>Disk</span>
          <span className={soon ? "text-[13px] text-[var(--warning)]" : value}>
            {disk.capacity > 0 ? `${Math.round((disk.used / disk.capacity) * 100)}% used. ` : ""}
            {forecastText(disk)}
          </span>
          {soon && <FixButton playbook="grow-disk" target={{ project, target: addon }} label="Grow the disk" />}
        </div>
      )}
    </section>
  );
}

// ServiceCost is a service's monthly estimate, one line per environment.
export function ServiceCost({ project, service }: { project: string; service: string }) {
  const cost = useProjectCost(project);
  const s = cost.data?.services.find((x) => x.service === service);
  if (!s) return null;
  return (
    <p className="text-[12px] text-[var(--text-secondary)]" title={cost.data?.note}>
      <span className="text-[var(--text-tertiary)]">{cost.data?.priced ? "Cost per month (estimate): " : "Reserves: "}</span>
      {s.envs.length === 1 ? s.text : s.envs.map((e) => `${e.env} ${e.text}`).join(" · ")}
    </p>
  );
}
