"use client";

import { useState } from "react";
import { toast } from "sonner";
import { Wrench } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { ConfirmDialog } from "@/components/shared/ConfirmDialog";
import { CopyButton } from "@/components/ui/copy-button";
import { toastError } from "@/lib/errors";
import { useCanOnProject } from "@/features/auth";
import { fixPermission, useRunFix, type FixResult, type FixTarget, type PlaybookId } from "@/features/needs";

// FixButton runs one of kuso's fixes. A safe fix runs on click; any other
// first asks the server what it would do and shows that plan for a yes.
// It renders nothing for someone the server would refuse. An addon fix
// names no environment, so it counts as production's.
export function FixButton({
  playbook,
  target,
  label,
  safe = false,
  size = "xs",
}: {
  playbook: PlaybookId;
  target: FixTarget;
  label: string;
  safe?: boolean;
  size?: "xs" | "sm";
}) {
  const fix = useRunFix();
  const allowed = useCanOnProject(target.project, fixPermission(playbook), target.env);
  const [plan, setPlan] = useState<FixResult | null>(null);
  const [value, setValue] = useState("");
  const needsValue = playbook === "add-missing-var";

  const run = async (dryRun: boolean) => {
    try {
      const res = await fix.mutateAsync({
        playbook,
        target,
        value: needsValue ? value : undefined,
        dryRun,
        planId: dryRun ? undefined : plan?.planId,
      });
      if (dryRun) {
        setPlan(res);
        return;
      }
      setPlan(null);
      setValue("");
      toast.success(res.plan);
    } catch (e) {
      toastError(e, `${label} failed`);
    }
  };

  if (!allowed) return null;
  return (
    <>
      <Button
        size={size}
        variant={safe ? "secondary" : "primary"}
        onClick={() => void run(!safe || needsValue)}
        disabled={fix.isPending}
      >
        <Wrench aria-hidden />
        {fix.isPending && !plan ? "Working…" : label}
      </Button>
      <ConfirmDialog
        open={plan !== null}
        title={plan?.title ?? label}
        destructive={!plan?.safe}
        confirmLabel={plan?.title ?? label}
        pending={fix.isPending}
        onCancel={() => setPlan(null)}
        onConfirm={() => void run(false)}
        body={
          plan && (
            <div className="space-y-3 text-[13px]">
              <p className="text-[var(--text-primary)]">{plan.plan}</p>
              <p className="text-[var(--text-secondary)]">{plan.what}</p>
              {needsValue && (
                <label className="block">
                  <span className="mb-1 block text-xs text-[var(--text-secondary)]">Value of {target.key}</span>
                  <Input value={value} onChange={(e) => setValue(e.target.value)} type="password" autoComplete="off" className="font-mono" />
                </label>
              )}
              <div className="flex items-center gap-2 rounded-md bg-[var(--bg-tertiary)] px-2 py-1.5 font-mono text-[11.5px] text-[var(--text-secondary)]">
                <span className="min-w-0 flex-1 truncate" title={plan.cli}>
                  {plan.cli}
                </span>
                <CopyButton value={plan.cli} />
              </div>
            </div>
          )
        }
      />
    </>
  );
}
