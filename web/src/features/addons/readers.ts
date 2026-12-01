import { envGroupName } from "@/lib/env-group";
import { serviceShortName } from "@/lib/utils";
import type { KusoEnvironment } from "@/types/projects";

export interface AddonReader {
  service: string;
  env: string;
}

// addonReaders lists the services whose pods get addonCR's credentials, per
// environment: from what the environments mount and reference, so a named
// environment's own copy counts even when no service subscribes to it by name.
export function addonReaders(envs: readonly KusoEnvironment[], project: string, addonCR: string): AddonReader[] {
  const conn = `${addonCR}-conn`;
  const refersTo = (valueFrom: Record<string, unknown> | undefined) => {
    const ref = valueFrom?.secretKeyRef;
    return !!ref && typeof ref === "object" && "name" in ref && ref.name === conn;
  };
  return envs
    .filter((e) => (e.spec.envFromSecrets ?? []).includes(conn) || (e.spec.envVars ?? []).some((v) => refersTo(v.valueFrom)))
    .map((e) => ({ service: serviceShortName(project, e.spec.service), env: envGroupName(e) }));
}
