"use client";

import { useEffect, useMemo, useState } from "react";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useProductionGate } from "@/features/auth";
import { useProject, useAddons, createEnvGroup, type EnvGroupSummary } from "@/features/projects";
import { friendlyApiError } from "@/features/projects/names";
import { Input } from "@/components/ui/input";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { Plus, Database, Share2, Sparkles, AlertTriangle } from "lucide-react";
import { toast } from "sonner";
import { cn } from "@/lib/utils";
import { envGroupCopiesAddon, isProductionResource } from "@/lib/env-group";
import Link from "next/link";
import { servicePageHref } from "@/components/service/workspace/hrefs";
import { serviceShortName } from "@/lib/utils";
import { envGroupServiceHost, useInstanceDomain } from "@/lib/default-host";
import { ServiceEnvironmentForm } from "./ServiceEnvironmentForm";
import { useFieldErrors } from "@/lib/use-field-errors";
import { FieldError } from "@/components/ui/field-error";
import { webHint } from "@/lib/cliHint";

interface Props {
  project: string;
  open: boolean;
  onClose: () => void;
  onCreated?: (envShortName: string) => void;
  initialName?: string;
}

type AddonPolicy = "fresh" | "shared";

// NewEnvironmentDialog spawns a new project-level environment that
// mirrors every service in the project. Use case: client-review
// links — "I want to send this URL to a client and they can poke it
// without touching production." Each cloned service gets its own
// hostname (<svc>-<env>.project.basedomain) and its own KusoBuild
// lineage; addon data isolation is per-addon-policy.
//
// Model:
//   - Name only. No branch field. Branches are configured per-service
//     after the env exists, in the service settings panel.
//   - Per-addon policy picker:
//       fresh  = new addon pod, fresh PVC, new password (isolated data)
//       shared = cloned services point at production's addon (same data)
//     Default per kind: stateful stores (postgres, mongodb, mysql,
//     clickhouse, meilisearch) → fresh; caches/messaging (redis, nats,
//     memcached) → shared by default since cache contention isn't
//     usually a correctness concern. User overrides any of them.
//
// On success: toast + tip banner ("review env vars in [Variables]").
export function NewEnvironmentDialog({ project, open, onClose, onCreated, initialName = "" }: Props) {
  const proj = useProject(project);
  const instanceDomain = useInstanceDomain();
  // Only production/shared CRs: existing env-group clones are not
  // mirrored again and must not inflate the counts or pickers.
  const services = useMemo(
    () => (proj.data?.services ?? []).filter((s) => isProductionResource(s.metadata.labels)),
    [proj.data?.services],
  );
  const addons = useAddons(project);
  const qc = useQueryClient();

  // "project" mirrors every service (env group); "service" adds an env to
  // one service only.
  const [scope, setScope] = useState<"project" | "service">("project");
  const [name, setName] = useState("");
  const [policy, setPolicy] = useState<Record<string, AddonPolicy>>({});
  const [inheritShared, setInheritShared] = useState(true);
  // Sharing production's addons needs the project admin role (the production rule).
  const productionGate = useProductionGate(project);
  // Set when the server created the env but flagged literals that may
  // still reach production. Shown in-dialog until dismissed — a toast
  // would vanish before anyone reads it.
  const [warned, setWarned] = useState<EnvGroupSummary | null>(null);

  const addonShorts = useMemo(() => {
    const list = addons.data ?? [];
    const out: { short: string; kind: string; copied: boolean }[] = [];
    for (const a of list) {
      if (!isProductionResource(a.metadata.labels)) continue;
      const fqn = a.metadata.name;
      const prefix = project + "-";
      const short = fqn.startsWith(prefix) ? fqn.slice(prefix.length) : fqn;
      out.push({ short, kind: a.spec?.kind ?? "", copied: envGroupCopiesAddon(a, services, project) });
    }
    out.sort((a, b) => a.short.localeCompare(b.short));
    return out;
  }, [addons.data, services, project]);
  const freshCount = addonShorts.filter((a) => a.copied && policy[a.short] === "fresh").length;

  // The form resets only when the dialog opens; an addon refetch while
  // it's open only fills in defaults for addons it hasn't seen.
  useEffect(() => {
    if (!open) return;
    setName(initialName);
    setScope("project");
    setInheritShared(true);
    setWarned(null);
    setPolicy({});
  }, [open, initialName]);

  // Stateful kinds default to fresh, others to shared. Users can flip any
  // of them inline; a caller the server would refuse sharing gets fresh.
  useEffect(() => {
    if (!open) return;
    setPolicy((prev) => {
      const stale = addonShorts.filter((a) => !(a.short in prev) || (productionGate && prev[a.short] === "shared"));
      if (stale.length === 0) return prev;
      const next = { ...prev };
      for (const a of stale) next[a.short] = productionGate ? "fresh" : defaultPolicyForKind(a.kind);
      return next;
    });
  }, [open, addonShorts, productionGate]);

  const create = useMutation({
    mutationFn: () =>
      createEnvGroup(project, {
        name,
        // Drop addons deleted since the dialog opened.
        addonPolicy: Object.fromEntries(addonShorts.filter((a) => a.short in policy).map((a) => [a.short, policy[a.short]])),
        sharedKeys: inheritShared ? "inherit" : "none",
      }),
    onSuccess: (res) => {
      qc.invalidateQueries({ queryKey: ["projects", project] });
      qc.invalidateQueries({ queryKey: ["projects", project, "envs"] });
      qc.invalidateQueries({ queryKey: ["projects", project, "env-groups"] });
      if (res?.warnings && res.warnings.length > 0) {
        setWarned(res);
        return;
      }
      toast.success(
        `Environment "${name}" created. Review variables in each service — addon refs were rewritten where you picked "fresh".`,
        { duration: 8000 },
      );
      onCreated?.(name);
      onClose();
    },
    onError: (e) => toast.error(friendlyApiError(e, "Failed to create environment")),
  });

  const f = useFieldErrors<"name">();
  const submit = () => {
    const ok = f.check({
      name: !name.trim()
        ? "Enter a name"
        : name === "production" || name.startsWith("pr-") || name.startsWith("preview-")
          ? "“production”, “pr-…” and “preview-…” are reserved for environments kuso manages"
          : !/^[a-z0-9](?:[a-z0-9-]{0,30}[a-z0-9])?$/.test(name)
            ? "Use lowercase letters, digits and dashes, at most 32 characters"
            : services.length === 0 && "Add a service to the project first",
    });
    if (ok) create.mutate();
  };

  if (warned) {
    const warnings = warned.warnings ?? [];
    const leftOut = warnings.filter((w) => w.startsWith("addon "));
    const variables = warnings.filter((w) => !w.startsWith("addon "));
    const finish = () => {
      onCreated?.(warned.name);
      onClose();
    };
    return (
      <Dialog open={open} onOpenChange={(next) => !next && finish()}>
        <DialogContent className="flex max-h-[85vh] flex-col gap-0 p-0 sm:max-w-lg">
          <DialogHeader className="gap-0.5 border-b border-[var(--border-subtle)] px-4 py-3 pr-10">
            <DialogTitle className="flex items-center gap-1.5 font-heading">
              <AlertTriangle className="h-4 w-4 text-[var(--warning)]" aria-hidden />
              &ldquo;{warned.name}&rdquo; created{variables.length > 0 ? " — check these variables" : ", with an addon left out"}
            </DialogTitle>
            <DialogDescription className="text-xs text-[var(--text-secondary)]">
              {variables.length > 0
                ? "These variables still name a production host kuso couldn’t map to a clone, or hold production’s secret values. Until you change them, this environment may read from or write to production. Secrets left empty need a value of the environment’s own; only a project admin can copy production’s."
                : "Subscribe a service to the addon first if this environment needs one of its own."}
            </DialogDescription>
          </DialogHeader>
          <div className="flex-1 space-y-3 overflow-y-auto p-4">
            <ul className="space-y-1 rounded-md border border-[var(--warning)]/40 bg-[var(--warning-subtle)] p-3 text-xs text-[var(--text-primary)]">
              {[...variables, ...leftOut].map((w) => (
                <li key={w} className="[overflow-wrap:anywhere]">
                  {webHint(w, warned.name)}
                  {warnedService(w, services.map((s) => serviceShortName(project, s.metadata.name)), warned.name) && (
                    <>
                      {" "}
                      <Link
                        href={servicePageHref(
                          project,
                          warnedService(w, services.map((s) => serviceShortName(project, s.metadata.name)), warned.name) ?? "",
                          { env: warned.name, tab: "variables" },
                        )}
                        onClick={finish}
                        className="font-medium underline underline-offset-2 hover:text-[var(--link)]"
                      >
                        Open variables
                      </Link>
                    </>
                  )}
                </li>
              ))}
            </ul>
            {warned.rewrittenEnvVars && warned.rewrittenEnvVars.length > 0 && (
              <div className="text-xs text-[var(--text-secondary)]">
                <p className="font-medium text-[var(--text-primary)]">Rewritten to point at the clones</p>
                <ul className="mt-1 space-y-0.5 font-mono text-xs">
                  {warned.rewrittenEnvVars.map((r) => (
                    <li key={r} className="[overflow-wrap:anywhere]">
                      {r}
                    </li>
                  ))}
                </ul>
              </div>
            )}
          </div>
          <DialogFooter className="m-0 rounded-b-2xl px-4 py-3">
            <Button size="sm" onClick={finish}>
              {variables.length > 0 ? "I’ll review them" : "Done"}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    );
  }

  return (
    <Dialog
      open={open}
      onOpenChange={(next) => {
        if (!next && !create.isPending) onClose();
      }}
      disablePointerDismissal={create.isPending}
    >
      <DialogContent
        className="flex max-h-[85vh] flex-col gap-0 p-0 sm:max-w-lg"
        showCloseButton={!create.isPending}
      >
            <DialogHeader className="gap-0.5 border-b border-[var(--border-subtle)] px-4 py-3 pr-10">
              <DialogTitle className="font-heading">New environment</DialogTitle>
              <DialogDescription className="text-xs text-[var(--text-tertiary)]">
                {scope === "project"
                  ? "Mirror every service + (optionally) addon under a new name. Send the URL to a client for review without touching production."
                  : "Add a long-lived environment (staging, qa…) to one service, building from its own branch."}
              </DialogDescription>
              <div role="group" aria-label="Environment scope" className="mt-2 inline-flex w-fit items-center gap-0.5 rounded-md border border-[var(--border-subtle)] bg-[var(--bg-primary)] p-0.5 text-xs">
                <PolicyBtn label="Whole project" active={scope === "project"} onClick={() => setScope("project")} />
                <PolicyBtn label="One service" active={scope === "service"} onClick={() => setScope("service")} />
              </div>
            </DialogHeader>

            {scope === "service" ? (
              services.length === 0 ? (
                <p className="p-4 text-xs text-[var(--text-secondary)]">Add a service to the project first.</p>
              ) : (
                <ServiceEnvironmentForm
                  project={project}
                  services={services}
                  onCancel={onClose}
                  onCreated={(env) => {
                    onCreated?.(env);
                    onClose();
                  }}
                />
              )
            ) : (
            <>
            <div className="flex-1 overflow-y-auto">
              <div className="space-y-3 border-b border-[var(--border-subtle)] p-4">
                <Field label="Name" hint="Becomes part of every cloned service's URL" htmlFor="new-env-name">
                  <Input
                    id="new-env-name"
                    value={name}
                    onChange={(e) => setName(e.target.value)}
                    placeholder="staging"
                    className="h-8 font-mono text-xs"
                    spellCheck={false}
                    autoFocus
                    onKeyDown={(e) => {
                      if (e.key === "Enter") submit();
                    }}
                    {...f.field("name", "new-env-name-hint")}
                  />
                  <FieldError {...f.error("name")} />
                </Field>

                <div className="rounded-md border border-[var(--border-subtle)] bg-[var(--bg-secondary)] p-3 text-xs text-[var(--text-secondary)]">
                  <p className="flex items-center gap-1.5 font-medium text-[var(--text-primary)]">
                    <Sparkles className="h-3 w-3 text-[var(--accent)]" />
                    What gets mirrored
                  </p>
                  <ul className="mt-1.5 space-y-0.5 pl-4 text-[var(--text-secondary)]">
                    <li className="list-disc">
                      <span className="font-medium">{services.length}</span>{" "}
                      service{services.length === 1 ? "" : "s"} cloned with all env vars copied
                    </li>
                    <li className="list-disc">
                      Service secrets are copied with production&apos;s values; replace them per
                      service after create
                    </li>
                    <li className="list-disc">
                      Services built from a repo follow production&apos;s branch, so a push there deploys both
                      environments until you pick another branch in the service&apos;s Settings → Source. Image
                      services start on production&apos;s image
                    </li>
                    <li className="list-disc">
                      URLs follow{" "}
                      <span className="font-mono text-xs">
                        {envGroupServiceHost(
                          services[0] ? serviceShortName(project, services[0].metadata.name) : "web",
                          project,
                          name || "staging",
                          proj.data?.project.spec.baseDomain ?? "",
                          instanceDomain,
                        )}
                      </span>
                    </li>
                  </ul>
                </div>
              </div>

              <div className="border-b border-[var(--border-subtle)] p-4">
                <label className="flex cursor-pointer items-start gap-2 text-xs text-[var(--text-secondary)]">
                  <input
                    type="checkbox"
                    className="mt-0.5"
                    checked={inheritShared}
                    onChange={(e) => setInheritShared(e.target.checked)}
                  />
                  <span>
                    <span className="font-medium text-[var(--text-primary)]">
                      Inherit project shared secrets
                    </span>
                    <span className="block">
                      Each clone keeps its service&apos;s shared-secret subscriptions with
                      production&apos;s values (live API keys included). Untick to start the
                      environment without them and set its own.
                    </span>
                  </span>
                </label>
              </div>

              {addonShorts.length > 0 && (
                <div className="space-y-3 border-b border-[var(--border-subtle)] p-4">
                  <div>
                    <p className="text-xs font-medium text-[var(--text-secondary)] first-letter:uppercase">
                      Addons: fresh or shared
                    </p>
                    <p className="mt-1 text-xs text-[var(--text-secondary)]">
                      <strong>Fresh</strong> spins up a new pod with its own data. Cloned services
                      get their env-var refs rewritten to point at it.{" "}
                      <strong>Shared</strong> reuses production&apos;s pod — staging writes
                      affect production data.
                    </p>
                  </div>
                  <ul className="space-y-1.5">
                    {addonShorts.map((a) => (
                      <li
                        key={a.short}
                        className="flex items-center justify-between gap-2 rounded border border-[var(--border-subtle)] bg-[var(--bg-secondary)] px-2 py-1.5"
                      >
                        <div className="flex min-w-0 items-center gap-2">
                          <Database className="h-3.5 w-3.5 shrink-0 text-[var(--text-tertiary)]" />
                          <div className="min-w-0">
                            <div className="truncate font-mono text-xs text-[var(--text-primary)]">
                              {a.short}
                            </div>
                            <div className="text-xs font-medium text-[var(--text-secondary)] first-letter:uppercase">
                              {a.kind}
                            </div>
                            {!a.copied && policy[a.short] === "fresh" && (
                              <div className="text-xs text-[var(--text-secondary)]">Not copied: no service uses it</div>
                            )}
                          </div>
                        </div>
                        <div className="flex shrink-0 items-center gap-1 rounded-md border border-[var(--border-subtle)] bg-[var(--bg-primary)] p-0.5 text-xs">
                          <PolicyBtn
                            label="fresh"
                            active={policy[a.short] === "fresh"}
                            onClick={() =>
                              setPolicy((p) => ({ ...p, [a.short]: "fresh" }))
                            }
                          />
                          <PolicyBtn
                            label="shared"
                            disabled={!!productionGate}
                            title={productionGate ? "Sharing production's addon lets this environment change production's data, which needs the project admin role." : undefined}
                            active={policy[a.short] === "shared"}
                            onClick={() =>
                              setPolicy((p) => ({ ...p, [a.short]: "shared" }))
                            }
                          />
                        </div>
                      </li>
                    ))}
                  </ul>
                  <p className="flex items-start gap-1.5 text-xs text-[var(--text-tertiary)]">
                    <Share2 className="mt-0.5 h-3 w-3 shrink-0" />
                    <span>
                      Tip: caches (redis, nats, memcached) are typically safe to share. Stateful stores (postgres,
                      mongodb, mysql) usually want <span className="font-medium">fresh</span> so a staging migration
                      doesn&apos;t corrupt production.
                    </span>
                  </p>
                </div>
              )}
            </div>

            <DialogFooter className="m-0 items-center justify-between gap-2 rounded-b-2xl px-4 py-3 sm:justify-between">
              <p className="text-xs text-[var(--text-tertiary)]">
                {services.length === 0 ? (
                  "Add a service first"
                ) : (
                  <>
                    Will create {services.length} {services.length === 1 ? "service" : "services"}
                    {freshCount > 0 && ` + ${freshCount} fresh addon${freshCount === 1 ? "" : "s"}`}
                  </>
                )}
              </p>
              <div className="flex items-center gap-2">
                <Button variant="ghost" size="sm" onClick={onClose} disabled={create.isPending}>
                  Cancel
                </Button>
                <Button
                  size="sm"
                  onClick={submit}
                  disabled={create.isPending || !name.trim() || services.length === 0}
                  disabledReason={create.isPending ? undefined : services.length === 0 ? "The project has no services to copy" : "Enter a name"}
                >
                  <Plus className="h-3 w-3" />
                  {create.isPending ? "Mirroring…" : "Create environment"}
                </Button>
              </div>
            </DialogFooter>
            </>
            )}
      </DialogContent>
    </Dialog>
  );
}

