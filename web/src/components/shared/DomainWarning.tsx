import Link from "next/link";
import { AlertTriangle, Info } from "lucide-react";
import type { DomainWarning as Warning } from "@/features/projects/liveDomain";
import { TONE_CLASSES } from "@/lib/status";
import { cn } from "@/lib/utils";

// DomainWarning sits next to a custom domain that can't answer and opens its
// settings.
export function DomainWarning({ host, warning, className, tabIndex }: { host: string; warning: Warning; className?: string; tabIndex?: number }) {
  const Icon = warning.tone === "warning" ? AlertTriangle : Info;
  return (
    <Link
      href={warning.settingsHref}
      tabIndex={tabIndex}
      onClick={(e) => e.stopPropagation()}
      title={`${host}: ${warning.text}. The link opens the kuso address instead. Open domain settings`}
      aria-label={`${warning.text} for ${host}. Open domain settings`}
      className={cn(
        "inline-flex min-w-0 items-center gap-1 rounded-sm text-xs outline-none hover:underline focus-visible:ring-2 focus-visible:ring-[var(--ring)]",
        TONE_CLASSES[warning.tone].text,
        className,
      )}
    >
      <Icon aria-hidden className="h-3 w-3 shrink-0" />
      <span className="truncate">{warning.text}</span>
    </Link>
  );
}
