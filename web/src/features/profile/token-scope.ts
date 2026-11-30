// Wire shape of an API token's scope (server-go auth.TokenScope).

export type TokenAccess = "read" | "deploy" | "full";

export interface TokenScope {
  access: TokenAccess;
  // Empty: every project the token's owner can reach.
  projects: string[];
}

// What token rows carry. Servers from before scopes send neither field,
// and "unknown" is a row whose stored scope didn't parse.
export interface TokenScopeFields {
  access?: TokenAccess | "unknown";
  projects?: string[];
}

export const FULL_SCOPE: TokenScope = { access: "full", projects: [] };

export function scopeRequest(s: TokenScope): Partial<TokenScope> {
  return s.access === "full" && s.projects.length === 0 ? {} : s;
}

// During a rolling update an older replica ignores the scope and answers
// with a full token; that token must not be handed out as a scoped one.
export function assertScopeApplied<T extends TokenScopeFields>(asked: TokenScope, issued: T): T {
  const got = issued.projects ?? [];
  const same =
    (issued.access ?? "full") === asked.access &&
    got.length === asked.projects.length &&
    asked.projects.every((p) => got.includes(p));
  if (!same) {
    throw new Error("The server ignored the requested scope. Revoke the new token, update kuso and try again.");
  }
  return issued;
}

export function scopeLabel(s: TokenScopeFields): string {
  const access = { read: "Read", deploy: "Deploy", full: "Full access", unknown: "Unknown scope" }[s.access ?? "full"];
  const projects = s.projects ?? [];
  if (projects.length === 0) return access;
  return `${access} · ${projects.length <= 2 ? projects.join(", ") : `${projects.length} projects`}`;
}
