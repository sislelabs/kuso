"use client";

import { Badge } from "@/components/ui/badge";
import { useProjects } from "@/features/projects";
import {
  FULL_SCOPE,
  scopeLabel,
  type TokenAccess,
  type TokenScope,
  type TokenScopeFields as Fields,
} from "@/features/profile/token-scope";
import { cn } from "@/lib/utils";
import { SettingsField } from "./SettingsSection";

const ACCESS: { id: TokenAccess; label: string; hint: string }[] = [
  { id: "read", label: "Read", hint: "Status, builds, logs and metrics. No env values, secrets or changes." },
  { id: "deploy", label: "Deploy", hint: "Read, plus build, cancel, restart and roll back. Good for CI." },
  { id: "full", label: "Full access", hint: "Everything the token's owner can do." },
];

export function TokenScopeFields({
  idPrefix,
  value,
  onChange,
}: {
  idPrefix: string;
  value: TokenScope;
  onChange: (s: TokenScope) => void;
}) {
  const projects = useProjects();
  const names = (projects.data ?? []).map((p) => p.metadata.name).sort();
  return (
    <>
      <SettingsField label="Access" hint="A token never gets more than its owner currently has.">
        <div className="space-y-2" role="radiogroup" aria-label="Access">
          {ACCESS.map((a) => (
            <label
              key={a.id}
              className={cn(
                "flex cursor-pointer items-start gap-3 rounded-sm border px-3 py-2.5",
                value.access === a.id
                  ? "border-[var(--border-strong)] bg-[var(--bg-primary)]"
                  : "border-[var(--border-subtle)]",
              )}
            >
              <input
                type="radio"
                name={`${idPrefix}-access`}
                value={a.id}
                checked={value.access === a.id}
                onChange={() => onChange({ ...value, access: a.id })}
                className="mt-1 size-3.5 shrink-0 accent-[var(--accent)]"
              />
              <span>
                <span className="block text-sm font-medium text-[var(--text-primary)]">{a.label}</span>
                <span className="mt-0.5 block text-xs text-[var(--text-secondary)]">{a.hint}</span>
              </span>
            </label>
          ))}
        </div>
      </SettingsField>
      <SettingsField
        label="Projects"
        hint={
          value.projects.length === 0
            ? "None picked: every project the owner can reach."
            : "The token is refused everywhere else, instance settings included."
        }
        error={projects.isError ? "Couldn't load projects." : undefined}
      >
        {names.length > 0 && (
          <ul className="flex max-h-40 flex-wrap gap-x-4 gap-y-1.5 overflow-y-auto">
            {names.map((name) => {
              const id = `${idPrefix}-project-${name}`;
              return (
                <li key={name} className="flex items-center gap-2">
                  <input
                    id={id}
                    type="checkbox"
                    checked={value.projects.includes(name)}
                    onChange={(e) =>
                      onChange({
                        ...value,
                        projects: e.target.checked
                          ? [...value.projects, name]
                          : value.projects.filter((p) => p !== name),
                      })
                    }
                    className="size-4 shrink-0 accent-[var(--accent)]"
                  />
                  <label htmlFor={id} className="font-mono text-[13px] text-[var(--text-primary)]">
                    {name}
                  </label>
                </li>
              );
            })}
          </ul>
        )}
      </SettingsField>
    </>
  );
}

export function TokenScopeChip({ token }: { token: Fields }) {
  const projects = token.projects ?? [];
  const full = (token.access ?? FULL_SCOPE.access) === "full" && projects.length === 0;
  return (
    <Badge variant={full ? "neutral" : "info"} title={projects.length > 0 ? projects.join(", ") : undefined}>
      {scopeLabel(token)}
    </Badge>
  );
}
