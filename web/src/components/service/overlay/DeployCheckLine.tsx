import { AlertTriangle, CheckCircle2, CircleDashed, Undo2 } from "lucide-react";
import type { BuildDeployCheck, DeployCheckState } from "@/features/builds/types";
import { cn } from "@/lib/utils";

const LABEL: Record<DeployCheckState, string> = {
  watching: "Checking the new version",
  healthy: "Healthy",
  regressed: "Regressed",
  inconclusive: "Not enough traffic to judge",
};

const TONE: Record<DeployCheckState, string> = {
  watching: "text-[var(--text-secondary)]",
  healthy: "text-[var(--success)]",
  regressed: "text-[var(--danger)]",
  inconclusive: "text-[var(--text-secondary)]",
};

function guardNote(guard: string | undefined): string {
  switch (guard) {
    case "reverted":
      return "kuso went back to the version before";
    case "held":
      return "not reverted automatically";
    case "revert_failed":
      return "going back failed";
    default:
      return "";
  }
}

// DeployCheckLine is the deploy check verdict on a deployment row: the one
// for env when given, else every environment's.
export function DeployCheckLine({ checks, env }: { checks: BuildDeployCheck[] | undefined; env?: string }) {
  const shown = (checks ?? []).filter((c) => !env || c.environment === env);
  if (shown.length === 0) return null;
  return (
    <>
      {shown.map((c) => {
        const Icon = c.state === "regressed" ? (c.guard === "reverted" ? Undo2 : AlertTriangle) : c.state === "healthy" ? CheckCircle2 : CircleDashed;
        const guard = guardNote(c.guard);
        return (
          <p key={c.environment} className={cn("mt-1 flex items-start gap-1.5 text-xs", TONE[c.state])} title={c.summary}>
            <Icon aria-hidden className="mt-px h-3.5 w-3.5 shrink-0" />
            <span className="min-w-0 break-words">
              <span className="font-medium">{LABEL[c.state]}</span>
              {!env && <span> in {c.environment}</span>}
              {c.summary && <span className="text-[var(--text-secondary)]"> · {c.summary}</span>}
              {guard && <span> · {guard}</span>}
            </span>
          </p>
        );
      })}
    </>
  );
}
