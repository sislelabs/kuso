"use client";

import { useId } from "react";
import { Select } from "@/components/ui/select";
import { Skeleton } from "@/components/ui/skeleton";
import { useProjects } from "@/features/projects";
import type { ProjectGrantDraft } from "@/features/users";

const ROLES: readonly { value: ProjectGrantDraft["role"]; label: string }[] = [
  { value: "viewer", label: "Viewer" },
  { value: "editor", label: "Editor" },
  { value: "admin", label: "Admin" },
  { value: "", label: "Their instance role" },
];

// ProjectAccessPicker chooses the projects a new person can open. A role or
// a group without project grants opens none, so this is what keeps an invite
// from ending on the "no access" page.
export function ProjectAccessPicker({
  value,
  onChange,
  emptyNote,
}: {
  value: readonly ProjectGrantDraft[];
  onChange: (next: ProjectGrantDraft[]) => void;
  // Said when nothing is picked; undefined when the person has access anyway.
  emptyNote?: string;
}) {
  const projects = useProjects();
  const id = useId();
  const picked = new Map(value.map((g) => [g.project, g.role]));
  const names = (projects.data ?? []).map((p) => p.metadata.name).sort();
  const set = (project: string, role: ProjectGrantDraft["role"] | null) =>
    onChange(
      names.flatMap((n) => {
        const r = n === project ? role : (picked.get(n) ?? null);
        return r === null ? [] : [{ project: n, role: r }];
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
            const role = picked.get(n);
            return (
              <li key={n} className="flex min-h-10 items-center gap-2 px-3 py-1">
                <input
                  id={`${id}-${n}`}
                  type="checkbox"
                  checked={role !== undefined}
                  onChange={(e) => set(n, e.target.checked ? "viewer" : null)}
                  className="size-4 shrink-0 accent-[var(--accent)]"
                />
                <label htmlFor={`${id}-${n}`} className="min-w-0 flex-1 cursor-pointer truncate text-sm text-[var(--text-primary)]">
                  {n}
                </label>
                {role !== undefined && (
                  <Select
                    size="sm"
                    wrapperClassName="w-36"
                    aria-label={`Role in ${n}`}
                    value={role}
                    onChange={(e) => set(n, ROLES.find((r) => r.value === e.target.value)?.value ?? "viewer")}
                  >
                    {ROLES.map((r) => (
                      <option key={r.value} value={r.value}>
                        {r.label}
                      </option>
                    ))}
                  </Select>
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
