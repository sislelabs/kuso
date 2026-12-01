// stopsFirst: a service with a disk only one pod can write to is rolled by
// stopping the old pod before the new one starts (the env chart's Recreate
// strategy), so every rollout interrupts it. Mirrors
// operator/helm-charts/kusoenvironment/templates/deployment.yaml.
export function stopsFirst(volumes: readonly { accessMode?: string }[] | undefined): boolean {
  return (volumes ?? []).some((v) => !["RWX", "READWRITEMANY"].includes((v.accessMode || "ReadWriteOnce").toUpperCase()));
}

export const STOPS_FIRST_NOTE =
  "Its disk can't be shared, so the running pod stops before the new one starts: requests fail until the new one is ready.";
