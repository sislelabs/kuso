import type { KusoServiceSpec } from "@/types/projects";

// Why POST …/builds refuses a service, in the order the server checks
// (builds.go Create). Every control that starts a build asks here first, so
// none offers one the server would answer with a 400.
export type BuildBlock =
  | { kind: "image"; reason: string }
  | { kind: "worker"; reason: string; source?: string }
  | { kind: "buildpacks"; reason: string }
  | { kind: "no-repo"; reason: string };

type BuildSpec = Pick<KusoServiceSpec, "runtime" | "fromService" | "repo" | "image">;

// projectRepoUrl: undefined while the project hasn't loaded, "" when it has
// no default repository.
export function buildBlock(spec: BuildSpec | undefined, projectRepoUrl?: string): BuildBlock | undefined {
  switch (spec?.runtime) {
    case "image":
      return { kind: "image", reason: "This service runs a pre-built image. Deploy a new image tag instead." };
    case "worker":
      if (!spec.fromService && spec.image?.repository) {
        return { kind: "image", reason: "This worker runs a pre-built image. Deploy a new image tag instead." };
      }
      return {
        kind: "worker",
        source: spec.fromService,
        reason: spec.fromService
          ? `Runs ${spec.fromService}'s image. Redeploy ${spec.fromService} to update both.`
          : "Runs another service's image. Redeploy that service to update both.",
      };
    case "buildpacks":
      return { kind: "buildpacks", reason: "kuso can't build with buildpacks. Pick another builder in Settings → Build." };
  }
  if (spec && !spec.repo?.url && projectRepoUrl === "") {
    return { kind: "no-repo", reason: "No repository connected. Add one in Settings → Source." };
  }
  return undefined;
}
