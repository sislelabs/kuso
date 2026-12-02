"use client";

import { useState } from "react";
import { env } from "@/lib/env";
import { cn } from "@/lib/utils";
import { LETTERMARK_TINTS, lettermark, lettermarkTint } from "@/features/marketplace";

const CATEGORY_LABELS: Record<string, string> = {
  "dev-tools": "Developer tools",
  ai: "AI",
  comms: "Communication",
  content: "Content & CMS",
};

export function categoryLabel(c: string): string {
  if (CATEGORY_LABELS[c]) return CATEGORY_LABELS[c];
  const s = c.replace(/-/g, " ");
  return s.charAt(0).toUpperCase() + s.slice(1);
}

// Fill per token, spelled out so Tailwind sees them.
const TINT_CLASS: Record<(typeof LETTERMARK_TINTS)[number], string> = {
  "--chart-1": "bg-[var(--chart-1)]",
  "--chart-2": "bg-[var(--chart-2)]",
  "--chart-3": "bg-[var(--chart-3)]",
  "--chart-4": "bg-[var(--chart-4)]",
  "--chart-5": "bg-[var(--chart-5)]",
};

// AppIcon puts every app on the same neutral tile: the catalog's SVG
// brand mark inset with padding, or, when the app has no icon (the
// endpoint 404s), its initial on a filled square of the same size and
// corner as the brand marks, so a template without artwork doesn't look
// like a different kind of thing.
export function AppIcon({
  app,
  title,
  className,
  hasIcon = true,
}: {
  app: string;
  title: string;
  className?: string;
  // False when the catalog says it carries no artwork; older servers don't say.
  hasIcon?: boolean;
}) {
  const [loaded, setLoaded] = useState(false);
  const [failed, setFailed] = useState(false);
  return (
    <span
      aria-hidden
      className={cn(
        "relative inline-flex shrink-0 items-center justify-center overflow-hidden rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-tertiary)] font-heading font-semibold select-none [container-type:size]",
        className,
      )}
    >
      {!loaded && (
        <span
          className={cn(
            "absolute inset-[14%] flex items-center justify-center rounded-[25%] text-[36cqh] leading-none text-[var(--bg-primary)]",
            TINT_CLASS[lettermarkTint(app)],
          )}
        >
          {lettermark(title)}
        </span>
      )}
      {hasIcon && !failed && (
        <img
          src={`${env.apiBase}/api/marketplace/${encodeURIComponent(app)}/icon?v=4`}
          alt=""
          className={cn("absolute inset-0 h-full w-full object-contain p-[14%]", !loaded && "opacity-0")}
          // A cached image can finish before onLoad is attached.
          ref={(img) => {
            if (img?.complete && img.naturalWidth > 0) setLoaded(true);
          }}
          onLoad={() => setLoaded(true)}
          onError={() => setFailed(true)}
        />
      )}
    </span>
  );
}
