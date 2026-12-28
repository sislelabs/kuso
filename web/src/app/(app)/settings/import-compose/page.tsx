"use client";

import { SettingsPage } from "@/components/settings/SettingsPage";
import { SettingsField, SettingsNotice, SettingsSection } from "@/components/settings/SettingsSection";
import { useState, useRef } from "react";
import Link from "next/link";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { api, ApiError } from "@/lib/api-client";
import {
  applyConfig,
  projectQueryKey,
  projectsQueryKey,
  projectsSummaryQueryKey,
  type ConfigStepError,
} from "@/features/projects";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { CheckCircle2, AlertTriangle, Database, Package, Ban } from "lucide-react";
import { useCan, Perms } from "@/features/auth";
import { toastError } from "@/lib/errors";
import { useUnsavedGuard } from "@/lib/unsaved-guard";
import { composeApplyBlocked } from "./gates";

// docker-compose import wizard — convert-preview, then apply.
//
// Step 1: paste or upload a docker-compose.yml + name the target kuso
// project. POST /api/import/compose runs the converter server-side and
// returns the generated kuso.yaml plus a per-decision report. Nothing
// is written.
//
// Step 2: review the report (datastores → addons, image/build → service,
// flagged gaps), then Apply — which feeds the generated kuso.yaml back
// through the existing POST /api/projects/{p}/apply config-as-code path.
// The converter is the same code the `kuso import compose` CLI uses, so
// CLI and UI can never disagree.

type NoteAction = "service" | "addon" | "flag" | "skip";

interface Note {
  action: NoteAction;
  service: string;
  detail: string;
}

interface ComposeResponse {
  project: string;
  yaml: string;
  notes: Note[];
  flagged: boolean;
  // env_file paths whose values were never read. Services would deploy
  // without them, so Apply is blocked until the user opts in.
  unresolvedEnvFiles?: string[];
  // "<service>: <what>" values that depend on the compose host's
  // environment (${VAR} with no default, bare `- KEY`). They'd deploy as
  // literal text or empty.
  unresolvedVars?: string[];
}

const ACTION_META: Record<NoteAction, { label: string; cls: string; icon: React.ReactNode }> = {
  service: { label: "service", cls: "text-[var(--success)]", icon: <CheckCircle2 className="h-3 w-3" /> },
  addon: { label: "addon", cls: "text-[var(--info)]", icon: <Database className="h-3 w-3" /> },
  flag: { label: "flag", cls: "text-[var(--warning)]", icon: <AlertTriangle className="h-3 w-3" /> },
  skip: { label: "skip", cls: "text-[var(--text-tertiary)]", icon: <Ban className="h-3 w-3" /> },
};

