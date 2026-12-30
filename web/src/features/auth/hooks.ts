"use client";

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useRouter } from "next/navigation";
import { toast } from "sonner";
import { ApiError, clearJwt } from "@/lib/api-client";
import { STATUS_POLL_MS } from "@/lib/polling";
import { useRequestMode } from "@/lib/requestMode";
import { getAuthMethods, getProfile, getSession, login as loginApi } from "./api";
import type { LoginInput } from "./schemas";
import { safeRedirectTarget } from "./redirect";
import { guardLeave, stashDrafts } from "@/lib/unsaved-guard";
import { claimStaged, resetStaged } from "@/features/staged/store";
import { coversEnvironment } from "@/features/users/envLimit";
import type { EnvironmentRole } from "@/types/api";

export const sessionQueryKey = ["auth", "session"] as const;

export interface SessionShape {
  user: {
    id: string;
    name: string;
    email: string;
    image: string | null;
    role: string;
  };
  session: {
    permissions: string[];
    userGroups: string[];
    instanceRole: "admin" | "editor" | "viewer" | "";
    adminAll: boolean;
    editorsMayEditProduction: boolean;
    projectRoles: Record<string, "admin" | "editor" | "viewer">;
    projectEnvironments: Record<string, EnvironmentRole[]>;
  };
  // Answered from the server's cached access during a database outage.
  degraded: boolean;
}

export function useSession() {
  return useQuery<SessionShape | null>({
    queryKey: sessionQueryKey,
    queryFn: async () => {
      try {
        const [s, p] = await Promise.all([getSession(), getProfile()]);
        if (!s.isAuthenticated) return null;
        claimStaged(p.id);
        const fullName = [p.firstName, p.lastName].filter(Boolean).join(" ");
        return {
          user: {
            id: p.id,
            name: fullName || p.username,
            email: p.email,
            image: p.image ?? null,
            role: p.role,
          },
          session: {
            permissions: p.permissions ?? [],
            userGroups: p.userGroups ?? [],
            instanceRole: p.instanceRole ?? "",
            adminAll: p.adminAll ?? false,
            editorsMayEditProduction: s.editorsMayEditProduction ?? false,
            projectRoles: p.projectRoles ?? {},
            projectEnvironments: p.projectEnvironments ?? {},
          },
          degraded: p.degraded ?? false,
        };
      } catch (e) {
        if (e instanceof ApiError && (e.status === 401 || e.status === 403)) {
          // null sends the page to /login.
          stashDrafts();
          return null;
        }
        throw e;
      }
    },
    staleTime: 60_000,
    refetchInterval: (q) => (q.state.data?.degraded ? STATUS_POLL_MS : false),
  });
}

export function useAuthMethods() {
  return useQuery({
    queryKey: ["auth", "methods"] as const,
    queryFn: getAuthMethods,
    staleTime: 5 * 60_000,
  });
}

export function useLogin() {
  const qc = useQueryClient();
  const router = useRouter();
  return useMutation({
    // LoginForm shows the error inline (mutateAsync + catch).
    meta: { skipGlobalErrorToast: true },
    mutationFn: (input: LoginInput) => loginApi(input),
    onSuccess: async () => {
      // Identity boundary: start from a clean cache. If a previous user
      // signed out in this tab without a full reload, their cached
      // queries (projects, users, audit, tokens…) would otherwise be
      // served to this session until each one's next refetch. clear()
      // also makes any mounted session observer refetch with the new
      // cookie, so the old invalidateQueries call is subsumed.
      qc.clear();
      await qc.invalidateQueries({ queryKey: sessionQueryKey });
      const url = new URL(window.location.href);
      const raw = url.searchParams.get("next") ?? "/projects";
      // Open-redirect guard: only same-origin paths are honoured.
      const next = safeRedirectTarget(raw, window.location.origin) ?? "/projects";
      router.replace(next);
    },
  });
}

