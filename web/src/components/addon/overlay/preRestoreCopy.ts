import type { KusoAddon } from "@/types/projects";

// Kinds whose backup job the server can run right before a restore
// (snapshotKinds in server-go/internal/http/handlers/backups_restore_guard.go).
const COPIED_KINDS = new Set([
  "postgres",
  "mysql",
  "mongodb",
  "redis",
  "valkey",
  "clickhouse",
  "redpanda",
  "nats",
  "rabbitmq",
  "meilisearch",
]);

// noPreRestoreCopy says why a restore into addon saves no copy of its data
// first, or null when the server will take one. It mirrors
// startPreRestoreSnapshot: the copy is a run of the addon's backup
// schedule, so without one nothing is saved.
export function noPreRestoreCopy(addon: Pick<KusoAddon, "spec"> | undefined): string | null {
  if (!addon) return "kuso can't tell whether this database has a backup schedule";
  const { kind, useInstanceAddon, backup } = addon.spec;
  if (!COPIED_KINDS.has(kind)) return `${kind} addons aren't copied before a restore`;
  if (useInstanceAddon) return `it lives on the shared instance database ${useInstanceAddon}, which is backed up on its own schedule`;
  if (!backup?.schedule) return "it has no backup schedule";
  return null;
}
