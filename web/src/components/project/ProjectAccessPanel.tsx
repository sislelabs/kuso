"use client";

import { Select } from "@/components/ui/select";
import { useState } from "react";
import { useQuery, useMutation, useQueryClient } from "@tanstack/react-query";
import { api } from "@/lib/api-client";
import { Skeleton } from "@/components/ui/skeleton";
import { toast } from "sonner";
import { toastError } from "@/lib/errors";
import { X, Users as UsersIcon, User as UserIcon, ChevronRight, UserPlus } from "lucide-react";
import { cn } from "@/lib/utils";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover";
import { EnvLimitSelect } from "@/components/users/EnvLimitSelect";
import { ConfirmDialog } from "@/components/shared/ConfirmDialog";
import { QueryErrorState } from "@/components/shared/QueryErrorState";
import Link from "next/link";
import { useCan, Perms } from "@/features/auth";
import { useUserAccess, userDirectoryQueryKey } from "@/features/users";

// ProjectAccessPanel — the role-system-v2 per-project access list.
// Admins add users or groups to a project, each with an optional role
// override (defaults to "inherit the grantee's instance role"). A
// non-admin sees a project ONLY if they (or a group they're in) appear
// here. Admin-only; the parent gates rendering on settings:admin.

type ProjectRole = "admin" | "editor" | "viewer" | "";

interface Grant {
  id: string;
  project: string;
  kind: "user" | "group";
  userId?: string;
  groupId?: string;
  roleOverride: ProjectRole;
  // Absent on servers without environment limits.
  environments?: string[];
}

interface UserRow {
  id: string;
  username: string;
}
interface GroupRow {
  id: string;
  name: string;
}

const OVERRIDE_OPTIONS: { value: ProjectRole; label: string }[] = [
  { value: "", label: "inherit (instance role)" },
  { value: "viewer", label: "viewer" },
  { value: "editor", label: "editor" },
  { value: "admin", label: "admin" },
];

