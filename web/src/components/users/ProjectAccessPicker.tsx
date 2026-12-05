"use client";

import { useId } from "react";
import { Select } from "@/components/ui/select";
import { Skeleton } from "@/components/ui/skeleton";
import { useProjects } from "@/features/projects";
import type { ProjectGrantDraft } from "@/features/users";
import { EnvLimitSelect } from "./EnvLimitSelect";

const ROLES: readonly { value: ProjectGrantDraft["role"]; label: string }[] = [
  { value: "viewer", label: "Viewer" },
  { value: "editor", label: "Editor" },
  { value: "admin", label: "Admin" },
  { value: "", label: "Their instance role (Viewer if none)" },
];

// newProjectGrant is the grant a ticked project starts with.
export function newProjectGrant(project: string, role: ProjectGrantDraft["role"]): ProjectGrantDraft {
  return { project, role, environments: [] };
}

// ProjectAccessPicker chooses the projects a new person can open. A role or
// a group without project grants opens none, so this is what keeps an invite
// from ending on the "no access" page.
export function ProjectAccessPicker({
  value,
  onChange,
  emptyNote,
  defaultRole = "viewer",
}: {
  value: readonly ProjectGrantDraft[];
  onChange: (next: ProjectGrantDraft[]) => void;
  // Said when nothing is picked; undefined when the person has access anyway.
  emptyNote?: string;
  // The role a ticked project starts with. An invite that also picks an
  // instance role passes "", so the project follows it whichever is set first.
  defaultRole?: ProjectGrantDraft["role"];
}) {
  const projects = useProjects();
  const id = useId();
  const picked = new Map(value.map((g) => [g.project, g]));
  const names = (projects.data ?? []).map((p) => p.metadata.name).sort();
  const set = (project: string, next: ProjectGrantDraft | null) =>
    onChange(
      names.flatMap((n) => {
        const g = n === project ? next : (picked.get(n) ?? null);
        return g === null ? [] : [g];
      }),
    );
  return (
    <fieldset className="space-y-1.5">
      <legend className="text-sm font-medium text-[var(--text-primary)]">Projects</legend>
      <p className="text-xs leading-relaxed text-[var(--text-secondary)]">
        What they can open. Groups can add more; a role alone opens no project unless it&apos;s Admin.
      </p>
      {projects.isPending ? (
        <Skeleton className="h-20 rounded-md" />
      ) : names.length === 0 ? (
        <p className="text-xs text-[var(--text-tertiary)]">
          {projects.isError ? "Couldn't load the projects. You can grant access later in a project's settings." : "No projects yet."}
        </p>
      ) : (
        <ul className="max-h-48 divide-y divide-[var(--border-subtle)] overflow-y-auto rounded-md border border-[var(--border-subtle)]">
          {names.map((n) => {
            const grant = picked.get(n);
            return (
              <li key={n} className="flex min-h-10 flex-wrap items-center gap-2 px-3 py-1">
                <input
                  id={`${id}-${n}`}
                  type="checkbox"
                  checked={grant !== undefined}
                  onChange={(e) => set(n, e.target.checked ? newProjectGrant(n, defaultRole) : null)}
                  className="size-4 shrink-0 accent-[var(--accent)]"
                />
                <label htmlFor={`${id}-${n}`} className="min-w-0 flex-1 basis-40 cursor-pointer truncate text-sm text-[var(--text-primary)]">
                  {n}
                </label>
                {grant !== undefined && (
                  <>
                    <Select
                      size="sm"
                      wrapperClassName="w-56"
                      aria-label={`Role in ${n}`}
                      value={grant.role}
                      onChange={(e) =>
                        set(n, { ...grant, role: ROLES.find((r) => r.value === e.target.value)?.value ?? "viewer" })
                      }
                    >
                      {ROLES.map((r) => (
                        <option key={r.value} value={r.value}>
                          {r.label}
                        </option>
                      ))}
                    </Select>
                    <EnvLimitSelect
                      project={n}
                      className="w-40"
                      label={`Environments in ${n}`}
                      value={grant.environments}
                      onChange={(environments) => set(n, { ...grant, environments })}
                    />
                  </>
                )}
              </li>
            );
          })}
        </ul>
      )}
      {emptyNote && value.length === 0 && (
        <p className="text-xs text-[var(--warning)]" role="status">
          {emptyNote}
        </p>
      )}
    </fieldset>
  );
}
