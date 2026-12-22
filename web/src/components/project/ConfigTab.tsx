"use client";

import { useCallback, useEffect, useState } from "react";
import { toast } from "sonner";
import { toastError } from "@/lib/errors";
import { useQueryClient } from "@tanstack/react-query";
import { Play, Rocket, RotateCcw } from "lucide-react";
import { ConfirmDialog } from "@/components/shared/ConfirmDialog";
import { useCanOnProject, Perms, useProductionGate } from "@/features/auth";
import { Button } from "@/components/ui/button";
import { useUnsavedGuard } from "@/lib/unsaved-guard";
import {
  applyConfig,
  getProjectSpec,
  planLosesSomething,
  type ConfigApplyResult,
  type ConfigPlan,
} from "@/features/projects";

const NO_WRITE = "Applying a config needs editor access on this project";

// ConfigTab — config-as-code panel for a project. Renders the project's
// live state as an editable kuso.yaml document, lets the user dry-run a
// diff against the cluster, then apply it.
//
// The project view itself is canvas-only (no tab strip), so this lives
// as a section on the project settings page next to General / Previews /
// Shared Secrets — that's where every other project-level control sits.
export function ConfigTab({ project }: { project: string }) {
  // text is the editable buffer. live is the last-fetched server copy —
  // tracked so "Reset to live" and the dirty indicator have something
  // to compare against.
  const qc = useQueryClient();
  const canWrite = useCanOnProject(project, Perms.ServicesWrite);
  const gate = useProductionGate(project);
  const [text, setText] = useState("");
  const [live, setLive] = useState("");
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  // plan from the last dry-run; result from the last apply. At most one
  // is shown at a time — running either clears the other.
  const [plan, setPlan] = useState<ConfigPlan | null>(null);
  const [result, setResult] = useState<ConfigApplyResult | null>(null);

  const load = useCallback(async () => {
    setLoading(true);
    setLoadError(null);
    try {
      const yaml = await getProjectSpec(project);
      setText(yaml);
      setLive(yaml);
      setPlan(null);
      setResult(null);
    } catch (e) {
      setLoadError(e instanceof Error ? e.message : "failed to load config");
    } finally {
      setLoading(false);
    }
  }, [project]);

  useEffect(() => {
    void load();
  }, [load]);

  const onDryRun = async () => {
    setBusy(true);
    setResult(null);
    try {
      const p = await applyConfig(project, text, true);
      setPlan(p);
      toast.success("Dry run complete — review the plan below");
    } catch (e) {
      setPlan(null);
      toastError(e, "Dry run failed");
    } finally {
      setBusy(false);
    }
  };

  // Applying changes the running project, so it goes through the plan: the
  // dialog shows the exact dry run of what is about to happen.
  const [confirm, setConfirm] = useState<ConfigPlan | null>(null);
  const onReview = async () => {
    setBusy(true);
    setResult(null);
    try {
      setConfirm(await applyConfig(project, text, true));
    } catch (e) {
      toastError(e, "This config can't be applied");
    } finally {
      setBusy(false);
    }
  };

  const onApply = async () => {
    setBusy(true);
    setPlan(null);
    try {
      const res = await applyConfig(project, text, false);
      setResult(res);
      // Even a partial apply changed the project: refresh everything that
      // reads it (the General form re-seeds from this when clean).
      void qc.invalidateQueries({ queryKey: ["projects", project] });
      const errs = res.errors ?? [];
      if (errs.length > 0) {
        toast.error(`Applied with ${errs.length} error${errs.length > 1 ? "s" : ""}`);
      } else {
        toast.success("Config applied");
        // Re-sync the buffer with the new live state.
        setLive(text);
        void load();
      }
    } catch (e) {
      setResult(null);
      toastError(e, "Apply failed");
    } finally {
      setBusy(false);
      setConfirm(null);
    }
  };

  const dirty = text !== live;
  useUnsavedGuard("project-config", dirty, { label: "Config as code", onDiscard: () => setText(live) });

  return (
    <div className="space-y-4">
      <div className="space-y-3">
        {loadError ? (
          <p className="rounded-md border border-[var(--danger)]/30 bg-[var(--danger-subtle)] p-3 text-xs text-[var(--danger)]">
            {loadError}
          </p>
        ) : (
          <textarea
            value={loading ? "" : text}
            onChange={(e) => setText(e.target.value)}
            disabled={loading || busy}
            readOnly={!canWrite}
            aria-label="Project config (kuso.yaml)"
            spellCheck={false}
            rows={22}
            placeholder={loading ? "loading…" : ""}
            className="w-full resize-y rounded-md border bg-[var(--bg-primary)] p-3 font-mono text-xs leading-relaxed text-[var(--text-secondary)] outline-none focus:border-[var(--accent)] disabled:opacity-60"
          />
        )}

        <div className="flex flex-wrap items-center gap-2">
          <Button
            type="button"
            variant="outline"
            size="sm"
            onClick={onDryRun}
            disabled={loading || busy || !!loadError || !canWrite}
            title={canWrite ? undefined : (gate ?? NO_WRITE)}
          >
            <Play className="h-4 w-4" />
            Dry run
          </Button>
          <Button
            type="button"
            size="sm"
            onClick={() => void onReview()}
            disabled={loading || busy || !!loadError || !canWrite}
            title={canWrite ? undefined : (gate ?? NO_WRITE)}
          >
            <Rocket className="h-4 w-4" />
            Review and apply…
          </Button>
          <Button
            type="button"
            variant="ghost"
            size="sm"
            onClick={() => void load()}
            disabled={loading || busy}
          >
            <RotateCcw className="h-4 w-4" />
            Reset to live
          </Button>
          {!canWrite && <span className="text-xs text-[var(--text-secondary)]">{gate ?? NO_WRITE}</span>}
          {dirty && !loading && (
            <span className="text-xs text-[var(--warning)]">Edited</span>
          )}
        </div>
      </div>

      <ConfirmDialog
        open={confirm !== null}
        title={`Apply this config to ${project}?`}
        destructive={!!confirm && planLosesSomething(confirm)}
        confirmLabel="Apply"
        body={confirm && <PlanView plan={confirm} title="What changes" />}
        pending={busy}
        onConfirm={() => void onApply()}
        onCancel={() => setConfirm(null)}
      />
      {plan && <PlanView plan={plan} title="Dry run — planned changes" />}
      {result && <ResultView result={result} />}
    </div>
  );
}