export function useSignOut() {
  const qc = useQueryClient();
  const router = useRouter();
  const signOut = () => {
    // Await the server-side cookie drop before clearing local state so
    // a fast follow-up login can't race the old session. clearJwt
    // swallows network errors, so .finally always runs.
    void clearJwt().then((revoked) => {
      // The cookie is gone either way, so this browser is signed out.
      if (!revoked) {
        toast.error("Signed out of this browser, but kuso couldn't end the session on the server", {
          description: "It stays valid until it expires. Sign in and out again once kuso is healthy.",
          duration: Infinity,
        });
      }
      // Identity boundary: wipe the ENTIRE query cache, not just the
      // session query. removeQueries(sessionQueryKey) alone left every
      // other cached query (projects, users, audit, tokens, SQL
      // results) readable by the next user of this browser until its
      // own refetch.
      qc.clear();
      resetStaged();
      router.replace("/login");
    });
  };
  return () => guardLeave("/login", signOut);
}

// useCan returns true when the current session carries the
// requested permission. Components use this to gate Save bars,
// destructive buttons, sensitive tabs, etc. Returns false during
// the initial session fetch so we err on the side of hiding stuff
// (better than flashing an unauthorized control then yanking it).
//
// useCan checks an INSTANCE-level permission against the JWT-baked perm
// set (settings:admin, user:write, audit:read, billing:read,
// system:update, settings:read). In role-system v2 these are the only
// perms in the token; PROJECT-scoped affordances must use
// useCanOnProject instead — useCan will (correctly) return false for a
// project perm because non-admins don't carry them in the JWT.
//
// Pass an array to OR multiple perms.
export function useCan(perm: string | string[]): boolean {
  const { data } = useSession();
  if (!data) return false;
  const have = data.session.permissions ?? [];
  const wants = Array.isArray(perm) ? perm : [perm];
  for (const w of wants) {
    if (have.includes(w)) return true;
  }
  return false;
}

// permsForProjectRole mirrors server auth.PermsForProjectRole — the
// project-scoped half of the matrix. Keep in lockstep with
// server-go/internal/auth/permissions.go.
function permsForProjectRole(role: "admin" | "editor" | "viewer" | ""): Set<string> {
  const read = ["project:read", "services:read", "addons:read"];
  const write = ["services:deploy", "project:write", "services:write", "addons:write", "secrets:write"];
  const adminOnly = ["secrets:read", "shell:exec", "sql:read"];
  switch (role) {
    case "admin":
      return new Set([...read, ...write, ...adminOnly]);
    case "editor":
      return new Set([...read, ...write]);
    case "viewer":
      return new Set(read);
    default:
      return new Set();
  }
}

// useProjectRole returns the caller's effective role on a project
// ("admin" for instance admins via adminAll), or "" if the project is
// invisible to them. With env it includes a role held only on that
// environment; pass it for an action the server limits to one environment.
export function useProjectRole(project: string, env?: string): "admin" | "editor" | "viewer" | "" {
  const { data } = useSession();
  if (!data) return "";
  if (data.session.adminAll) return "admin";
  const base = data.session.projectRoles?.[project] ?? "";
  if (env === undefined) return base;
  return roleOnEnvironment(base, data.session.projectEnvironments?.[project] ?? [], env);
}

const RANK = { "": 0, viewer: 1, editor: 2, admin: 3 } as const;

export function roleOnEnvironment(
  base: "admin" | "editor" | "viewer" | "",
  limited: readonly EnvironmentRole[],
  env: string,
): "admin" | "editor" | "viewer" | "" {
  return limited.reduce<"admin" | "editor" | "viewer" | "">(
    (best, l) => (coversEnvironment(l.environments, env) && RANK[l.role] > RANK[best] ? l.role : best),
    base,
  );
}

// useCanOnProject gates a PROJECT-scoped affordance by resolving the
// caller's effective role on `project` and checking the role's perm set
// — the client-side analog of the server's requireProjectAccess +
// PermsForProjectRole, and of the production rule: an editor changes
// something only where env names a non-production environment. Leave env out
// for what production shares (a service's own settings, project settings),
// and use Perms.Deploy for what editors may do to production. Use for Save/Deploy/Run/env/addon/SQL/shell
// buttons inside a project. Pass an array to OR, and env as in
// useProjectRole.
export function useCanOnProject(project: string, perm: string | string[], env?: string): boolean {
  const role = useProjectRole(project, env);
  const gated = useProductionGate(project, env) !== undefined;
  if (role === "") return false;
  const have = permsForProjectRole(role);
  const wants = Array.isArray(perm) ? perm : [perm];
  return wants.some((w) => have.has(w) && !(gated && CHANGES.has(w)));
}

