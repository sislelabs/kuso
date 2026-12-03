"use client";

import { Suspense, useMemo } from "react";
import { useSearchParams } from "next/navigation";
import { EnvVarsEditor } from "@/components/service/EnvVarsEditor";
import { restartImpactFromEnvs } from "@/components/service/envvars/restartImpact";
import { useEnvironments } from "@/features/projects";
import { Perms, useCanOnProject } from "@/features/auth";
import { useCanChangeService, useServiceEnvFor } from "@/features/services";
import { envGroupName } from "@/lib/env-group";
import { ProductionGateNote } from "@/components/shared/ProductionGateNote";

type PanelProps = {
  project: string;
  service: string;
  // env-group scope from the overlay header (production / staging /
  // preview-pr-N). The editor shows that env's overrides alongside the
  // service-wide list.
  env: string;
};

// ?highlight=<KEY> (command palette / notification deep links) scrolls to
// and flashes that variable. useSearchParams needs a Suspense boundary in
// the static export, so the param is read in a child that falls back to
// rendering the editor without it.
export function ServiceVariablesPanel(props: PanelProps) {
  return (
    <Suspense fallback={<VariablesPanelBody {...props} highlight={null} />}>
      <WithHighlight {...props} />
    </Suspense>
  );
}

function WithHighlight(props: PanelProps) {
  const search = useSearchParams();
  const tab = search?.get("tab");
  // Only honour it for a link aimed at this tab; other tabs reuse
  // ?highlight for their own anchors (e.g. a log line).
  const highlight = !tab || tab === "variables" ? search?.get("highlight") ?? null : null;
  return <VariablesPanelBody {...props} highlight={highlight} />;
}

function VariablesPanelBody({ project, service, env, highlight }: PanelProps & { highlight: string | null }) {
  const envs = useEnvironments(project);
  // Every env-group this service runs in reads the same variable list;
  // only the "<env> only" rows differ.
  const groups = useMemo(() => {
    const names = new Set<string>();
    for (const e of envs.data ?? []) {
      if (e.spec.service === service || e.spec.service === `${project}-${service}`) names.add(envGroupName(e));
    }
    return Array.from(names).sort((a, b) => (a === "production" ? -1 : b === "production" ? 1 : a.localeCompare(b)));
  }, [envs.data, project, service]);
  // The per-environment write resolves the env the server's way, by group
  // label: a preview's CR is named after its PR, not its group.
  const hasOwnEnv = (envs.data ?? []).some(
    (e) => (e.spec.service === service || e.spec.service === `${project}-${service}`) && envGroupName(e) === env,
  );
  // Name the control this person has: the Add menu edits the list, and a
  // role that can't see values gets "Set in <env>" instead (EnvVarsEditor).
  const masked = useServiceEnvFor(project, service, env).data?.masked ?? false;
  const canWrite = useCanChangeService(project, service, Perms.SecretsWrite);
  const canSetHere = useCanOnProject(project, Perms.SecretsWrite, env);
  const how = !hasOwnEnv
    ? undefined
    : !masked && canWrite
      ? `use Add → Only for ${env}, or a variable's menu`
      : masked && canSetHere
        ? `use Set in ${env}`
        : undefined;
  const restartImpact = useMemo(
    () => (envs.data ? restartImpactFromEnvs(envs.data, project, service, envGroupName) : undefined),
    [envs.data, project, service],
  );

  return (
    <>
      <ProductionGateNote project={project} env={env} className="mb-4" />
      {groups.length > 1 && <SharedScopeBanner groups={groups} env={env} how={how} />}
      <EnvVarsEditor
        project={project}
        service={service}
        env={env}
        restartImpact={restartImpact}
        highlight={highlight}
        envOnly={groups.length > 1 && hasOwnEnv}
      />
    </>
  );
}

function listJoin(items: string[]): string {
  if (items.length <= 2) return items.join(" and ");
  return `${items.slice(0, -1).join(", ")} and ${items[items.length - 1]}`;
}

// SharedScopeBanner says out loud that a save here lands in every
// environment, and how to give just one its own value.
function SharedScopeBanner({ groups, env, how }: { groups: string[]; env: string; how?: string }) {
  const shown = groups.length > 4 ? [...groups.slice(0, 3), `${groups.length - 3} more`] : groups;
  return (
    <div className="mb-4 rounded-md border border-[var(--info)]/30 bg-[var(--info-subtle)] px-3 py-2.5 text-[13px] text-[var(--text-primary)]">
      <p>
        <span className="font-medium">Shared by {listJoin(shown)}.</span>{" "}
        <span className="text-[var(--text-secondary)]">Changes here are staged and apply to every environment when you deploy them.</span>
      </p>
      {how && (
        <p className="mt-1 text-xs text-[var(--text-secondary)]">
          To give {env} its own value, {how}. Those carry a badge that says &ldquo;{env} only&rdquo;.
        </p>
      )}
    </div>
  );
}
