import { getStagedState, requestStagedReview, stageSettings } from "@/features/staged";
import type { KusoService } from "@/types/projects";
import { fromSvc } from "./_primitives";

// stagePort stages the service's port, keeping everything else staged, and
// opens the review.
export function stagePort(args: { project: string; service: string; svc: KusoService; port: number }): void {
  const { project, service, svc, port } = args;
  const deployed = fromSvc(svc).port;
  const cur = getStagedState()[project]?.[service]?.settings;
  stageSettings(project, service, {
    fields: { ...cur?.fields, port: String(port) },
    base: { ...cur?.base, port: cur?.base.port ?? deployed },
  });
  requestStagedReview(project);
}
