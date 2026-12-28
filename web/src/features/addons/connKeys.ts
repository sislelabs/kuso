import type { KusoEnvVar } from "@/types/projects";

// CONN_KEYS lists the variables an addon of each kind gives a connected
// service. Mirrors connKeys in server-go/internal/addons/mount_conflict.go
// (connKeys.test.ts compares the two).
export const CONN_KEYS: Readonly<Record<string, readonly string[]>> = {
  postgres: ["DATABASE_URL", "DIRECT_URL", "POOLER_HOST", "POOLER_PORT", "POOLER_URL", "POSTGRES_DB", "POSTGRES_HOST",
    "POSTGRES_PASSWORD", "POSTGRES_PORT", "POSTGRES_USER", "READONLY_DATABASE_URL"],
  mysql: ["DATABASE_URL", "MYSQL_DB", "MYSQL_HOST", "MYSQL_PASSWORD", "MYSQL_PORT", "MYSQL_URL", "MYSQL_USER"],
  mongodb: ["DATABASE_URL", "MONGODB_URI", "MONGO_DB", "MONGO_HOST", "MONGO_PASSWORD", "MONGO_PORT", "MONGO_URL", "MONGO_USER"],
  redis: ["REDIS_HOST", "REDIS_MASTER_NAME", "REDIS_PASSWORD", "REDIS_PORT", "REDIS_SENTINEL_HOST", "REDIS_SENTINEL_PORT",
    "REDIS_SENTINEL_URL", "REDIS_URL"],
  valkey: ["REDIS_HOST", "REDIS_PASSWORD", "REDIS_PORT", "REDIS_URL", "VALKEY_HOST", "VALKEY_PORT", "VALKEY_URL"],
  rabbitmq: ["AMQP_URL", "RABBITMQ_HOST", "RABBITMQ_PASSWORD", "RABBITMQ_PORT", "RABBITMQ_URL", "RABBITMQ_USER"],
  redpanda: ["KAFKA_BROKERS", "KAFKA_HOST", "KAFKA_PORT", "REDPANDA_ADMIN_URL", "REDPANDA_PROXY_URL",
    "REDPANDA_SCHEMA_REGISTRY_URL", "REDPANDA_URL"],
  clickhouse: ["CLICKHOUSE_DATABASE", "CLICKHOUSE_HOST", "CLICKHOUSE_HTTP_PORT", "CLICKHOUSE_NATIVE_PORT",
    "CLICKHOUSE_NATIVE_URL", "CLICKHOUSE_PASSWORD", "CLICKHOUSE_URL", "CLICKHOUSE_USER"],
  nats: ["NATS_HOST", "NATS_MONITOR_URL", "NATS_PORT", "NATS_TOKEN", "NATS_URL"],
  meilisearch: ["MEILI_HOST", "MEILI_MASTER_KEY", "MEILI_PORT", "MEILI_URL"],
  mailpit: ["MAILPIT_UI_URL", "MAIL_ENCRYPTION", "MAIL_HOST", "MAIL_PASSWORD", "MAIL_PORT", "MAIL_USERNAME", "SMTP_FROM",
    "SMTP_HOST", "SMTP_PORT"],
  s3: ["AWS_ACCESS_KEY_ID", "AWS_DEFAULT_REGION", "AWS_REGION", "AWS_SECRET_ACCESS_KEY", "S3_ACCESS_KEY_ID", "S3_BUCKET",
    "S3_ENDPOINT", "S3_REGION", "S3_SECRET_ACCESS_KEY"],
};

// Takeover: variables a service reads from addon `from` today and would read
// from the newly connected addon instead.
export interface Takeover {
  from: string;
  keys: string[];
  // The service still reads other variables from it.
  partial: boolean;
}

// readsAddon: from its connection Secret, mounted whole or named by a
// variable of the service's own (${{ db.KEY }}).
function readsAddon(v: Pick<KusoEnvVar, "source" | "addon" | "valueFrom">, addon: string): boolean {
  if (v.source === "addon-secret") return v.addon === addon;
  const ref = v.valueFrom?.secretKeyRef;
  const secret = ref && typeof ref === "object" && "name" in ref ? ref.name : undefined;
  return typeof secret === "string" && secret.endsWith(`-${addon}-conn`);
}

// takeovers says what connecting an addon that provides `keys` replaces in a
// service. vars is the service's list as its environment reads it: a variable
// it sets itself has another source and stays. connected are its addons now;
// one whose variables aren't in vars yet (it was just created) counts with
// the variables of its kind.
export function takeovers(
  addon: string,
  keys: readonly string[],
  vars: readonly Pick<KusoEnvVar, "name" | "source" | "addon" | "valueFrom">[],
  connected: readonly { name: string; kind: string }[],
): Takeover[] {
  const from = new Map<string, string[]>();
  const add = (name: string, key: string) => from.set(name, [...(from.get(name) ?? []), key]);
  const seen = new Map(vars.map((v) => [v.name, v]));
  const listed = new Set(vars.map((v) => v.addon).filter(Boolean));
  for (const key of keys) {
    const v = seen.get(key);
    if (v) {
      if (v.source === "addon-secret" && v.addon && v.addon !== addon) add(v.addon, key);
      continue;
    }
    const pending = connected.find((a) => a.name !== addon && !listed.has(a.name) && CONN_KEYS[a.kind]?.includes(key));
    if (pending) add(pending.name, key);
  }
  const partial = (name: string, moved: readonly string[]) =>
    vars.some((v) => !moved.includes(v.name ?? "") && readsAddon(v, name)) ||
    (!listed.has(name) && connected.some((a) => a.name === name && CONN_KEYS[a.kind]?.some((k) => !moved.includes(k))));
  return [...from].map(([name, list]) => ({ from: name, keys: list.sort(), partial: partial(name, list) }));
}
