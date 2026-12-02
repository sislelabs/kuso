import { envGroupName, isProductionGroup } from "@/lib/env-group";
import { ApiError } from "@/lib/api-client";
import type { KusoEnvironment } from "@/types/projects";

const SOURCE_SERVICE = "kuso.sislelabs.com/env-group-source-service";

export interface PromotionSource {
  // The service whose production env takes the image. For an env-group
  // clone (web-staging) that is the service it was cloned from (web).
  service: string;
  from: string;
  tag?: string;
}

// promotableFrom names what "Promote to production" on env would move, or
// undefined where there is nothing to: production itself, a pull request's
// preview, or an environment with no image yet.
export function promotableFrom(project: string, service: string, env?: KusoEnvironment): PromotionSource | undefined {
  if (!env || isProductionGroup(env)) return undefined;
  const from = envGroupName(env);
  if (env.spec.kind === "preview" || from.startsWith("preview-")) return undefined;
  const tag = env.spec.image?.tag;
  if (!tag) return undefined;
  const source = env.metadata.annotations?.[SOURCE_SERVICE];
  const prefix = `${project}-`;
  return { service: source?.startsWith(prefix) ? source.slice(prefix.length) : service, from, tag };
}

// promotionNeedsForce: the server refused because the image may carry
// build-time values the target does not use. Only a rebuild for the target
// or a forced promotion (project admin) gets past it.
export function promotionNeedsForce(e: unknown): boolean {
  return e instanceof ApiError && e.status === 400 && /force the promotion/.test(e.message);
}
