import type { BuildStall, BuildSummary } from "@/features/services/api";

export interface DeployStall extends BuildStall {
  // The build pod container that's stuck (env-detect, buildkit, …).
  container?: string;
  // When the server fails the build if it's still stuck.
  failsAt?: string;
}

// DeployBuild is BuildSummary plus the promotion fields newer servers
// send. Every addition is optional so the UI still works against an
// older server that omits them.
export interface DeployBuild extends BuildSummary {
  // Env-group names where this build is the one currently live.
  liveEnvs?: string[];
  // The env-group copy ("web-staging") the build was made for, when an env
  // of this service runs or ran it because it was promoted from there.
  promotedFrom?: string;
  waitingFor?: string;
  notPromotedReason?: string;
  cancelReason?: string;
  releaseJob?: string;
  releaseLogTail?: string;
  stalled?: DeployStall;
  // The deploy check verdict in each environment the build went live in.
  deployChecks?: BuildDeployCheck[];
}

export type DeployCheckState = "watching" | "healthy" | "regressed" | "inconclusive";

export interface BuildDeployCheck {
  environment: string;
  state: DeployCheckState;
  summary?: string;
  // What the guard did on a regression: reverted, held, revert_failed.
  guard?: string;
}

export type BuildRowStatus =
  | "active"
  | "superseded"
  | "failed"
  | "release-failed"
  | "running"
  | "pending"
  | "queued"
  | "cancelled"
  | "unknown";