export function ProjectAccessPanel({ project }: { project: string }) {
  const qc = useQueryClient();
  const canInvite = useCan(Perms.UserWrite);
  const key = ["admin", "project-grants", project] as const;

  const grants = useQuery({
    queryKey: key,
    queryFn: () =>
      api<{ grants: Grant[] }>(`/api/projects/${encodeURIComponent(project)}/grants`).then(
        (r) => r.grants ?? []
      ),
  });
  const users = useQuery({
    queryKey: ["admin", "users"],
    queryFn: async () => {
      const res = await api<{ data?: UserRow[] } | UserRow[]>("/api/users");
      return Array.isArray(res) ? res : (res.data ?? []);
    },
  });
  const groups = useQuery({
    queryKey: ["admin", "groups"],
    queryFn: async () => {
      const res = await api<{ data?: GroupRow[] } | GroupRow[]>("/api/groups");
      return Array.isArray(res) ? res : (res.data ?? []);
    },
  });

  const invalidate = () => {
    void qc.invalidateQueries({ queryKey: key });
    void qc.invalidateQueries({ queryKey: userDirectoryQueryKey });
  };
  const [confirmRemove, setConfirmRemove] = useState<{ id: string; label: string } | null>(null);

  const add = useMutation({
    mutationFn: (body: { userId?: string; groupId?: string; role: ProjectRole }) =>
      api(`/api/projects/${encodeURIComponent(project)}/grants`, { method: "POST", body }),
    onSuccess: () => {
      toast.success("Access granted");
      invalidate();
    },
    onError: (e) => toastError(e, "Grant failed"),
  });

  const remove = useMutation({
    mutationFn: (id: string) =>
      api(`/api/projects/${encodeURIComponent(project)}/grants/${encodeURIComponent(id)}`, {
        method: "DELETE",
      }),
    onSuccess: () => {
      toast.success("Access removed");
      setConfirmRemove(null);
      invalidate();
    },
    onError: (e) => toastError(e, "Remove failed"),
  });

  const setOverride = useMutation({
    // AddProjectGrant upserts, so re-adding the same grantee updates the
    // override.
    mutationFn: (g: Grant) =>
      api(`/api/projects/${encodeURIComponent(project)}/grants`, {
        method: "POST",
        body: {
          ...(g.kind === "user" ? { userId: g.userId } : { groupId: g.groupId }),
          role: g.roleOverride,
          environments: g.environments,
        },
      }),
    onSuccess: () => {
      toast.success("Access updated");
      invalidate();
    },
    onError: (e) => toastError(e, "Update failed"),
  });

  const userName = (id?: string) => users.data?.find((u) => u.id === id)?.username ?? id ?? "?";
  const groupName = (id?: string) => groups.data?.find((g) => g.id === id)?.name ?? id ?? "?";

  if (grants.isPending) return <Skeleton className="h-32" />;

  // Distinguish a failed fetch from a genuinely empty grant list. Without
  // this an error falls through to "No grants" — which reads as "this
  // project is admin-only", the OPPOSITE of "we couldn't load access
  // control". An admin must not be told access is locked down when we
  // simply failed to read it.
  if (grants.isError) {
    return (
      <div className="rounded-md border border-[var(--danger)]/30 bg-[var(--danger-subtle)] p-4 text-xs">
        <p className="text-[var(--danger)]">
          Couldn&apos;t load project access:{" "}
          {grants.error instanceof Error ? grants.error.message : "request failed"}
        </p>
        <button
          type="button"
          onClick={() => grants.refetch()}
          className="mt-2 font-mono text-xs text-[var(--accent)] hover:underline"
        >
          Retry
        </button>
      </div>
    );
  }

  const rows = grants.data ?? [];

  return (
    <div className="space-y-3">
      <div className="rounded-md border border-[var(--border-subtle)] bg-[var(--bg-secondary)]">
        <header className="flex items-center gap-2 border-b border-[var(--border-subtle)] px-3 py-2">
          <h3 className="text-[13px] font-medium">Grants</h3>
          <span className="ml-auto font-mono text-xs text-[var(--text-tertiary)]">
            {rows.length} {rows.length === 1 ? "grant" : "grants"}
          </span>
          {canInvite && (
            <Link
              href={`/settings/users?invite=${encodeURIComponent(project)}`}
              className="inline-flex items-center gap-1 text-xs font-medium text-[var(--text-primary)] hover:underline"
            >
              <UserPlus aria-hidden className="h-3.5 w-3.5" />
              Invite someone new
            </Link>
          )}
        </header>

        {rows.length === 0 ? (
          <p className="px-3 py-2.5 text-xs text-[var(--text-tertiary)]">
            No grants. This project is visible only to admins until you add a user or group
            below.
          </p>
        ) : (
          <ul>
            {rows.map((g) => (
              <GrantRow
                key={g.id}
                grant={g}
                label={g.kind === "group" ? groupName(g.groupId) : userName(g.userId)}
                onRoleChange={(role) => setOverride.mutate({ ...g, roleOverride: role })}
                onEnvironmentsChange={(environments) => setOverride.mutate({ ...g, environments })}
                onRemove={() =>
                  setConfirmRemove({
                    id: g.id,
                    label: g.kind === "group" ? groupName(g.groupId) : userName(g.userId),
                  })
                }
              />
            ))}
          </ul>
        )}

        <AddGrantRow
          users={users.data ?? []}
          groups={groups.data ?? []}
          existing={rows}
          onAdd={(body) => add.mutate(body)}
          pending={add.isPending}
        />
      </div>
      <ConfirmDialog
        open={confirmRemove !== null}
        title={`Remove ${confirmRemove?.label ?? ""} from ${project}?`}
        body={
          <p>
            They lose access to this project unless another grant (or an admin instance role)
            still covers them. You can add them back at any time.
          </p>
        }
        confirmLabel="Remove access"
        destructive
        pending={remove.isPending}
        onConfirm={() => confirmRemove && remove.mutate(confirmRemove.id)}
        onCancel={() => setConfirmRemove(null)}
      />
      <p className="text-xs leading-relaxed text-[var(--text-tertiary)]">
        Override sets the role on <span className="text-[var(--text-secondary)]">this</span>{" "}
        project. &ldquo;inherit&rdquo; uses the grantee&apos;s instance role (viewer if they
        have none). Reading env values, opening a pod shell, the SQL browser, project export,
        and starting one-off runs (<code>kuso run</code>) are admin-only regardless of override.
        An editor deploys, rolls back and restarts production, but changes its settings,
        variables and domains only when Settings → Production access allows it. A grant limited to some
        environments applies its role only to them: production, service settings, domains,
        crons and shared secrets stay read-only. Instance admins are never limited.
      </p>
    </div>
  );
}

