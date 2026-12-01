"use client";

import { useId, useState } from "react";
import { FileText, KeyRound, Pencil, Plus, Trash2 } from "lucide-react";
import { toast } from "sonner";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { ConfirmDialog } from "@/components/shared/ConfirmDialog";
import { QueryErrorState } from "@/components/shared/QueryErrorState";
import { Skeleton } from "@/components/ui/skeleton";
import { fileProblem, isMasked, useServiceFileMutations, useServiceFiles, type FileDraft, type ServiceFile } from "@/features/services/files";
import { toastError } from "@/lib/errors";
import { cn } from "@/lib/utils";
import { Callout, Code, EXEC_LOCK_HINT, Field, Section, Segmented, monoInputClass } from "./_primitives";

const KINDS = [
  { value: "content", label: "Text" },
  { value: "secret", label: "Secret" },
] as const;

interface Draft {
  kind: "content" | "secret";
  path: string;
  mode: string;
  content: string;
  secretKey: string;
}

const EMPTY: Draft = { kind: "content", path: "", mode: "", content: "", secretKey: "" };

function toFileDraft(d: Draft): FileDraft {
  const base = { path: d.path.trim(), mode: d.mode.trim() };
  return d.kind === "secret" ? { kind: "secret", ...base, secretKey: d.secretKey.trim() } : { kind: "content", ...base, content: d.content };
}

// FilesSection manages single files mounted into the containers. It saves on
// click, not with the form: a file's text doesn't belong in a staged diff.
export function FilesSection({ project, service, canEdit }: { project: string; service: string; canEdit: boolean }) {
  const files = useServiceFiles(project, service);
  const { set, remove } = useServiceFileMutations(project, service);
  // The path being edited; "" is a new file.
  const [editing, setEditing] = useState<string | null>(null);
  const [draft, setDraft] = useState<Draft>(EMPTY);
  const [touched, setTouched] = useState(false);
  const [removing, setRemoving] = useState<string | null>(null);

  const start = (f?: ServiceFile) => {
    setDraft(
      f
        ? { kind: f.secretKey ? "secret" : "content", path: f.path, mode: f.mode ?? "", content: f.content ?? "", secretKey: f.secretKey ?? "" }
        : EMPTY,
    );
    setTouched(false);
    setEditing(f?.path ?? "");
  };
  const save = async () => {
    setTouched(true);
    const d = toFileDraft(draft);
    if (fileProblem(d)) return;
    try {
      await set.mutateAsync(d);
      toast.success(`${d.path} saved. The service redeploys with it.`);
      setEditing(null);
    } catch (e) {
      toastError(e, "Couldn't save the file");
    }
  };
  const drop = async () => {
    if (!removing) return;
    try {
      await remove.mutateAsync(removing);
      toast.success(`${removing} removed`);
      setRemoving(null);
    } catch (e) {
      toastError(e, "Couldn't remove the file");
    }
  };

  const list = files.data ?? [];
  return (
    <Section
      id="files"
      title="Files"
      icon={FileText}
      applies="now"
      status={files.data ? (list.length === 0 ? "None" : `${list.length} file${list.length === 1 ? "" : "s"}`) : undefined}
      description="Config and secret files mounted into every container at their own path, read-only."
    >
      {!canEdit && <Callout>{EXEC_LOCK_HINT}</Callout>}
      {files.isPending ? (
        <Skeleton className="h-10 w-full rounded-md" />
      ) : files.isError ? (
        <QueryErrorState what="files" error={files.error} onRetry={() => void files.refetch()} />
      ) : list.length === 0 && editing === null ? (
        <p className="text-xs text-[var(--text-tertiary)]">No files. The containers see only what the image ships.</p>
      ) : (
        <ul className="space-y-2">
          {list.map((f) =>
            editing === f.path ? null : (
              <li
                key={f.path}
                className="flex flex-wrap items-center gap-x-3 gap-y-1 rounded-md border border-[var(--border-subtle)] bg-[var(--bg-primary)]/40 px-3 py-2"
              >
                {f.secretKey ? (
                  <KeyRound aria-hidden className="h-3.5 w-3.5 shrink-0 text-[var(--text-tertiary)]" />
                ) : (
                  <FileText aria-hidden className="h-3.5 w-3.5 shrink-0 text-[var(--text-tertiary)]" />
                )}
                <span className="min-w-0 grow basis-44 break-all font-mono text-xs text-[var(--text-primary)]">{f.path}</span>
                <span className="text-xs text-[var(--text-secondary)]">
                  {f.secretKey ? <>secret {f.secretKey}</> : "text"}
                  {f.mode ? ` · ${f.mode}` : ""}
                </span>
                {canEdit && (
                  <span className="flex items-center">
                    <button
                      type="button"
                      onClick={() => start(f)}
                      disabled={isMasked(f)}
                      aria-label={`Edit ${f.path}`}
                      className="inline-flex h-8 w-8 items-center justify-center rounded-sm text-[var(--text-tertiary)] hover:bg-[var(--bg-tertiary)] hover:text-[var(--text-primary)] disabled:opacity-50"
                    >
                      <Pencil className="h-3.5 w-3.5" />
                    </button>
                    <button
                      type="button"
                      onClick={() => setRemoving(f.path)}
                      aria-label={`Remove ${f.path}`}
                      className="inline-flex h-8 w-8 items-center justify-center rounded-sm text-[var(--text-tertiary)] hover:bg-[var(--bg-tertiary)] hover:text-[var(--error)]"
                    >
                      <Trash2 className="h-3.5 w-3.5" />
                    </button>
                  </span>
                )}
                {!!f.missing?.length && (
                  <p className="w-full text-xs text-[var(--warning)]">
                    Not mounted in {f.missing.join(", ")}: {f.secretKey} isn&apos;t set there. It appears once the secret is.
                  </p>
                )}
              </li>
            ),
          )}
        </ul>
      )}

      {editing !== null ? (
        <FileForm
          draft={draft}
          isNew={editing === ""}
          touched={touched}
          pending={set.isPending}
          onChange={(patch) => setDraft((d) => ({ ...d, ...patch }))}
          onSave={() => void save()}
          onCancel={() => setEditing(null)}
        />
      ) : (
        canEdit && (
          <Button type="button" size="sm" variant="outline" onClick={() => start()}>
            <Plus className="h-3.5 w-3.5" />
            Add file
          </Button>
        )
      )}

      <ConfirmDialog
        open={removing !== null}
        title="Remove this file?"
        confirmLabel="Remove"
        pending={remove.isPending}
        body={
          <span>
            <span className="break-all font-mono text-[var(--text-primary)]">{removing}</span> is no longer mounted and its text is deleted
            from kuso. The service redeploys without it.
          </span>
        }
        onConfirm={() => void drop()}
        onCancel={() => setRemoving(null)}
      />
    </Section>
  );
}

