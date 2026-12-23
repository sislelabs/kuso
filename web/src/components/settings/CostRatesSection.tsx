"use client";

import { useEffect, useRef, useState } from "react";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { Save } from "lucide-react";
import { toast } from "sonner";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { updateClusterSettings } from "@/features/cluster-config/api";
import { useCan, Perms } from "@/features/auth";
import { useFleetCost } from "@/features/needs";
import { restoreDraft } from "@/lib/restore-draft";
import { changedFields, useUnsavedGuard } from "@/lib/unsaved-guard";
import { toastError } from "@/lib/errors";
import { SettingsField, SettingsSection } from "@/components/settings/SettingsSection";

export interface CostRates {
  cpuPerHour: number;
  memGBPerHour: number;
  currency: string;
}

// HOURS_PER_MONTH converts between the monthly prices people set and the
// hourly ones the usage rollup multiplies by (server: cost.HoursPerMonth).
export const HOURS_PER_MONTH = 730;

// parseRate accepts "0.04" or "" (unset → 0); anything else is an error.
export function parseRate(v: string): number | null {
  const t = v.trim();
  if (t === "") return 0;
  if (!/^\d*\.?\d+$/.test(t)) return null;
  const n = Number(t);
  return Number.isFinite(n) && n >= 0 ? n : null;
}

// costSettings is the spec.cost object one save writes: the monthly prices,
// plus the hourly ones the usage page reads, kept in step.
export function costSettings({ cpu, mem, disk, currency }: { cpu: number; mem: number; disk: number; currency: string }) {
  return {
    cpuPerMonth: cpu,
    memGBPerMonth: mem,
    diskGBPerMonth: disk,
    cpuPerHour: cpu / HOURS_PER_MONTH,
    memGBPerHour: mem / HOURS_PER_MONTH,
    currency,
  };
}

const CURRENCY_RE = /^[A-Z]{3}$/;

const shown = (n: number) => (n ? String(Math.round(n * 10000) / 10000) : "");

// CostRatesSection edits spec.cost on the Kuso CR: what one vCPU, one GiB
// of memory and one GiB of disk cost a month. Cost estimates (project
// cards, plans, service and addon pages) and the usage page use them.
// POST /api/config merges by top-level key, so the whole cost object is sent.
export function CostRatesSection({ rates, id }: { rates: CostRates; id?: string }) {
  const canEdit = useCan(Perms.SettingsAdmin);
  const qc = useQueryClient();
  const monthly = useFleetCost().data?.rates;
  const initial = {
    cpu: monthly?.cpuPerMonth ?? rates.cpuPerHour * HOURS_PER_MONTH,
    mem: monthly?.memGBPerMonth ?? rates.memGBPerHour * HOURS_PER_MONTH,
    disk: monthly?.diskGBPerMonth ?? 0,
    currency: monthly?.currency || rates.currency || "USD",
  };
  const live = { cpu: shown(initial.cpu), mem: shown(initial.mem), disk: shown(initial.disk), currency: initial.currency };
  const liveKey = JSON.stringify(live);
  const [form, setForm] = useState(live);
  const base = useRef(live);
  // The monthly prices load after the hourly ones: what was typed or
  // brought back in between stays.
  useEffect(() => {
    const fresh = JSON.parse(liveKey) as typeof live;
    const was = base.current;
    base.current = fresh;
    const stashed = restoreDraft<typeof live>("cost-rates");
    setForm((cur) => ({ ...fresh, ...changedFields(cur, was), ...stashed }));
  }, [liveKey]);
  const { cpu, mem, disk, currency } = form;
  const set = (patch: Partial<typeof live>) => setForm((cur) => ({ ...cur, ...patch }));

  const cpuN = parseRate(cpu);
  const memN = parseRate(mem);
  const diskN = parseRate(disk);
  const cur = currency.trim().toUpperCase();
  const curOk = CURRENCY_RE.test(cur);
  const dirty = cpu !== shown(initial.cpu) || mem !== shown(initial.mem) || disk !== shown(initial.disk) || cur !== initial.currency;
  const valid = cpuN !== null && memN !== null && diskN !== null && curOk;

  const typed = [cpu, mem, disk, cur].join("|");
  const save = useMutation({
    mutationFn: (_typed: string) => updateClusterSettings({ cost: costSettings({ cpu: cpuN ?? 0, mem: memN ?? 0, disk: diskN ?? 0, currency: cur }) }),
    onSuccess: () => {
      toast.success("Prices saved");
      void qc.invalidateQueries({ queryKey: ["usage"] });
      void qc.invalidateQueries({ queryKey: ["cost"] });
      void qc.invalidateQueries({ queryKey: ["admin", "settings"] });
    },
    onError: (e) => toastError(e, "Couldn't save the prices"),
  });

  useUnsavedGuard("cost-rates", dirty && !(save.isSuccess && save.variables === typed), {
    label: "Prices",
    draft: () => changedFields(form, live),
  });

  return (
    <SettingsSection
      id={id}
      title="Prices"
      description="What one vCPU, one GiB of memory and one GiB of disk cost you a month. kuso multiplies what each service and addon reserves by these to estimate cost. Leave them at 0 to see amounts instead of money."
      footerHint={!canEdit ? "Changing prices needs the settings:admin permission." : undefined}
      footer={
        <Button
          size="sm"
          onClick={() => save.mutate(typed)}
          disabled={!canEdit || !dirty || !valid || save.isPending}
          disabledReason={!canEdit ? "Requires settings:admin" : !valid ? "Fix the highlighted fields" : !dirty ? "No changes to save" : undefined}
        >
          <Save className="h-3 w-3" />
          {save.isPending ? "Saving…" : "Save prices"}
        </Button>
      }
    >
      <form
        className="grid grid-cols-1 gap-5 sm:grid-cols-4"
        onSubmit={(e) => {
          e.preventDefault();
          if (canEdit && dirty && valid) save.mutate(typed);
        }}
      >
        <SettingsField label="Per vCPU a month" hint="Blank = 0." htmlFor="cost-cpu" error={cpuN === null ? "Enter a number, like 12" : undefined}>
          <Input id="cost-cpu" inputMode="decimal" value={cpu} onChange={(e) => set({ cpu: e.target.value })} placeholder="e.g. 12" disabled={!canEdit} className="font-mono" />
        </SettingsField>
        <SettingsField label="Per GiB of memory a month" hint="Blank = 0." htmlFor="cost-mem" error={memN === null ? "Enter a number, like 4" : undefined}>
          <Input id="cost-mem" inputMode="decimal" value={mem} onChange={(e) => set({ mem: e.target.value })} placeholder="e.g. 4" disabled={!canEdit} className="font-mono" />
        </SettingsField>
        <SettingsField label="Per GiB of disk a month" hint="Blank = 0." htmlFor="cost-disk" error={diskN === null ? "Enter a number, like 0.1" : undefined}>
          <Input id="cost-disk" inputMode="decimal" value={disk} onChange={(e) => set({ disk: e.target.value })} placeholder="e.g. 0.1" disabled={!canEdit} className="font-mono" />
        </SettingsField>
        <SettingsField label="Currency" hint="Three-letter code." htmlFor="cost-currency" error={!curOk ? "Use a code like USD or EUR" : undefined}>
          <Input
            id="cost-currency"
            value={currency}
            onChange={(e) => set({ currency: e.target.value })}
            maxLength={3}
            placeholder="USD"
            disabled={!canEdit}
            className="font-mono uppercase"
          />
        </SettingsField>
        <button type="submit" hidden />
      </form>
    </SettingsSection>
  );
}
