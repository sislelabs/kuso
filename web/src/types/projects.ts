// Project / service / env / addon wire shapes. The spec types come from the
// server's Go types (generated.ts); here they only get narrower where the UI
// knows more than "string".
import type * as gen from "./generated";

// Narrow replaces some of T's fields.
export type Narrow<T, N> = Omit<T, keyof N> & N;

export interface KusoMeta {
  name: string;
  namespace?: string;
  uid?: string;
  creationTimestamp?: string;
  // Set while a deleted object's resources are being torn down.
  deletionTimestamp?: string;
  labels?: Record<string, string>;
  annotations?: Record<string, string>;
}

export type { DomainRules, KusoRepoRef, KusoVolume, KusoVolumeBackup, VerifyCheck } from "./generated";

export type KusoProjectSpec = gen.KusoProjectSpec;

export interface KusoProject {
  metadata: KusoMeta;
  spec: KusoProjectSpec;
  status?: Record<string, unknown>;
}

export type ResourceQuantities = { cpu?: string; memory?: string };

export type KusoServiceSpec = Narrow<
  gen.KusoServiceSpec,
  {
    // The server's validateRuntime: four build strategies, "worker" (no HTTP,
    // reuses a sibling's image via fromService) and "image" (pre-built).
    runtime?: "dockerfile" | "nixpacks" | "buildpacks" | "static" | "worker" | "image";
    resources?: { requests?: ResourceQuantities; limits?: ResourceQuantities };
    // enabled governs the production env; nonProduction ("on" default |
    // "off") governs every other env, which sleeps by default.
    sleep?: Narrow<gen.KusoServiceSleep, { nonProduction?: "on" | "off" }>;
    domains?: Narrow<gen.KusoDomain, { tls?: boolean }>[];
    envVars?: KusoEnvVar[];
    previews?: Narrow<gen.KusoServicePreviews, { previewEnvVars?: KusoEnvVar[] }>;
    // null = never chosen (mount everything); [] = opted into nothing.
    sharedEnvKeys?: string[] | null;
    subscribedAddons?: string[] | null;
  }
>;

// As one environment reads it, a row also says where its value comes from:
// source "managed-secret" is a key of the service's own Secret, editable like
// any other; "addon-secret" comes from the addon named in addon, and editing
// it writes a service variable of the same name, which wins over the mount.
export type KusoEnvVar = Narrow<gen.ServiceEnvVar, { name?: string }>;

export interface KusoService {
  metadata: KusoMeta;
  spec: KusoServiceSpec;
  status?: Record<string, unknown>;
}

export type KusoEnvironmentSpec = Narrow<
  gen.KusoEnvironmentSpec,
  {
    // production: created with the service; preview: per PR or branch;
    // custom: created by a user (staging, qa).
    kind: "production" | "preview" | "custom";
    envVars?: KusoEnvVar[];
    sharedEnvKeys?: string[] | null;
    subscribedAddons?: string[] | null;
  }
>;

export interface KusoEnvironment {
  metadata: KusoMeta;
  spec: KusoEnvironmentSpec;
  status?: {
    commit?: string;
    imageTag?: string;
    ready?: boolean;
    url?: string;
    lastDeployedAt?: string;
    phase?: string;
    // Unified per-env service-state rollup, server-derived on the
    // describe path (server-go/internal/projects/state.go). One
    // answer to "is my app up?" — build + deployment + pod health
    // folded into a single value. stateDetail is the short human
    // reason ("release hook failed; last green build still serving").
    state?:
      | "running"
      | "degraded"
      | "crashlooping"
      | "deploying"
      | "building"
      | "build_failed"
      | "release_failed"
      | "sleeping"
      | "stopped"
      | "no_image"
      | "unknown"
      | (string & {});
    stateDetail?: string;
    // Why the env's last change isn't live: the operator couldn't apply
    // it, or the release hook of a deployed image failed (no build row
    // says so for an image deploy).
    applyError?: string;
    // When the Deployment's current ReplicaSet finished rolling out
    // (any rollout: build, config, image, rollback). Absent mid-rollout.
    rolloutCompletedAt?: string;
    [k: string]: unknown;
  };
}

// Slim shapes GET /api/projects/summary returns (summaryService /
// summaryEnvironment in server-go handlers/projects.go): only what the
// dashboard cards, health rollup, palette and top bar read. The full CRs
// are on the describe endpoint. Helpers that serve both take these, so a
// full CR fits too. annotations carries only promoted-at on envs.
type SummaryMeta = KusoMeta;

export interface KusoServiceSummary {
  metadata: SummaryMeta;
  spec: Pick<KusoServiceSpec, "project" | "displayName" | "repo" | "runtime" | "port" | "domains" | "stopped" | "internal"> & {
    // Names only: values never leave the describe endpoint.
    envVars?: { name?: string }[];
  };
  // The newest build of production's branch, when it failed. Only the
  // projects summary sends it.
  failedBuild?: { id: string; branch?: string; status: string };
}

export interface KusoEnvironmentSummary {
  metadata: SummaryMeta;
  spec: Pick<
    KusoEnvironmentSpec,
    "project" | "service" | "kind" | "branch" | "host" | "additionalHosts" | "domainRoutes" | "tlsEnabled" | "envFromSecrets" | "maintenance"
  > & { image?: { tag?: string } };
  status?: KusoEnvironment["status"];
}

export type AddonSize = "tiny" | "small" | "medium" | "large";

export type KusoAddonSpec = Narrow<
  gen.KusoAddonSpec,
  { size?: AddonSize; variant?: "pgvector" | "postgis"; tls?: "disable" | "require" }
>;

export interface KusoAddon {
  metadata: KusoMeta;
  spec: KusoAddonSpec;
  status?: {
    ready?: boolean;
    connectionSecret?: string;
    endpoint?: string;
    [k: string]: unknown;
  };
}

// What an addon's status is read from; the summary sends no more.
export type KusoAddonSummary = Pick<KusoAddon, "metadata" | "status"> & {
  spec: Pick<KusoAddonSpec, "project" | "kind" | "external" | "pooler">;
};

// Health rollup computed client-side from a project's services + envs.
export type ProjectHealth = "healthy" | "building" | "failed" | "sleeping" | "empty";