function FileForm({
  draft,
  isNew,
  touched,
  pending,
  onChange,
  onSave,
  onCancel,
}: {
  draft: Draft;
  isNew: boolean;
  touched: boolean;
  pending: boolean;
  onChange: (patch: Partial<Draft>) => void;
  onSave: () => void;
  onCancel: () => void;
}) {
  const id = useId();
  const problem = touched ? fileProblem(toFileDraft(draft)) : undefined;
  return (
    <form
      className="space-y-3 rounded-md border border-[var(--border-subtle)] bg-[var(--bg-primary)]/40 p-3"
      onSubmit={(e) => {
        e.preventDefault();
        onSave();
      }}
    >
      <div className="grid grid-cols-1 gap-3 sm:grid-cols-[minmax(0,1fr)_110px]">
        <Field label="Path" htmlFor={`${id}-path`}>
          <Input
            id={`${id}-path`}
            value={draft.path}
            onChange={(e) => onChange({ path: e.target.value })}
            readOnly={!isNew}
            placeholder="/etc/nginx/nginx.conf"
            className={cn(monoInputClass, !isNew && "opacity-70")}
            spellCheck={false}
          />
        </Field>
        <Field label="Permissions" htmlFor={`${id}-mode`}>
          <Input
            id={`${id}-mode`}
            value={draft.mode}
            onChange={(e) => onChange({ mode: e.target.value })}
            placeholder="0444"
            className={monoInputClass}
            spellCheck={false}
          />
        </Field>
      </div>
      <Segmented label="Where the file comes from" value={draft.kind} onChange={(kind) => onChange({ kind })} options={KINDS} />
      {draft.kind === "content" ? (
        <Field label="Text" hint="Project admins can read it, here and in kuso.yml. Use a secret for credentials." htmlFor={`${id}-content`}>
          <textarea
            id={`${id}-content`}
            value={draft.content}
            onChange={(e) => onChange({ content: e.target.value })}
            rows={10}
            spellCheck={false}
            className="w-full resize-y rounded-md border bg-[var(--bg-primary)] p-3 font-mono text-xs leading-relaxed text-[var(--text-primary)] outline-none focus-visible:border-ring"
          />
        </Field>
      ) : (
        <Field
          label="Secret"
          hint={
            <>
              A secret of this service, set under Variables or with <Code>kuso secret set</Code>. An environment with its own value mounts
              its own.
            </>
          }
          htmlFor={`${id}-secret`}
        >
          <Input
            id={`${id}-secret`}
            value={draft.secretKey}
            onChange={(e) => onChange({ secretKey: e.target.value })}
            placeholder="TLS_KEY"
            className={monoInputClass}
            spellCheck={false}
          />
        </Field>
      )}
      {problem && (
        <p role="alert" className="text-xs text-[var(--danger)]">
          {problem}
        </p>
      )}
      <div className="flex gap-2">
        <Button type="submit" size="sm" disabled={pending}>
          {pending ? "Saving…" : isNew ? "Add file" : "Save file"}
        </Button>
        <Button type="button" size="sm" variant="secondary" onClick={onCancel}>
          Cancel
        </Button>
      </div>
    </form>
  );
}
