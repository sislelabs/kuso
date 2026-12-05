import { Layers } from "lucide-react";
import { EmptyState } from "@/components/shared/EmptyState";
import { projectCanvasHref, servicePageHref } from "./hrefs";

// NotInEnvironment: the page names an env the service doesn't run in. It
// offers both ways out instead of showing production under that env's name.
export function NotInEnvironment({ project, service, env }: { project: string; service: string; env: string }) {
  return (
    <div className="p-6 lg:p-8">
      <EmptyState
        page
        icon={<Layers className="h-5 w-5" />}
        title={`${service} doesn't run in ${env}`}
        description={`There is no copy of ${service} in this environment.`}
        primaryAction={{ label: `Open ${env}`, href: projectCanvasHref(project, env) }}
        secondaryAction={{ label: `${service} in production`, href: servicePageHref(project, service) }}
      />
    </div>
  );
}