interface Member {
  id: string;
  username: string;
  email?: string;
}

// GrantRow renders one access grant. For a GROUP grant the name is a
// disclosure toggle: clicking it fetches + reveals the group's members
// so an admin can see who a group-scoped grant actually covers without
// leaving the project. User grants render the same minus the toggle.
function GrantRow({
  grant,
  label,
  onRoleChange,
  onEnvironmentsChange,
  onRemove,
}: {
  grant: Grant;
  label: string;
  onRoleChange: (role: ProjectRole) => void;
  onEnvironmentsChange: (environments: string[]) => void;
  onRemove: () => void;
}) {
  const [open, setOpen] = useState(false);
  const isGroup = grant.kind === "group";

  // Members load lazily on first expand (enabled-gated), cached after.
  const members = useQuery({
    queryKey: ["admin", "group-members", grant.groupId],
    queryFn: async () => {
      const res = await api<{ data?: Member[] }>(
        `/api/groups/${encodeURIComponent(grant.groupId ?? "")}/members`
      );
      return res.data ?? [];
    },
    enabled: isGroup && open && !!grant.groupId,
  });
  // "inherit" alone doesn't say what the user ends up with; the server's
  // resolver does (instance role and groups together).
  const access = useUserAccess(!isGroup && grant.roleOverride === "" ? (grant.userId ?? null) : null);
  const inherited = access.data?.projects.find((p) => p.project === grant.project)?.role;

  return (
    <li className="border-b border-[var(--border-subtle)] last:border-b-0">
      <div className="flex flex-wrap items-center gap-2 px-3 py-1.5 [&>:first-child]:min-w-32 [&>:first-child]:flex-1">
        {isGroup ? (
          <button
            type="button"
            onClick={() => setOpen((v) => !v)}
            className="flex items-center gap-1.5 truncate text-left text-xs"
            title={open ? "Hide members" : "Show members"}
          >
            <ChevronRight
              className={cn(
                "h-3 w-3 shrink-0 text-[var(--text-tertiary)] transition-transform",
                open && "rotate-90"
              )}
            />
            <UsersIcon className="h-3 w-3 shrink-0 text-[var(--text-tertiary)]" />
            <span className="truncate font-mono">{label}</span>
            <span className="text-xs text-[var(--text-tertiary)]">group</span>
          </button>
        ) : (
          <span className="flex items-center gap-1.5 truncate pl-[18px] text-xs">
            <UserIcon className="h-3 w-3 shrink-0 text-[var(--text-tertiary)]" />
            <span className="truncate font-mono">{label}</span>
            <span className="text-xs text-[var(--text-tertiary)]">user</span>
          </span>
        )}
        <Select
          size="sm"
          aria-label={`Role on this project for ${label}`}
          value={grant.roleOverride}
          onChange={(e) => onRoleChange(e.target.value as ProjectRole)}
          className="font-mono"
          wrapperClassName="w-44"
        >
          {OVERRIDE_OPTIONS.map((o) => (
            <option key={o.value} value={o.value}>
              {o.value === "" && inherited ? `inherit (now ${inherited})` : o.label}
            </option>
          ))}
        </Select>
        {grant.environments && (
          <EnvLimitSelect
            project={grant.project}
            className="w-44"
            label={`Environments of this project for ${label}`}
            value={grant.environments}
            onChange={onEnvironmentsChange}
          />
        )}
        <button
          type="button"
          onClick={onRemove}
          aria-label={`Remove access for ${label}`}
          className="inline-flex h-7 w-7 items-center justify-center rounded-md text-[var(--text-tertiary)] hover:bg-[var(--bg-tertiary)] hover:text-[var(--danger)]"
        >
          <X className="h-3 w-3" />
        </button>
      </div>
      {isGroup && open && (
        <div className="border-t border-[var(--border-subtle)]/50 bg-[var(--bg-primary)]/40 px-3 py-1.5 pl-[34px]">
          {members.isPending ? (
            <p className="text-xs text-[var(--text-tertiary)]">Loading members…</p>
          ) : members.isError ? (
            <QueryErrorState
              what="group members"
              error={members.error}
              onRetry={() => void members.refetch()}
              className="p-2 text-xs"
            />
          ) : (members.data ?? []).length === 0 ? (
            <p className="text-xs text-[var(--text-tertiary)]">
              No members. Add users to this group in Settings → Groups.
            </p>
          ) : (
            <ul className="space-y-0.5">
              {(members.data ?? []).map((m) => (
                <li
                  key={m.id}
                  className="flex items-center gap-1.5 truncate text-xs text-[var(--text-secondary)]"
                >
                  <UserIcon className="h-2.5 w-2.5 shrink-0 text-[var(--text-tertiary)]" />
                  <span className="truncate font-mono">{m.username}</span>
                  {m.email && (
                    <span className="truncate text-xs text-[var(--text-tertiary)]">
                      {m.email}
                    </span>
                  )}
                </li>
              ))}
            </ul>
          )}
        </div>
      )}
    </li>
  );
}

