"use client";

import { useEffect, useId, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { useSetEnvScopedVar } from "@/features/services";
import { snapshotRollout, trackRollout } from "@/features/projects/rolloutToast";
import { describeError } from "@/lib/errors";
import { toast } from "@/lib/toast";
import { ChangeRequested, useRequestMode } from "@/lib/requestMode";
import { useProductionRule } from "@/features/auth";
import { ENV_NAME_RE, reservedEnvWarning } from "@/components/service/envVarTransforms";
import { refIssue, type RefNames } from "./refIssue";
import { unrequestableValue } from "./requestable";

export interface EnvOnlyDraft {
  name: string;
  value: string;
  // Changing an existing value keeps its name.
  existing: boolean;
}

// EnvOnlyDialog sets one variable for one environment, leaving the others
// on the shared value. It applies right away: staged changes belong to the
// whole service, so they can't hold a value for one of its environments.
export function EnvOnlyDialog({
  project,
  service,
  env,
  apiEnv = env,
  ownService = false,
  draft,
  refNames,
  onClose,
}: {
  project: string;
  service: string;
  env: string;
  // What the API calls the env, when that isn't the name it is shown under.
  apiEnv?: string;
  // The service runs only in env, so there is no shared value to win over.
  ownService?: boolean;
  draft: EnvOnlyDraft | null;
  refNames: RefNames | undefined;
  onClose: () => void;
}) {
  const [name, setName] = useState("");
  const [value, setValue] = useState("");
  const [error, setError] = useState<string | null>(null);
  useEffect(() => {
    if (!draft) return;
    setName(draft.name);
    setValue(draft.value);
    setError(null);
  }, [draft]);
  const qc = useQueryClient();
  const set = useSetEnvScopedVar(project, service, apiEnv);
  const id = useId();
  const trimmed = name.trim();
  const nameError =
    trimmed && !ENV_NAME_RE.test(trimmed) ? "Use letters, digits and _ only, not starting with a digit." : reservedEnvWarning(trimmed);
  const issue = refIssue(value, refNames);
  // In request mode a write the production rule refuses becomes a change
  // request, and the server never takes a literal value as one.
  const requestMode = useRequestMode(project);
  const productionRule = useProductionRule(project, env);
  const requesting = requestMode && !!productionRule;
  const notRequestable = requesting ? unrequestableValue(value) : null;

  const submit = async () => {
    setError(null);
    try {
      const snap = await snapshotRollout(project, service, env);
      await set.mutateAsync({ name: trimmed, value });
      trackRollout(snap, {
        label: `${service} (${env})`,
        qc,
        rollingText: `Applying ${trimmed} to ${env}…`,
        doneText: `${trimmed} is set for ${env}`,
      });
      onClose();
    } catch (e) {
      if (e instanceof ChangeRequested) {
        toast.success("Change requested — an admin will review it", { description: e.message });
        onClose();
        return;
      }
      setError(describeError(e, `Couldn't set ${trimmed}`));
    }
  };

  return (
    <Dialog open={!!draft} onOpenChange={(o) => !o && !set.isPending && onClose()}>
      <DialogContent className="sm:max-w-md">
        <form
          className="space-y-4"
          onSubmit={(e) => {
            e.preventDefault();
            void submit();
          }}
        >
          <DialogHeader>
            <DialogTitle>{draft?.existing ? `${draft.name} in ${env}` : `Variable only for ${env}`}</DialogTitle>
            <DialogDescription>
              {ownService ? "" : `Wins over the shared value in ${env}. Other environments keep theirs. `}It applies now and
              restarts {env} only.
            </DialogDescription>
          </DialogHeader>
          <div className="space-y-1.5">
            <label htmlFor={`${id}-name`} className="text-xs font-medium text-[var(--text-primary)]">
              Name
            </label>
            <Input
              id={`${id}-name`}
              value={name}
              onChange={(e) => setName(e.target.value)}
              disabled={draft?.existing}
              autoFocus={!draft?.name}
              spellCheck={false}
              autoComplete="off"
              placeholder="DATABASE_URL"
              aria-invalid={!!nameError || undefined}
              aria-describedby={nameError ? `${id}-name-error` : undefined}
              className="h-8 font-mono text-[13px]"
            />
            {nameError && (
              <p id={`${id}-name-error`} className="text-xs text-[var(--error)]">
                {nameError}
              </p>
            )}
          </div>
          <div className="space-y-1.5">
            <label htmlFor={`${id}-value`} className="text-xs font-medium text-[var(--text-primary)]">
              Value
            </label>
            <Input
              id={`${id}-value`}
              value={value}
              onChange={(e) => setValue(e.target.value)}
              autoFocus={!!draft?.name}
              spellCheck={false}
              autoComplete="off"
              className="h-8 font-mono text-[13px]"
            />
            {issue && <p className="text-xs text-[var(--warning)]">{issue}</p>}
            {notRequestable && <p className="text-xs text-[var(--text-secondary)]">{notRequestable}</p>}
          </div>
          {error && (
            <p role="alert" className="text-xs text-[var(--error)]">
              {error}
            </p>
          )}
          <DialogFooter>
            <Button type="button" variant="ghost" size="sm" onClick={onClose} disabled={set.isPending}>
              Cancel
            </Button>
            <Button type="submit" size="sm" disabled={!trimmed || !!nameError || !value || !!notRequestable || set.isPending}>
              {set.isPending ? "Applying…" : requesting ? `Request for ${env}` : `Set in ${env}`}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
