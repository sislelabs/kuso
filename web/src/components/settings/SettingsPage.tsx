import type { ReactNode } from "react";
import { PageContainer } from "@/components/shared/PageContainer";
import { PageHeader } from "@/components/shared/PageHeader";
import { Settled } from "@/components/shared/Settled";
import { Skeleton } from "@/components/ui/skeleton";
import { cn } from "@/lib/utils";

// SettingsPage is the one header + width every /settings/* page uses:
// the shared PageHeader inside a PageContainer. The settings layout
// already pads the column and owns the sidebar, so the container drops
// its own gutters and centring here.
export function SettingsPage({
  title,
  description,
  actions,
  back,
  children,
  className,
}: {
  title: ReactNode;
  description?: ReactNode;
  actions?: ReactNode;
  back?: { href: string; label: string };
  children?: ReactNode;
  className?: string;
}) {
  return (
    <PageContainer
      width="narrow"
      className={cn("mx-0 max-w-4xl px-0 pt-5 pb-16 sm:px-0 sm:pt-5 lg:px-0 lg:pt-8", className)}
    >
      <PageHeader title={title} description={description} actions={actions} back={back} className="mb-6 sm:mb-6" />
      <Settled className="space-y-6" skeleton={<SettingsSkeleton />}>
        {children}
      </Settled>
    </PageContainer>
  );
}

// Two cards the size of a typical section: a heading, a line of text, rows.
function SettingsSkeleton({ rows = 2 }: { rows?: number }) {
  return (
    <div className="space-y-6">
      {Array.from({ length: rows }, (_, i) => (
        <div key={i} className="rounded-md border border-[var(--border-subtle)] bg-[var(--bg-secondary)] px-4 py-4 sm:px-5 sm:py-5">
          <Skeleton className="h-5 w-40" />
          <Skeleton className="mt-2 h-4 w-80 max-w-full" />
          <div className="mt-5 space-y-3">
            <Skeleton className="h-9 w-full" />
            <Skeleton className="h-9 w-full" />
            <Skeleton className="h-9 w-2/3" />
          </div>
        </div>
      ))}
    </div>
  );
}

// SettingsPageSkeleton keeps the loading state on the same width as the
// loaded page so content doesn't jump sideways when data lands.
export function SettingsPageLoading({ title, rows = 2 }: { title: ReactNode; rows?: number }) {
  return (
    <SettingsPage title={title}>
      <SettingsSkeleton rows={rows} />
    </SettingsPage>
  );
}
