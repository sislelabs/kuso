"use client";

import { Select } from "@/components/ui/select";
import { useEnvGroups } from "@/features/projects";
import { envLimitLabel, envLimitOptions, parseEnvLimit } from "@/features/users";

// EnvLimitSelect limits a project grant to one environment, or to all but
// production. A limit to several (set with the CLI) stays selectable.
export function EnvLimitSelect({
  project,
  value,
  onChange,
  label,
  className,
}: {
  project: string;
  value: readonly string[];
  onChange: (next: string[]) => void;
  label: string;
  className?: string;
}) {
  const groups = useEnvGroups(project);
  const options = envLimitOptions((groups.data ?? []).map((g) => g.name), value);
  return (
    <Select
      size="sm"
      aria-label={label}
      value={value.join(",")}
      onChange={(e) => onChange(parseEnvLimit(e.target.value))}
      wrapperClassName={className}
    >
      {options.map((o) => (
        <option key={o.join(",")} value={o.join(",")}>
          {envLimitLabel(o)}
        </option>
      ))}
    </Select>
  );
}