export default function ImportComposePage() {
  const qc = useQueryClient();
  const isAdmin = useCan(Perms.SettingsAdmin);
  const [project, setProject] = useState("");
  const [composeText, setComposeText] = useState("");
  // The compose text whose import was applied.
  const [appliedText, setAppliedText] = useState<string | null>(null);
  // Set when POST /api/projects 409s: the user must pick another name
  // or explicitly opt into importing into the existing project.
  const [nameTaken, setNameTaken] = useState<string | null>(null);
  const [stepErrors, setStepErrors] = useState<ConfigStepError[]>([]);
  const fileRef = useRef<HTMLInputElement>(null);
  // No draft: a compose file often holds passwords.
  useUnsavedGuard("import-compose", !!composeText.trim() && composeText !== appliedText, {
    label: "Compose import",
    onDiscard: () => editCompose(""),
  });

  const preview = useMutation<ComposeResponse, Error>({
    mutationFn: () =>
      api<ComposeResponse>("/api/import/compose", {
        method: "POST",
        body: { project, compose: composeText },
      }),
    onSuccess: () => {
      setAppliedText(null);
      setNameTaken(null);
      setStepErrors([]);
    },
    onError: (err) => toastError(err, "Couldn't read the compose file"),
  });

  // Apply feeds the generated YAML to the config-as-code endpoint.
  // /apply answers 200 even when individual steps fail, so the per-step
  // errors are the real outcome. Resolves "conflict" when the project
  // name is taken and the caller hasn't opted into merging.
  const apply = useMutation<"applied" | "conflict", Error, { project: string; yaml: string; source: string; merge: boolean }>({
    meta: { skipGlobalErrorToast: true },
    mutationFn: async ({ project: proj, yaml, merge }) => {
      // spec.Apply creates services/addons/crons but not the project
      // itself — ensure it exists first.
      try {
        await api("/api/projects", { method: "POST", body: { name: proj } });
      } catch (e) {
        if (!(e instanceof ApiError && e.status === 409)) throw e;
        if (!merge) {
          setNameTaken(proj);
          return "conflict";
        }
      }
      setNameTaken(null);
      const res = await applyConfig(proj, yaml, false);
      setStepErrors(res.errors ?? []);
      return "applied";
    },
    onSuccess: (outcome, { project: proj, source }) => {
      if (outcome === "conflict") return;
      setAppliedText(source);
      void qc.invalidateQueries({ queryKey: projectsQueryKey, exact: true });
      void qc.invalidateQueries({ queryKey: projectsSummaryQueryKey, exact: true });
      void qc.invalidateQueries({ queryKey: projectQueryKey(proj) });
    },
    onError: (err) => toastError(err, "Compose import failed"),
  });

  // A preview is of one name and one file: after an edit, Apply would
  // create what the page no longer shows.
  function editProject(name: string) {
    setProject(name);
    dropPreview();
  }
  function editCompose(text: string) {
    setComposeText(text);
    dropPreview();
  }
  function dropPreview() {
    preview.reset();
    setNameTaken(null);
    setStepErrors([]);
  }

  function onFile(e: React.ChangeEvent<HTMLInputElement>) {
    const file = e.target.files?.[0];
    if (!file) return;
    file.text().then((t) => {
      editCompose(t);
      // Default the project name from the file's directory-ish name.
      if (!project) {
        const base = file.name.replace(/\.(ya?ml)$/i, "");
        if (base && base !== "docker-compose" && base !== "compose") editProject(base);
      }
    });
  }

  if (!isAdmin) {
    return (
      <SettingsPage title="Import docker-compose">
        <SettingsNotice tone="neutral">The docker-compose import is admin-only. Ask a team admin to run it for you.</SettingsNotice>
      </SettingsPage>
    );
  }

  return (
    <SettingsPage
      title="Import docker-compose"
      description={
        <>
          Convert a <code className="font-mono text-xs">docker-compose.yml</code> into a kuso project. Datastores
          (postgres, redis, …) become managed addons; app services become build or image services. Preview is
          read-only: nothing is created until you apply.
        </>
      }
    >
      <form
        onSubmit={(e) => {
          e.preventDefault();
          preview.mutate();
        }}
      >
        <SettingsSection
          title="Compose file"
          footerHint="Preview converts the file without creating anything."
          footer={
            <Button type="submit" size="sm" disabled={preview.isPending || !composeText.trim()} disabledReason={preview.isPending ? undefined : "Paste or upload a compose file first"}>
              {preview.isPending ? "Converting…" : "Preview import"}
            </Button>
          }
        >
          <SettingsField label="Project name" htmlFor="compose-project">
            <Input
              id="compose-project"
              value={project}
              onChange={(e) => editProject(e.target.value)}
              disabled={apply.isPending}
              placeholder="e.g. my-app"
              className="font-mono"
              required
            />
          </SettingsField>
          <SettingsField
            label="docker-compose.yml"
            hint="Paste the file or upload it."
            htmlFor="compose-yaml"
            aside={
              <Button type="button" size="xs" variant="outline" disabled={apply.isPending} onClick={() => fileRef.current?.click()}>
                Upload file
              </Button>
            }
          >
            <input ref={fileRef} type="file" accept=".yml,.yaml" className="hidden" onChange={onFile} />
            <textarea
              id="compose-yaml"
              value={composeText}
              onChange={(e) => editCompose(e.target.value)}
              disabled={apply.isPending}
              placeholder="services:&#10;  web:&#10;    build: .&#10;    ports: [&quot;80:3000&quot;]&#10;  db:&#10;    image: postgres:16"
              className="h-48 w-full resize-y rounded-sm border bg-input p-3 font-mono text-xs outline-none focus-visible:border-ring focus-visible:ring-3 focus-visible:ring-ring/50"
              required
            />
          </SettingsField>
          {preview.isError && <SettingsNotice tone="error">{preview.error.message}</SettingsNotice>}
        </SettingsSection>
      </form>

      {preview.data && (
        <ResultView
          key={preview.data.yaml}
          data={preview.data}
          applied={appliedText !== null}
          applyPending={apply.isPending}
          nameTaken={nameTaken}
          stepErrors={stepErrors}
          onApply={(merge) => apply.mutate({ project: preview.data!.project, yaml: preview.data!.yaml, source: composeText, merge })}
        />
      )}
    </SettingsPage>
  );
}

