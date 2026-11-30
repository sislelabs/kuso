// Wire shape of an API token's scope (server-go auth.TokenScope).

export type TokenAccess = "read" | "deploy" | "full";

export interface TokenScope {
  access: TokenAccess;
  // Empty: every project the token's owner can reach.
  projects: string[];
  // Environment names, or NON_PRODUCTION. Empty: every environment.
  environments: string[];
}

// Stands for every environment except production (auth.EnvNonProduction).
export const NON_PRODUCTION = "non-production";

// What token rows carry. Servers from before scopes send none of these,
// and "unknown" is a row whose stored scope didn't parse.
export interface TokenScopeFields {
  access?: TokenAccess | "unknown";
  projects?: string[];
  environments?: string[];
}

export const FULL_SCOPE: TokenScope = { access: "full", projects: [], environments: [] };

// What a new token form starts with: wider access is a choice, not a default.
export const NEW_TOKEN_SCOPE: TokenScope = { access: "read", projects: [], environments: [] };

export function scopeRequest(s: TokenScope): Partial<TokenScope> {
  return s.access === "full" && s.projects.length === 0 && s.environments.length === 0 ? {} : s;
}

function sameSet(got: string[], asked: string[]): boolean {
  return got.length === asked.length && asked.every((v) => got.includes(v));
}

// During a rolling update an older replica ignores the scope and answers
// with a wider token; that token must not be handed out as a scoped one.
export function assertScopeApplied<T extends TokenScopeFields>(asked: TokenScope, issued: T): T {
  const same =
    (issued.access ?? "full") === asked.access &&
    sameSet(issued.projects ?? [], asked.projects) &&
    sameSet(issued.environments ?? [], asked.environments);
  if (!same) {
    throw new Error("The server ignored the requested scope. Revoke the new token, update kuso and try again.");
  }
  return issued;
}

export function scopeLabel(s: TokenScopeFields): string {
  const access = { read: "Read", deploy: "Deploy", full: "Full access", unknown: "Unknown scope" }[s.access ?? "full"];
  const list = (names: string[], noun: string) =>
    names.length <= 2 ? names.join(", ") : `${names.length} ${noun}`;
  const parts = [access];
  if (s.projects?.length) parts.push(list(s.projects, "projects"));
  if (s.environments?.length) parts.push(list(s.environments, "environments"));
  return parts.join(" · ");
}
