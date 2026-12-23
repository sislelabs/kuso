"use client";

import { useCallback, useEffect, useState } from "react";
import { usePathname, useRouter, useSearchParams } from "next/navigation";
import { ServiceWorkspace } from "@/components/service/workspace/ServiceWorkspace";
import { NotInEnvironment } from "@/components/service/workspace/NotInEnvironment";
import { ResourcePageShell } from "@/components/service/workspace/ResourcePageShell";
import { resourceFromPath, servicePageHref } from "@/components/service/workspace/hrefs";
import { ProjectLoadError } from "@/components/project/ProjectLoadError";
import { Skeleton } from "@/components/ui/skeleton";
import { useProject } from "@/features/projects";
import { setQueryURL } from "@/lib/query-url";
import { placeService, shortNameFromURL } from "@/lib/env-target";

// ServicePageView is the full-page service workspace. The URL is the
// whole state: /projects/<p>/services/<s>?env=&tab=&kind=&highlight=&build=.
// Tab switches replace the entry; switching service (rail, ⌘K) pushes.
export function ServicePageView() {
  // The prerendered HTML is the "_" placeholder; read the real path only
  // once hydrated so the first client render matches it.
  const [hydrated, setHydrated] = useState(false);
  useEffect(() => setHydrated(true), []);
  const pathname = usePathname();
  const search = useSearchParams();
  const router = useRouter();
  const res = hydrated ? resourceFromPath(pathname) : null;
  const project = res?.project ?? "";
  const proj = useProject(project);
  const service = res ? shortNameFromURL(project, res.name, proj.data?.services) : null;
  const env = search?.get("env") ?? "production";
  const tab = search?.get("tab") ?? undefined;
  const kind = search?.get("kind") ?? undefined;
  const build = search?.get("build") ?? undefined;

  const place = service && proj.data ? placeService(project, service, env, proj.data.services, proj.data.environments) : null;
  const moveTo = place?.kind === "elsewhere" ? servicePageHref(project, place.service, { env: place.env, tab, kind, build }) : null;
  useEffect(() => {
    if (moveTo) router.replace(moveTo, { scroll: false });
  }, [moveTo, router]);

  const changeTab = useCallback(
    (next: string) => {
      const q = new URLSearchParams(search?.toString() ?? "");
      if (q.get("tab") === next) return;
      q.set("tab", next);
      // A tab switch dismisses the failure banner and any highlight.
      q.delete("kind");
      q.delete("highlight");
      q.delete("build");
      setQueryURL(`${pathname}?${q.toString()}`);
    },
    [search, pathname],
  );
  const restore = useCallback(
    (held: string, heldEnv: string, heldTab: string) => {
      router.replace(servicePageHref(project, held, { env: heldEnv, tab: heldTab }), { scroll: false });
    },
    [router, project],
  );

  if (res?.kind === "service" && proj.isError && !proj.data) {
    return <ProjectLoadError project={project} error={proj.error} onRetry={() => void proj.refetch()} />;
  }

  // Another env is only shown once the project says the service runs there.
  const unplaced = env !== "production" && !place;
  if (!res || res.kind !== "service" || !service || moveTo || unplaced || (place?.kind === "absent" && proj.isFetching)) {
    return (
      <div className="space-y-3 p-6 lg:p-8">
        <Skeleton className="h-10 w-64" />
        <Skeleton className="h-8 w-full" />
        <Skeleton className="h-64 w-full" />
      </div>
    );
  }

  return (
    <ResourcePageShell project={project} env={env} active={{ kind: "service", name: service }}>
      {place?.kind === "absent" ? (
        <NotInEnvironment project={project} service={service} env={env} />
      ) : (
      <ServiceWorkspace
        variant="page"
        project={project}
        service={service}
        env={env}
        defaultTab={tab}
        failureKind={kind}
        onTabChange={changeTab}
        onRestore={restore}
      />
      )}
    </ResourcePageShell>
  );
}
