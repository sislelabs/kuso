// Staged changes: edits to a service's variables and settings that are
// held in the browser until the user deploys them together, so each
// service rolls once instead of once per card.

export interface StagedEnvSet {
  name: string;
  value: string;
  // The deployed value when staged; null for a new variable. Undefined
  // when the editor couldn't see it (masked/secret-backed).
  before: string | null | undefined;
  // Secret-looking values are kept in memory only and shown by
  // fingerprint, never in clear, in the review.
  sensitive: boolean;
  // The value went with a reload (secrets are never stored): `value` is
  // blank, and the set can't deploy until it's typed again or discarded.
  lost?: boolean;
}

export interface StagedEnvUnset {
  name: string;
  before: string | undefined;
  sensitive: boolean;
}

export interface StagedEnv {
  set: StagedEnvSet[];
  unset: StagedEnvUnset[];
}

// Settings are stored as raw form-field overrides. `base` keeps each
// field's deployed value at staging time so the review can say when
// someone else changed it since.
export interface StagedSettings {
  fields: Record<string, unknown>;
  base: Record<string, unknown>;
  // Write-only fields whose value went with a reload, like a lost variable.
  lost?: string[];
}

// The last "Test path" run from the health check card, so the review can
// say whether the staged path answered before it's deployed.
export interface StagedHealthcheckTest {
  path: string;
  // The port the test hit ("" = the service port).
  port: string;
  passed: boolean;
  // "404 Not Found", "No answer: connection refused", …
  summary: string;
  at: number;
}

export interface StagedService {
  env?: StagedEnv;
  settings?: StagedSettings;
  healthcheckTest?: StagedHealthcheckTest;
  // Last apply error per item key ("env:NAME" or "settings"), kept so a
  // partial failure shows on the item and the user can retry it.
  errors?: Record<string, string>;
}

export type StagedProject = Record<string, StagedService>;
export type StagedState = Record<string, StagedProject>;
