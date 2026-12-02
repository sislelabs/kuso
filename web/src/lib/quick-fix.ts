// One-click fixes offered next to a crash or a missing variable. Pure:
// the component that runs them lives with the crash box.

export type QuickFix =
  | { kind: "add-database"; varName: string; addonKind: string; addonName: string }
  | { kind: "connect-database"; varName: string; addon: string }
  | { kind: "set-value"; varName: string }
  | { kind: "release-hook" };

// Variable names a managed database provides, by the database kind that
// provides them. Keys are matched in full, uppercased.
const VAR_KIND: [RegExp, string][] = [
  [/^(DATABASE_URL|POSTGRES_URL|POSTGRESQL_URL|PG_URL|DB_URL|DATABASE_URI|PGHOST|PGDATABASE|POSTGRES_HOST)$/, "postgres"],
  [/^(REDIS_URL|REDIS_HOST|REDIS_URI|CACHE_URL)$/, "redis"],
  [/^(VALKEY_URL)$/, "valkey"],
  [/^(MONGO_URL|MONGODB_URI|MONGO_URI|MONGODB_URL)$/, "mongodb"],
  [/^(AMQP_URL|RABBITMQ_URL|CLOUDAMQP_URL)$/, "rabbitmq"],
  [/^(NATS_URL)$/, "nats"],
  [/^(CLICKHOUSE_URL)$/, "clickhouse"],
  [/^(KAFKA_BROKERS|KAFKA_URL)$/, "redpanda"],
  [/^(S3_ENDPOINT|S3_BUCKET|AWS_S3_BUCKET)$/, "s3"],
];

export const DATABASE_LABEL: Record<string, string> = {
  postgres: "Postgres",
  redis: "Redis",
  valkey: "Valkey",
  mongodb: "MongoDB",
  rabbitmq: "RabbitMQ",
  nats: "NATS",
  clickhouse: "ClickHouse",
  redpanda: "Redpanda",
  s3: "S3 storage",
};

export function databaseKindForVar(name: string): string | null {
  const n = name.trim().toUpperCase();
  for (const [re, kind] of VAR_KIND) if (re.test(n)) return kind;
  return null;
}

interface AddonLike {
  name: string;
  kind: string;
}

// fixesForMissingVar: connect the project's database of the right kind
// when there is one, else add one; setting the value by hand is always
// offered too.
export function fixesForMissingVar(name: string, addons: readonly AddonLike[], subscribed: readonly string[]): QuickFix[] {
  const out: QuickFix[] = [];
  const kind = databaseKindForVar(name);
  if (kind) {
    const same = addons.filter((a) => a.kind === kind);
    const unconnected = same.find((a) => !subscribed.includes(a.name));
    if (same.length === 0) out.push({ kind: "add-database", varName: name, addonKind: kind, addonName: freeName(kind, addons) });
    else if (unconnected && !same.some((a) => subscribed.includes(a.name))) {
      out.push({ kind: "connect-database", varName: name, addon: unconnected.name });
    }
  }
  out.push({ kind: "set-value", varName: name });
  return out;
}

function freeName(kind: string, addons: readonly AddonLike[]): string {
  const taken = new Set(addons.map((a) => a.name));
  if (!taken.has(kind)) return kind;
  for (let i = 2; ; i++) if (!taken.has(`${kind}-${i}`)) return `${kind}-${i}`;
}

const MISSING_IN_SUMMARY = /missing (?:env var|variable):\s*([A-Za-z_][A-Za-z0-9_]*)/i;
const MISSING_IN_LINE =
  /\b([A-Z][A-Z0-9_]{2,})\b[^\n]{0,40}?\b(?:is not set|not set|is missing|missing|is required|required|undefined|not defined)\b/;

// missingVarFromCrash finds the variable a crash complained about: the
// classifier's summary names it, else a log line like "DATABASE_URL not set".
export function missingVarFromCrash(summary: string | undefined, lines: readonly string[]): string | null {
  const m = summary ? MISSING_IN_SUMMARY.exec(summary) : null;
  if (m) return m[1];
  for (let i = lines.length - 1; i >= 0; i--) {
    const l = MISSING_IN_LINE.exec(lines[i]);
    if (l) return l[1];
  }
  return null;
}

const NEEDS_MIGRATIONS =
  /relation "[^"]+" does not exist|no such table|Table '[^']+' doesn't exist|\bP2021\b|pending migrations|run (?:your )?migrations|migrations? (?:have|has) not been (?:run|applied)/i;

// needsMigrations: the app reached its database but the schema isn't
// there, the shape a missing release hook (migrate step) leaves.
export function needsMigrations(lines: readonly string[]): boolean {
  return lines.some((l) => NEEDS_MIGRATIONS.test(l));
}