function ResultView({
  data,
  applied,
  applyPending,
  nameTaken,
  stepErrors,
  onApply,
}: {
  data: ComposeResponse;
  applied: boolean;
  applyPending: boolean;
  nameTaken: string | null;
  stepErrors: ConfigStepError[];
  onApply: (merge: boolean) => void;
}) {
  const serviceCount = data.notes.filter((n) => n.action === "service" && n.detail.includes("→ runtime")).length;
  const addonCount = data.notes.filter((n) => n.action === "addon" && n.detail.includes("→ addon")).length;
  const grouped = groupByService(data.notes);
  const missingEnvFiles = data.unresolvedEnvFiles ?? [];
  const unresolvedVars = data.unresolvedVars ?? [];
  const [allowMissing, setAllowMissing] = useState(false);
  const [allowUnresolved, setAllowUnresolved] = useState(false);
  const [allowEmptyAddons, setAllowEmptyAddons] = useState(false);
  const applyBlocked = composeApplyBlocked(
    { missingEnvFiles: missingEnvFiles.length, unresolvedVars: unresolvedVars.length, emptyAddons: addonCount },
    { allowMissingEnvFiles: allowMissing, allowUnresolvedVars: allowUnresolved, allowEmptyAddons },
  );

  return (
    <section className="mt-6 space-y-4">
      <header className="flex flex-wrap items-center gap-3 text-xs">
        <StatChip icon={<Package className="h-3 w-3" />} label="services" value={serviceCount} />
        <StatChip icon={<Database className="h-3 w-3" />} label="addons" value={addonCount} />
        <span className="ml-auto text-xs text-[var(--text-secondary)]">
          project <span className="text-[var(--text-secondary)]">{data.project}</span>
        </span>
      </header>

      {data.flagged && (
        <p className="flex items-start gap-2 rounded-md border border-[var(--warning)]/40 bg-[var(--warning-subtle)] p-2 text-xs text-[var(--warning)]">
          <AlertTriangle className="mt-0.5 h-3.5 w-3.5 shrink-0" />
          <span>
            Some services need attention before they&apos;ll deploy (⚠ rows below) —
            most often a build service that needs its <code className="font-mono">repo:</code> set.
            You can still apply now and fill those in afterward.
          </span>
        </p>
      )}

      {missingEnvFiles.length > 0 && (
        <div
          role="alert"
          className="space-y-2 rounded-md border border-[var(--warning)]/40 bg-[var(--warning-subtle)] p-2 text-xs text-[var(--warning)]"
        >
          <p className="flex items-start gap-2">
            <AlertTriangle className="mt-0.5 h-3.5 w-3.5 shrink-0" />
            <span>
              These <code className="font-mono">env_file</code>s weren&apos;t read, so the services
              that use them would deploy without those variables. Set them as env vars after
              importing.
            </span>
          </p>
          <ul className="ml-5 list-disc font-mono text-xs">
            {missingEnvFiles.map((f) => (
              <li key={f}>{f}</li>
            ))}
          </ul>
          <label className="ml-5 flex items-center gap-2 text-[var(--text-secondary)]">
            <input
              type="checkbox"
              checked={allowMissing}
              onChange={(e) => setAllowMissing(e.target.checked)}
            />
            Apply without these env files
          </label>
        </div>
      )}

      {unresolvedVars.length > 0 && (
        <div
          role="alert"
          className="space-y-2 rounded-md border border-[var(--warning)]/40 bg-[var(--warning-subtle)] p-2 text-xs text-[var(--warning)]"
        >
          <p className="flex items-start gap-2">
            <AlertTriangle className="mt-0.5 h-3.5 w-3.5 shrink-0" />
            <span>
              These values come from the compose host&apos;s environment, so they&apos;d deploy as literal{" "}
              <code className="font-mono">{"${VAR}"}</code> text or empty. Set them as env vars after importing.
            </span>
          </p>
          <ul className="ml-5 list-disc font-mono text-xs">
            {unresolvedVars.map((v) => (
              <li key={v}>{v}</li>
            ))}
          </ul>
          <label className="ml-5 flex items-center gap-2 text-[var(--text-secondary)]">
            <input type="checkbox" checked={allowUnresolved} onChange={(e) => setAllowUnresolved(e.target.checked)} />
            Apply with these values unset
          </label>
        </div>
      )}

      {addonCount > 0 && (
        <div
          role="alert"
          className="space-y-2 rounded-md border border-[var(--warning)]/40 bg-[var(--warning-subtle)] p-2 text-xs text-[var(--warning)]"
        >
          <p className="flex items-start gap-2">
            <AlertTriangle className="mt-0.5 h-3.5 w-3.5 shrink-0" />
            <span>
              The {addonCount === 1 ? "addon starts" : `${addonCount} addons start`} empty. Volumes, data, users and
              init scripts aren&apos;t migrated: plan a dump and restore.
            </span>
          </p>
          <label className="ml-5 flex items-center gap-2 text-[var(--text-secondary)]">
            <input type="checkbox" checked={allowEmptyAddons} onChange={(e) => setAllowEmptyAddons(e.target.checked)} />
            Create {addonCount === 1 ? "it" : "them"} empty
          </label>
        </div>
      )}

      <div className="space-y-3">
        {grouped.map(([svc, notes]) => (
          <div key={svc} className="rounded-md border border-[var(--border-subtle)] bg-[var(--bg-secondary)] p-3">
            <h3 className="mb-2 font-mono text-xs font-medium text-[var(--text-primary)]">
              {svc === "" ? "(file)" : svc}
            </h3>
            <ul className="space-y-1">
              {notes.map((n, i) => {
                const m = ACTION_META[n.action];
                return (
                  <li key={i} className="flex items-start gap-2 text-xs">
                    <span className={`mt-0.5 flex shrink-0 items-center gap-1 ${m.cls}`}>
                      {m.icon}
                      <span className="font-mono text-xs">{m.label}</span>
                    </span>
                    <span className="text-[var(--text-secondary)]">{n.detail}</span>
                  </li>
                );
              })}
            </ul>
          </div>
        ))}
      </div>

      <details className="rounded-md border border-[var(--border-subtle)] bg-[var(--bg-secondary)] p-3">
        <summary className="cursor-pointer text-sm font-medium text-[var(--text-secondary)] hover:text-[var(--text-primary)]">
          Generated kuso.yaml
        </summary>
        <pre tabIndex={0} role="region" aria-label="Generated kuso.yaml" className="mt-2 overflow-x-auto rounded-md bg-[var(--bg-primary)] p-3 font-mono text-xs text-[var(--text-secondary)]">
          {data.yaml}
        </pre>
      </details>

      {nameTaken && (
        <div
          role="alert"
          className="flex flex-wrap items-center gap-2 rounded-md border border-[var(--warning)]/40 bg-[var(--warning-subtle)] p-2 text-xs text-[var(--warning)]"
        >
          <AlertTriangle className="h-3.5 w-3.5 shrink-0" />
          <span className="flex-1">
            Project <span className="font-mono">{nameTaken}</span> already exists. Pick another
            name and preview again, or import into it.
          </span>
          <Button
            size="sm"
            variant="outline"
            onClick={() => onApply(true)}
            disabled={applyPending || applyBlocked}
          >
            Import into {nameTaken}
          </Button>
        </div>
      )}

      {applied && stepErrors.length > 0 && (
        <div
          role="alert"
          className="rounded-md border border-[var(--error)]/40 bg-[var(--error-subtle)] p-3 text-xs"
        >
          <p className="mb-2 font-medium text-[var(--error)]">
            {stepErrors.length} step{stepErrors.length === 1 ? "" : "s"} failed
          </p>
          <ul className="space-y-1">
            {stepErrors.map((e, i) => (
              <li key={i} className="flex gap-2">
                <span className="shrink-0 font-mono text-xs text-[var(--text-secondary)]">
                  {e.op} {e.resource}
                </span>
                <span className="text-[var(--error)]">{e.message}</span>
              </li>
            ))}
          </ul>
        </div>
      )}

      <div className="flex items-center justify-end gap-3">
        {applied && (
          <span
            className={`flex items-center gap-1 text-xs ${stepErrors.length > 0 ? "text-[var(--warning)]" : "text-[var(--success)]"}`}
          >
            {stepErrors.length > 0 ? (
              <AlertTriangle className="h-3.5 w-3.5" />
            ) : (
              <CheckCircle2 className="h-3.5 w-3.5" />
            )}
            {stepErrors.length > 0 ? "partly applied" : "applied"}
          </span>
        )}
        {applied && (
          <Link
            href={`/projects/${encodeURIComponent(data.project)}`}
            className="text-xs text-[var(--text-secondary)] underline-offset-2 hover:underline"
          >
            Open project
          </Link>
        )}
        <Button size="sm" onClick={() => onApply(false)} disabled={applyPending || applied || applyBlocked}>
          {applyPending ? "Applying…" : applied ? "Applied" : "Apply to kuso"}
        </Button>
      </div>
    </section>
  );
}

function groupByService(notes: Note[]): [string, Note[]][] {
  const map = new Map<string, Note[]>();
  for (const n of notes) {
    const arr = map.get(n.service) ?? [];
    arr.push(n);
    map.set(n.service, arr);
  }
  return Array.from(map.entries()).sort(([a], [b]) => {
    if (a === "") return -1;
    if (b === "") return 1;
    return a.localeCompare(b);
  });
}

function StatChip({ icon, label, value }: { icon: React.ReactNode; label: string; value: number }) {
  return (
    <span className="flex items-center gap-1.5 rounded-md border border-[var(--border-subtle)] bg-[var(--bg-secondary)] px-2 py-1 font-mono text-xs">
      <span className="text-[var(--text-tertiary)]">{icon}</span>
      <span className="text-[var(--text-primary)]">{value}</span>
      <span className="text-[var(--text-tertiary)]">{label}</span>
    </span>
  );
}
