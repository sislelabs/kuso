"use client";

import { Badge } from "@/components/ui/badge";
import { useProjects, useProjectsSummary } from "@/features/projects";
import {
  FULL_SCOPE,
  NON_PRODUCTION,
  scopeLabel,
  type TokenAccess,
  type TokenScope,
  type TokenScopeFields as Fields,
} from "@/features/profile/token-scope";
import { envGroupLabel } from "@/lib/env-group";
import { cn } from "@/lib/utils";
import { SettingsField } from "./SettingsSection";

const ACCESS: { id: TokenAccess; label: string; hint: string }[] = [
  { id: "read", label: "Read", hint: "Status, builds, logs and metrics. No changes or secrets, and no env values unless you tick the box below." },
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
  const summary = useProjectsSummary();
  const found = (summary.data ?? [])
    .filter((i) => value.projects.length === 0 || value.projects.includes(i.project.metadata.name))
    .flatMap((i) => i.environments.map(envGroupLabel))
    .filter((n) => n !== undefined && n !== "" && n !== "production");
  // A picked environment stays listed when its project is unpicked, so it
  // can be unpicked too.
  const envNames = [...new Set([...found, ...value.environments])]
    .filter((n): n is string => n !== undefined && n !== NON_PRODUCTION)
    .sort();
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
        {value.access === "read" && (
          <div className="mt-3 flex items-start gap-2">
            <input
              id={`${idPrefix}-data`}
              type="checkbox"
              checked={value.data === true}
              onChange={(e) => onChange({ ...value, data: e.target.checked })}
              aria-describedby={`${idPrefix}-data-hint`}
              className="mt-0.5 h-4 w-4 shrink-0 accent-[var(--accent)]"
            />
            <span>
              <label htmlFor={`${idPrefix}-data`} className="block text-sm text-[var(--text-primary)]">
                Also read databases and plain variable values
              </label>
              <span id={`${idPrefix}-data-hint`} className="mt-0.5 block text-xs text-[var(--text-secondary)]">
                Read-only SQL and non-secret values, in projects where the owner is an admin.
              </span>
            </span>
          </div>
        )}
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
        <CheckList
          idPrefix={`${idPrefix}-project`}
          names={names}
          checked={value.projects}
          onToggle={(projects) => onChange({ ...value, projects })}
        />
      </SettingsField>
      <SettingsField
        label="Environments"
        hint={
          value.environments.length === 0
            ? "None picked: every environment, production included."
            : "Anything that could change production is refused: service settings, domains, addons, the shell, and builds of a branch production deploys."
        }
        error={summary.isError ? "Couldn't load environments." : undefined}
      >
        <CheckList
          idPrefix={`${idPrefix}-env`}
          names={[NON_PRODUCTION, ...envNames]}
          checked={value.environments}
          onToggle={(environments) =>
            onChange({
              ...value,
              environments: environments.includes(NON_PRODUCTION) ? [NON_PRODUCTION] : environments,
            })
          }
        />
      </SettingsField>
    </>
  );
}

function CheckList({
  idPrefix,
  names,
  checked,
  onToggle,
}: {
  idPrefix: string;
  names: string[];
  checked: string[];
  onToggle: (names: string[]) => void;
}) {
  if (names.length === 0) return null;
  return (
    <ul className="flex max-h-40 flex-wrap gap-x-4 gap-y-1.5 overflow-y-auto">
      {names.map((name) => {
        const id = `${idPrefix}-${name}`;
        return (
          <li key={name} className="flex items-center gap-2">
            <input
              id={id}
              type="checkbox"
              checked={checked.includes(name)}
              onChange={(e) =>
                onToggle(e.target.checked ? [...checked, name] : checked.filter((n) => n !== name))
              }
              className="h-4 w-4 accent-[var(--accent)]"
            />
            <label htmlFor={id} className="font-mono text-[13px] text-[var(--text-primary)]">
              {name}
            </label>
          </li>
        );
      })}
    </ul>
  );
}

export function TokenScopeChip({ token }: { token: Fields }) {
  const projects = token.projects ?? [];
  const environments = token.environments ?? [];
  const full = (token.access ?? FULL_SCOPE.access) === "full" && projects.length === 0 && environments.length === 0;
  return (
    <Badge variant={full ? "neutral" : "info"} title={[...projects, ...environments].join(", ") || undefined}>
      {scopeLabel(token)}
    </Badge>
  );
}