// warnedService is the new environment's service a warning ("api-staging:
// 2 secret(s) …", "api: API_URL still points …") is about.
function warnedService(warning: string, shorts: readonly string[], env: string): string | undefined {
  const name = warning.split(":", 1)[0];
  if (shorts.includes(name)) return `${name}-${env}`;
  return shorts.some((s) => `${s}-${env}` === name) ? name : undefined;
}

function PolicyBtn({
  label,
  active,
  onClick,
  disabled,
  title,
}: {
  label: string;
  active: boolean;
  onClick: () => void;
  disabled?: boolean;
  title?: string;
}) {
  return (
    <button
      type="button"
      onClick={onClick}
      disabled={disabled}
      title={title}
      className={cn(
        "rounded px-2 py-1 transition-colors disabled:cursor-not-allowed disabled:opacity-50",
        active
          ? "bg-[var(--bg-tertiary)] text-[var(--text-primary)]"
          : "text-[var(--text-tertiary)] hover:text-[var(--text-primary)]",
      )}
    >
      {label}
    </button>
  );
}

function defaultPolicyForKind(kind: string): AddonPolicy {
  // Stateful stores → fresh by default. Caches / message brokers
  // → shared by default. Users can always override per-addon.
  switch (kind.toLowerCase()) {
    case "postgres":
    case "mysql":
    case "mongodb":
    case "clickhouse":
    case "meilisearch":
    case "elasticsearch":
    case "cockroachdb":
    case "couchdb":
    case "s3":
      return "fresh";
    case "redis":
    case "memcached":
    case "nats":
    case "rabbitmq":
    case "kafka":
    case "mailpit":
      return "shared";
    default:
      return "fresh";
  }
}

function Field({
  label,
  hint,
  htmlFor,
  children,
}: {
  label: string;
  hint?: string;
  htmlFor: string;
  children: React.ReactNode;
}) {
  return (
    <div className="space-y-1">
      <label
        htmlFor={htmlFor}
        className="block text-xs font-medium text-[var(--text-secondary)] first-letter:uppercase"
      >
        {label}
      </label>
      {children}
      {hint && <div id={`${htmlFor}-hint`} className="text-xs text-[var(--text-tertiary)]">{hint}</div>}
    </div>
  );
}
