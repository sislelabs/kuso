import type { ReactNode } from "react";
import { cn } from "@/lib/utils";

// A caption over one control, for compact forms: the visible label a
// placeholder can't be.
export function Labeled({
  label,
  optional,
  className,
  children,
}: {
  label: ReactNode;
  optional?: boolean;
  className?: string;
  children: ReactNode;
}) {
  return (
    <label className={cn("flex min-w-0 flex-col gap-1", className)}>
      <span className="text-xs font-medium text-[var(--text-secondary)]">
        {label}
        {optional && <span className="font-normal text-[var(--text-tertiary)]"> (optional)</span>}
      </span>
      {children}
    </label>
  );
}
