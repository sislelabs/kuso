"use client";

import { useState } from "react";
import { FlaskConical } from "lucide-react";
import { toastError } from "@/lib/errors";
import { AnsiText } from "@/components/logs/AnsiText";
import { ConfirmDialog } from "@/components/shared/ConfirmDialog";
import { Dialog, DialogContent, DialogDescription, DialogTitle } from "@/components/ui/dialog";
import { useRehearsal, useStartRehearsal, type Rehearsal } from "@/features/builds";

// RehearseReleaseButton runs a build's release hook on a throwaway copy of
// the environment's database and shows what happened.
export function RehearseReleaseButton({
  project,
  service,
  env,
  buildId,
  sha,
  className,
}: {
  project: string;
  service: string;
  env: string;
  buildId: string;
  sha: string;
  className: string;
}) {
  const [confirming, setConfirming] = useState(false);
  const [id, setId] = useState<number>();
  const start = useStartRehearsal(project, service, env);
  const run = () =>
    start.mutate(buildId, {
      onSuccess: (r) => setId(r.id),
      onError: (e) => toastError(e, "Couldn't start the rehearsal"),
      onSettled: () => setConfirming(false),
    });
  return (
    <>
      <button
        type="button"
        onClick={() => setConfirming(true)}
        disabled={start.isPending}
        title="Run the release command on a copy of the database first"
        className={className}
      >
        <FlaskConical className="h-3.5 w-3.5" />
        <span>Rehearse</span>
      </button>
      <ConfirmDialog
        open={confirming}
        title={`Rehearse the release of ${sha || buildId}?`}
        destructive={false}
        confirmLabel="Rehearse"
        body="Copies the database into a throwaway copy, runs the release command of this build against it, records how long it took and which tables it locked, then deletes the copy. The live database and the running version are not touched."
        pending={start.isPending}
        onConfirm={run}
        onCancel={() => setConfirming(false)}
      />
      {id !== undefined && (
        <RehearsalDialog project={project} service={service} env={env} id={id} onClose={() => setId(undefined)} />
      )}
    </>
  );
}

const STATUS_TEXT: Record<Rehearsal["status"], string> = {
  pending: "Waiting to start",
  running: "Running",
  passed: "Passed",
  failed: "Failed",
  error: "Couldn't finish",
};

function RehearsalDialog({
  project,
  service,
  env,
  id,
  onClose,
}: {
  project: string;
  service: string;
  env: string;
  id: number;
  onClose: () => void;
}) {
  const q = useRehearsal(project, service, env, id);
  const r = q.data;
  const live = !r || r.status === "pending" || r.status === "running";
  return (
    <Dialog open onOpenChange={(open) => !open && onClose()}>
      <DialogContent className="sm:max-w-2xl">
        <DialogTitle>Rehearsal {id}</DialogTitle>
        <DialogDescription>
          {r ? `${STATUS_TEXT[r.status]}${live && r.step ? `: ${r.step}` : ""}` : "Loading…"}
          {live && " Copying a large database can take several minutes. Closing this doesn't stop it."}
        </DialogDescription>
        {q.isError && <p className="text-xs text-[var(--error)]">Couldn't read the rehearsal. Try again shortly.</p>}
        {r?.report && !live && (
          <pre tabIndex={0} role="region" aria-label="Rehearsal output" className="max-h-[50vh] overflow-auto rounded-md border border-[var(--border-subtle)] bg-[var(--bg-secondary)] p-3 font-mono text-xs whitespace-pre-wrap text-[var(--text-secondary)]">
            <AnsiText text={r.report} />
          </pre>
        )}
      </DialogContent>
    </Dialog>
  );
}