function AddGrantRow({
  users,
  groups,
  existing,
  onAdd,
  pending,
}: {
  users: UserRow[];
  groups: GroupRow[];
  existing: Grant[];
  onAdd: (body: { userId?: string; groupId?: string; role: ProjectRole }) => void;
  pending: boolean;
}) {
  // One popover lists every grantable user AND group (already-granted
  // ones filtered out). Clicking a row grants it immediately at the
  // default "inherit" role and keeps the panel open, so an admin can
  // add several grantees in one go; the per-row role override is then
  // tuned in the list above. No kind toggle, no separate role select,
  // no add button — the icon distinguishes user from group.
  const grantedUserIds = new Set(existing.filter((g) => g.kind === "user").map((g) => g.userId));
  const grantedGroupIds = new Set(existing.filter((g) => g.kind === "group").map((g) => g.groupId));
  const availUsers = users.filter((u) => !grantedUserIds.has(u.id));
  const availGroups = groups.filter((g) => !grantedGroupIds.has(g.id));
  const nothingToAdd = availUsers.length === 0 && availGroups.length === 0;

  return (
    <div className="border-t border-[var(--border-subtle)] px-3 py-2">
      <Popover>
        <PopoverTrigger
          disabled={pending || nothingToAdd}
          className={cn(
            "inline-flex h-7 items-center gap-1.5 rounded-md border border-[var(--border-subtle)] bg-[var(--bg-primary)] px-2 text-xs text-[var(--text-secondary)]",
            "hover:border-[var(--border-strong)] hover:text-[var(--text-primary)] data-[popup-open]:border-[var(--border-strong)]",
            (pending || nothingToAdd) && "pointer-events-none opacity-40"
          )}
        >
          <UserPlus className="h-3 w-3" />
          {nothingToAdd ? "Everyone has access" : "Give a user access"}
        </PopoverTrigger>
        <PopoverContent
          align="start"
          sideOffset={4}
          className="max-h-72 w-64 gap-0.5 overflow-y-auto rounded-md p-1"
        >
          {availGroups.length > 0 && (
            <div className="px-1.5 pb-0.5 pt-1 text-2xs text-[var(--text-secondary)] font-medium">
              Groups
            </div>
          )}
          {availGroups.map((g) => (
            <button
              key={g.id}
              type="button"
              onClick={() => onAdd({ groupId: g.id, role: "" })}
              disabled={pending}
              className="flex w-full items-center gap-1.5 rounded px-1.5 py-1 text-left text-xs text-[var(--text-secondary)] hover:bg-[var(--bg-tertiary)] hover:text-[var(--text-primary)]"
            >
              <UsersIcon className="h-3 w-3 shrink-0 text-[var(--text-tertiary)]" />
              <span className="truncate font-mono">{g.name}</span>
            </button>
          ))}
          {availUsers.length > 0 && (
            <div className="px-1.5 pb-0.5 pt-1 text-2xs text-[var(--text-secondary)] font-medium">
              Users
            </div>
          )}
          {availUsers.map((u) => (
            <button
              key={u.id}
              type="button"
              onClick={() => onAdd({ userId: u.id, role: "" })}
              disabled={pending}
              className="flex w-full items-center gap-1.5 rounded px-1.5 py-1 text-left text-xs text-[var(--text-secondary)] hover:bg-[var(--bg-tertiary)] hover:text-[var(--text-primary)]"
            >
              <UserIcon className="h-3 w-3 shrink-0 text-[var(--text-tertiary)]" />
              <span className="truncate font-mono">{u.username}</span>
            </button>
          ))}
        </PopoverContent>
      </Popover>
    </div>
  );
}
