"use client";

import type React from "react";
import { ChevronRight } from "lucide-react";
import { cn } from "@/lib/utils";

// InfraDetails folds the raw platform view (instances, cluster events,
// exact error reasons) under one closed disclosure, so the default page
// speaks plainly and the raw terms are one click away. The jargon guard
// test skips text inside [data-infra-details].
export function InfraDetails({
  label = "Infrastructure details",
  children,
  className,
  defaultOpen = false,
}: {
  label?: string;
  children: React.ReactNode;
  className?: string;
  defaultOpen?: boolean;
}) {
  return (
    <details data-infra-details open={defaultOpen} className={cn("group rounded-lg border border-[var(--border-subtle)]", className)}>
      <summary className="flex cursor-pointer list-none items-center gap-1.5 px-3 py-2 text-xs font-medium text-[var(--text-secondary)] hover:text-[var(--text-primary)] [&::-webkit-details-marker]:hidden">
        <ChevronRight aria-hidden className="h-3.5 w-3.5 transition-transform group-open:rotate-90" />
        {label}
      </summary>
      <div className="space-y-4 border-t border-[var(--border-subtle)] p-3">{children}</div>
    </details>
  );
}