const CHANGES = new Set(["project:write", "services:write", "addons:write", "secrets:write"]);

export const PRODUCTION_GATE =
  "Changing production needs the project admin role. As an editor you can deploy it, and change any other environment.";

// useProductionGate is why the caller may not change env of project (left
// out: what production shares), or undefined when the production rule does
// not hold them. Server: internal/auth/production.go.
// In request mode (lib/requestMode.ts) the controls open and what the rule
// refuses goes to the project admins instead; useProductionRule still says
// the rule holds.
export function useProductionGate(project: string, env?: string): string | undefined {
  const gate = useProductionRule(project, env);
  return useRequestMode(project) ? undefined : gate;
}

export function useProductionRule(project: string, env?: string): string | undefined {
  const role = useProjectRole(project, env);
  const { data } = useSession();
  return productionGate(role, env, data?.session.editorsMayEditProduction ?? false);
}

// useRequestsChange: what the caller changes in env goes to the project admins
// as a change request instead of being made.
export function useRequestsChange(project: string, env?: string): boolean {
  const held = useProductionRule(project, env) !== undefined;
  return useRequestMode(project) && held;
}

export function productionGate(
  role: "admin" | "editor" | "viewer" | "",
  env: string | undefined,
  editorsMayEdit: boolean,
): string | undefined {
  const production = !env || env === "production";
  return role === "editor" && production && !editorsMayEdit ? PRODUCTION_GATE : undefined;
}

export const NEEDS_EDITOR = "Requires editor access on this project";
export const PRODUCTION_NEEDS_ADMIN = "Changing production needs the project admin role.";

// noWriteReason says why someone with role can't change env of a project
// (left out: what production shares). Only editors are let into production
// by the setting, so a viewer there is told it takes an admin too.
export function noWriteReason(
  role: "admin" | "editor" | "viewer" | "",
  env: string | undefined,
  editorsMayEdit: boolean,
): string {
  const gate = productionGate(role, env, editorsMayEdit);
  if (gate) return gate;
  const production = !env || env === "production";
  return production && !editorsMayEdit ? PRODUCTION_NEEDS_ADMIN : NEEDS_EDITOR;
}

export function useNoWriteReason(project: string, env?: string): string {
  const role = useProjectRole(project, env);
  const { data } = useSession();
  return noWriteReason(role, env, data?.session.editorsMayEditProduction ?? false);
}

// Common permission strings — match what server/internal/auth/permissions.go
// emits. Re-declared here so consumers don't have to memorize the
// magic strings or chase typos.
export const Perms = {
  SettingsAdmin: "settings:admin",
  SettingsRead: "settings:read",
  AuditRead: "audit:read",
  UserWrite: "user:write",
  ProjectWrite: "project:write",
  ProjectRead: "project:read",
  ServicesWrite: "services:write",
  Deploy: "services:deploy",
  ServicesRead: "services:read",
  SecretsWrite: "secrets:write",
  SecretsRead: "secrets:read",
  SQLRead: "sql:read",
  ShellExec: "shell:exec",
  AddonsWrite: "addons:write",
  AddonsRead: "addons:read",
  SystemUpdate: "system:update",
} as const;

// usePending returns true when the session exists but the user has no
// usable access yet (awaiting an admin grant). Mirrors server
// auth.IsPending in role-system v2: an instance admin is never pending;
// anyone else is pending iff they can see zero projects. Drives the
// redirect to /awaiting-access.
//
// NOTE: must NOT key off permissions.length===0 anymore — in v2 every
// non-admin has an empty JWT perm set, which previously bounced every
// editor/viewer to awaiting-access even with valid project grants.
export function usePending(): boolean {
  const { data } = useSession();
  if (!data) return false;
  const s = data.session;
  if (s.adminAll) return false;
  return Object.keys(s.projectRoles ?? {}).length === 0;
}
