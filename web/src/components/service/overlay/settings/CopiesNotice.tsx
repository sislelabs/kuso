"use client";

import { useMemo } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { ApiError } from "@/lib/api-client";
import { describeError } from "@/lib/errors";
import { Callout } from "@/components/ui/callout";
import { servicesQueryKey, useAddons, useEnvironments, useServices } from "@/features/projects";
import { copyPlans, listNames, type CopyPlan } from "./deletePlan";

// useCopyPlans reads what goes with a service from its environment groups.
// service "" reads nothing.
export function useCopyPlans(project: string, service: string): CopyPlan[] {
  const on = service ? project : "";
  const services = useServices(on);
  const envs = useEnvironments(on);
  const addons = useAddons(on);
  const loading = !service || services.isPending || envs.isPending || addons.isPending;
  return useMemo(
    () => (loading ? [] : copyPlans(project, service, services.data ?? [], envs.data ?? [], addons.data ?? [])),
    [loading, project, service, services.data, envs.data, addons.data],
  );
}

// isCopiesRefusal: the server's 409 for copies the delete didn't mention. Its
// other 409s (another delete or a rename under way) are plain failures.
export function isCopiesRefusal(e: unknown): boolean {
  return e instanceof ApiError && e.status === 409 && e.code === "has_environments";
}

// useCopiesRefusal re-reads the project for copies the page didn't know of
// and returns the reason to show, or null for any other failure.
export function useCopiesRefusal(project: string): (e: unknown) => string | null {
  const qc = useQueryClient();
  return (e) => {
    if (!isCopiesRefusal(e)) return null;
    void qc.invalidateQueries({ queryKey: servicesQueryKey(project) });
    void qc.invalidateQueries({ queryKey: ["projects", project] });
    return describeError(e, "The service has copies in other environments.");
  };
}

export function copiesBlocked(plans: readonly CopyPlan[], confirmed: boolean): string | undefined {
  return plans.length > 0 && !confirmed ? "Tick the copies to enable" : undefined;
}

export function CopiesNotice({
  plans,
  confirmed,
  onConfirmedChange,
  refusal,
}: {
  plans: readonly CopyPlan[];
  confirmed: boolean;
  onConfirmedChange: (on: boolean) => void;
  refusal?: string | null;
}) {
  if (plans.length === 0 && !refusal) return null;
  const groups = listNames(plans.map((p) => p.env));
  const databases = plans.flatMap((p) => p.databases);
  return (
    <Callout tone="danger" title={plans.length > 0 ? `This also deletes ${groups}` : undefined}>
      {plans.length === 0 && <p>{refusal}</p>}
      {plans.length > 0 && (
        <div className="space-y-2">
          <ul className="space-y-1">
            {plans.map((p) => (
              <li key={p.service}>
                <span className="font-mono text-[var(--text-primary)]">{p.service}</span> with its volumes and variables
                {p.databases.length > 0 && (
                  <>
                    , and{" "}
                    <span className="font-mono text-[var(--text-primary)]">{listNames(p.databases)}</span> with all data,
                    because no other service runs in {p.env}
                  </>
                )}
                .
                {p.keptDatabases.length > 0 && ` ${listNames(p.keptDatabases)} stays for the other services in ${p.env}.`}
              </li>
            ))}
          </ul>
          <label className="flex cursor-pointer items-start gap-2 text-[var(--text-primary)]">
            <input
              type="checkbox"
              checked={confirmed}
              onChange={(e) => onConfirmedChange(e.target.checked)}
              className="mt-0.5 h-3.5 w-3.5 accent-[var(--error)]"
            />
            <span>
              Delete {listNames(plans.map((p) => p.service))}
              {databases.length > 0 && ` and ${listNames(databases)}`} too
            </span>
          </label>
        </div>
      )}
    </Callout>
  );
}