// ResultView renders an ApplyResult: the executed plan plus any
// per-step errors that came back.
function ResultView({ result }: { result: ConfigApplyResult }) {
  const errs = result.errors ?? [];
  return (
    <div className="space-y-3">
      <PlanView plan={result.plan} title="Apply — executed changes" />
      {errs.length > 0 && (
        <section className="rounded-md border border-[var(--danger)]/30 bg-[var(--danger-subtle)]">
          <header className="border-b border-[var(--danger)]/30 px-3 py-2">
            <h3 className="text-xs font-medium text-[var(--danger)]">
              {errs.length} error{errs.length > 1 ? "s" : ""}
            </h3>
          </header>
          <ul>
            {errs.map((e, i) => (
              <li
                key={`${e.resource}-${e.op}-${i}`}
                className={
                  "px-3 py-2 text-xs" +
                  (i < errs.length - 1 ? " border-b border-[var(--error)]/20" : "")
                }
              >
                <span className="font-mono text-xs text-[var(--error)]">
                  {e.op} {e.resource}
                </span>
                <span className="ml-2 text-[var(--text-secondary)]">{e.message}</span>
              </li>
            ))}
          </ul>
        </section>
      )}
    </div>
  );
}

// PlanView renders a spec.Plan as grouped create/update/delete lists.
function PlanView({ plan, title }: { plan: ConfigPlan; title: string }) {
  const groups: { label: string; tone: string; items: string[] }[] = [
    {
      label: "create",
      tone: "text-[var(--success)]",
      items: [
        ...plan.servicesToCreate.map((n) => `service:${n}`),
        ...plan.addonsToCreate.map((n) => `addon:${n}`),
        ...plan.cronsToCreate.map((n) => `cron:${n}`),
        ...plan.environmentsToCreate.map((n) => `environment:${n}`),
      ],
    },
    {
      label: "update",
      tone: "text-[var(--warning)]",
      items: [
        ...(plan.changes ?? []).filter((c) => !c.notApplied && c.resource.startsWith("project:")).map((c) => c.resource),
        ...plan.servicesToUpdate.map((n) => `service:${n}`),
        ...plan.addonsToUpdate.map((n) => `addon:${n}`),
        ...plan.cronsToUpdate.map((n) => `cron:${n}`),
        ...plan.environmentsToUpdate.map((n) => `environment:${n}`),
      ],
    },
    {
      label: "delete",
      tone: "text-[var(--danger)]",
      items: [
        ...plan.servicesToDelete.map((n) => `service:${n}`),
        ...plan.addonsToDelete.map((n) => `addon:${n}`),
        ...plan.cronsToDelete.map((n) => `cron:${n}`),
      ],
    },
    {
      label: "would delete (not applied)",
      tone: "text-[var(--text-tertiary)]",
      items: plan.wouldDelete ?? [],
    },
  ];
  const empty = groups.every((g) => g.items.length === 0);
  const fieldsOf = (item: string) => (plan.changes ?? []).find((c) => !c.notApplied && c.resource === item)?.fields ?? [];
  return (
    <section className="rounded-md border border-[var(--border-subtle)] bg-[var(--bg-secondary)]">
      <header className="border-b border-[var(--border-subtle)] px-3 py-2">
        <h3 className="text-xs text-[var(--text-secondary)] font-medium">
          {title}
        </h3>
      </header>
      {empty ? (
        <p className="px-3 py-3 font-mono text-xs text-[var(--text-tertiary)]">
          no changes — config matches live state
        </p>
      ) : (
        <div className="divide-y divide-[var(--border-subtle)]">
          {groups
            .filter((g) => g.items.length > 0)
            .map((g) => (
              <div key={g.label} className="px-3 py-2">
                <p className={`text-xs font-medium ${g.tone}`}>
                  {g.label} · {g.items.length}
                </p>
                <ul className="mt-1 space-y-0.5">
                  {g.items.map((it) => (
                    <li
                      key={it}
                      className="font-mono text-xs text-[var(--text-secondary)]"
                    >
                      {it}
                      {fieldsOf(it).map((f) => (
                        <span key={f.field} className="block break-words pl-4 text-[var(--text-tertiary)]">
                          {f.field}: {f.from} → {f.to}
                          {f.destructive && <span className="ml-2 text-[var(--danger)]">loses something</span>}
                        </span>
                      ))}
                    </li>
                  ))}
                </ul>
              </div>
            ))}
        </div>
      )}
    </section>
  );
}
