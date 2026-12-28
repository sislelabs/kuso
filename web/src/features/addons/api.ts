import { api } from "@/lib/api-client";
import { CONN_KEYS } from "./connKeys";
import type { CreateAddonRequest } from "@/types/generated";
import type { KusoAddon, Narrow } from "@/types/projects";

// externalCredentials has the server create the source Secret for an external
// addon; it needs the kind's connection URL key (connectionURLKey).
export type CreateAddonBody = Narrow<
  CreateAddonRequest,
  { variant?: "pgvector" | "postgis"; tls?: "disable" | "require" }
>;

export async function createAddon(project: string, body: CreateAddonBody): Promise<KusoAddon> {
  return api(`/api/projects/${encodeURIComponent(project)}/addons`, { method: "POST", body });
}

// Connection-URL key the server's hasConnectionURL accepts, per kind.
export function connectionURLKey(kind: string): string {
  switch (kind) {
    case "redis":
      return "REDIS_URL";
    case "valkey":
      return "VALKEY_URL";
    case "mongodb":
      return "MONGO_URL";
    case "rabbitmq":
      return "AMQP_URL";
    case "nats":
      return "NATS_URL";
    case "clickhouse":
      return "CLICKHOUSE_URL";
    case "redpanda":
      return "KAFKA_BROKERS";
    case "s3":
      return "S3_ENDPOINT";
    default:
      return "DATABASE_URL";
  }
}

// The variables an addon created with this body gives a connected service: an
// external one has only the URL it was given, and the server repeats a
// DATABASE_URL as DIRECT_URL (mirrorExternalSecret).
export function createdAddonKeys(body: Pick<CreateAddonBody, "kind" | "externalCredentials">): readonly string[] {
  if (!body.externalCredentials) return CONN_KEYS[body.kind] ?? [];
  const given = Object.keys(body.externalCredentials);
  return given.includes("DATABASE_URL") && !given.includes("DIRECT_URL") ? [...given, "DIRECT_URL"] : given;
}

export interface SubscribedAddons {
  subscribed: string[];
  available: string[];
}

const subscribedPath = (project: string, service: string) =>
  `/api/projects/${encodeURIComponent(project)}/services/${encodeURIComponent(service)}/subscribed-addons`;

export async function getSubscribedAddons(project: string, service: string): Promise<SubscribedAddons> {
  const res = await api<Partial<SubscribedAddons> | null>(subscribedPath(project, service));
  return { subscribed: res?.subscribed ?? [], available: res?.available ?? [] };
}

export async function setSubscribedAddons(
  project: string,
  service: string,
  addons: string[],
  // The list this edit was computed from; the server 409s if it changed.
  expected?: string[],
): Promise<void> {
  await api(subscribedPath(project, service), { method: "PUT", body: expected ? { addons, expected } : { addons } });
}
