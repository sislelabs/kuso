"use client";

import { useState } from "react";
import { useQuery, type UseQueryResult } from "@tanstack/react-query";
import { toast } from "sonner";
import { describeError, toastError } from "@/lib/errors";
import { ChevronDown, Undo2 } from "lucide-react";
import { ConfirmDialog } from "@/components/shared/ConfirmDialog";
import { describeRevision, holdsEarlierValue, revertedChange, isCurrentValue, isVarChange, planUndoRevision, settingMoves, useRevertRevision, useUndoRevision, changedNames, type Revision, type RolloutOutcome, type VarUndoChange } from "@/features/revisions";
import { relativeTime } from "@/lib/format";
import { cn } from "@/lib/utils";
import { RevisionDiff } from "./RevisionChanges";

// Config changes hang off a thin rail aligned with the build rows' status
// icons, so builds read as the primary items. The rail runs through the
// list gap (space-y-2) to meet the neighbouring rows.
const RAIL =
  "relative pl-9 sm:pl-10 before:absolute before:-top-2 before:-bottom-2 before:left-[21px] before:w-px before:bg-[var(--border-default)] sm:before:left-[25px]";

function RailDot({ className }: { className?: string }) {
  return (
    <span
      aria-hidden
      className={cn(
        "absolute left-[21px] top-1/2 h-1.5 w-1.5 -translate-x-1/2 -translate-y-1/2 rounded-full bg-[var(--text-tertiary)] ring-2 ring-[var(--bg-primary)] sm:left-[25px]",
        className,
      )}
    />
  );
}

const OUTCOME_TONE: Record<RolloutOutcome["tone"], string> = {
  ok: "text-[var(--success)]",
  warn: "text-[var(--warning)]",
  progress: "text-[var(--building)]",
};

// OutcomeChip: what the pods did with a config change (rolled out,
// rolling, failing), so a config-only rollout reads as a deploy.
export function OutcomeChip({ outcome }: { outcome: RolloutOutcome }) {
  return (
    <span className={cn("shrink-0 font-medium", OUTCOME_TONE[outcome.tone])}>
      {outcome.label}
      {outcome.at ? (
        <time dateTime={outcome.at} title={new Date(outcome.at).toLocaleString()} className="font-normal text-[var(--text-tertiary)]">
          {" "}
          {relativeTime(outcome.at)}
        </time>
      ) : null}
    </span>
  );
}

// RevisionRow is a compact config-change entry interleaved with builds.
export function RevisionRow({
  project,
  revision,
  canRevert,
  history,
  outcome,
}: {
  project: string;
  revision: Revision;
  canRevert: boolean;
  // history: the revision list for the same resource, used to show old → new.
  history?: readonly Revision[];
  // Pod outcome when this change triggered the latest rollout.
  outcome?: RolloutOutcome;
}) {
  const [open, setOpen] = useState(false);
  const [showDiff, setShowDiff] = useState(false);
  const replay = useRevertRevision(project);
  const undoVars = useUndoRevision(project);
  const v = describeRevision(revision);
  // A variable change is undone to its stored earlier values. One without
  // them has no Revert: its snapshot masks secrets, so replaying it would
  // restore only part of what it changed.
  const vars = isVarChange(revision);
  // The change in force has nothing to go back TO by replaying it; it is
  // taken back to what it replaced instead.
  const current = !vars && isCurrentValue(revision, history ?? []);
  const undoable = vars ? !!revision.undoable : current && revision.kind === "service" && holdsEarlierValue(revision);
  const revert = vars || undoable ? undoVars : replay;
  const revertable = vars || current ? undoable : v.revertable;
  const action = vars || undoable ? "Undo" : "Revert";
  // Undoing an undo or a revert puts back the change it took back.
  const reverted = action === "Undo" ? revertedChange(revision, history ?? []) : undefined;
  // Undoing goes back to the state before this change, so later changes go
  // too: ask the server for the exact list before offering it.
  const plan = useQuery({
    queryKey: ["projects", project, "revisions", revision.id, "undo-plan"],
    queryFn: () => planUndoRevision(project, revision.id),
    enabled: open && vars,
    staleTime: 0,
    retry: false,
    meta: { skipGlobalErrorToast: true },
  });
  const meta = [
    v.detail,
    revision.actor ? `by ${revision.actor}` : "",
    relativeTime(revision.createdAt),
  ].filter(Boolean);
  const onConfirm = () =>
    revert.mutate(revision.id, {
      onSuccess: () => toast.success(vars ? "Variables restored" : undoable ? "Undone" : "Reverted"),
      onError: (e) => toastError(e, `${action} failed`),
      onSettled: () => setOpen(false),
    });
  return (
    <li>
    <div className={cn(RAIL, "group/rev flex min-h-7 items-center gap-3 py-0.5 pr-3 text-xs text-[var(--text-tertiary)] sm:pr-4")}>
      <RailDot />
      <span className="min-w-0 truncate" title={revision.summary}>
        <span className="text-[var(--text-secondary)]">{v.label}</span>
        {meta.map((m, i) => (
          <span key={i}>
            {" · "}
            {m}
          </span>
        ))}
      </span>
      {outcome && <OutcomeChip outcome={outcome} />}
      {canRevert && revertable && (
        <button
          type="button"
          onClick={() => setOpen(true)}
          disabled={revert.isPending}
          title={
            vars
              ? "Put the variables back to what they were before this change"
              : undoable
                ? "Put back the values this change replaced"
                : "Restore the config from this change"
          }
          className="ml-auto inline-flex shrink-0 items-center gap-1 rounded px-1.5 py-0.5 text-xs text-[var(--text-secondary)] hover:bg-[var(--bg-tertiary)] hover:text-[var(--text-primary)] disabled:opacity-50"
        >
          <Undo2 className="h-3 w-3" />
          {action}
        </button>
      )}
      {history && (
        <button
          type="button"
          aria-expanded={showDiff}
          onClick={() => setShowDiff((d) => !d)}
          className={cn(
            "inline-flex shrink-0 items-center gap-1 rounded px-1.5 py-0.5 text-xs text-[var(--text-secondary)] hover:bg-[var(--bg-tertiary)] hover:text-[var(--text-primary)]",
            !(canRevert && revertable) && "ml-auto",
          )}
        >
          Changes
          <ChevronDown aria-hidden className={`h-3 w-3 transition-transform ${showDiff ? "rotate-180" : ""}`} />
        </button>
      )}
    </div>
    {showDiff && history && (
      <div className="ml-8 mb-1 rounded-md border border-[var(--border-subtle)] bg-[var(--bg-secondary)]">
        <RevisionDiff revision={revision} history={history} />
      </div>
    )}
      <ConfirmDialog
        open={open}
        title={`${action}: ${v.label.toLowerCase()}?`}
        destructive={false}
        confirmLabel={action}
        body={
          <>
          {reverted && (
            <p className="mb-2 font-medium text-[var(--text-primary)]">
              This change was itself an undo of {reverted.what}
              {reverted.at ? ` from ${relativeTime(reverted.at)}` : ""}. Undoing it puts that change back.
            </p>
          )}
          {vars ? (
            <UndoPlan plan={plan} own={changedNames(revision)} oneEnv={revision.kind === "environment"} />
          ) : (
            <>
            <span>
              {undoable ? "Puts back the settings this change replaced" : "Puts back the settings this change saved"}
              <ImageMove revision={revision} undo={undoable} />
              {revision.summary && revision.summary !== "patch" ? (
                <>
                  {" "}(<span className="font-mono">{revision.summary}</span>)
                </>
              ) : null}
              . Other settings keep their current values. The service restarts if one of them needs it.
            </span>
            <SettingMoves revision={revision} undo={undoable} />
            </>
          )}
          </>
        }
        pending={revert.isPending}
        onConfirm={onConfirm}
        onCancel={() => setOpen(false)}
      />
    </li>
  );
}

function snapshotImage(snapshot: unknown, part: "patch" | "before"): string {
  if (!snapshot || typeof snapshot !== "object" || !(part in snapshot)) return "";
  const p: unknown = (snapshot as Record<string, unknown>)[part];
  if (!p || typeof p !== "object" || !("image" in p) || !p.image || typeof p.image !== "object") return "";
  const { repository, tag } = p.image as { repository?: unknown; tag?: unknown };
  return typeof repository === "string" && repository ? `${repository}:${typeof tag === "string" && tag ? tag : "latest"}` : "";
}

// SettingMoves lists each setting the revert or undo writes, with values.
function SettingMoves({ revision, undo }: { revision: Revision; undo: boolean }) {
  const moves = settingMoves(revision.snapshot, undo);
  if (moves.length === 0) return null;
  return (
    <ul className="mt-2 space-y-0.5 text-xs">
      {moves.map((m) => (
        <li key={m.field} className="flex min-w-0 flex-wrap gap-x-1.5">
          <span className="text-[var(--text-secondary)]">{m.field}</span>
          {m.from !== undefined && (
            <>
              <span className="break-all font-mono text-[var(--text-tertiary)] line-through">{m.from}</span>
              <span aria-hidden>→</span>
            </>
          )}
          <span className="break-all font-mono text-[var(--text-primary)]">{m.to}</span>
        </li>
      ))}
    </ul>
  );
}

// ImageMove names the image a revert leaves and the one it goes to.
function ImageMove({ revision, undo }: { revision: Revision; undo: boolean }) {
  const saved = snapshotImage(revision.snapshot, "patch");
  const before = snapshotImage(revision.snapshot, "before");
  const to = undo ? before : saved;
  if (!to) return null;
  return (
    <>
      : {undo && saved ? <span className="font-mono">{saved}</span> : "the image"} → <span className="font-mono">{to}</span>
    </>
  );
}

const UNDO_VERB: Record<VarUndoChange["action"], string> = {
  add: "Comes back",
  change: "Goes back to its earlier value",
  remove: "Is removed",
};

// UndoPlan lists every variable the undo touches, the ones later changes
// set marked as such.
function UndoPlan({
  plan,
  own,
  oneEnv,
}: {
  plan: UseQueryResult<VarUndoChange[]>;
  own: readonly string[];
  oneEnv: boolean;
}) {
  if (plan.isPending) return <span>Working out what changes…</span>;
  if (plan.isError) return <span className="text-[var(--error)]">{describeError(plan.error, "Couldn't work out what changes.")}</span>;
  if (plan.data.length === 0) return <span>The variables already are as they were.</span>;
  return (
    <div className="space-y-2">
      <p>Puts the variables back to how they were before this change:</p>
      <ul className="space-y-1">
        {plan.data.map((c) => (
          <li key={c.name} className="flex flex-wrap items-baseline gap-x-2">
            <span className="font-mono text-[var(--text-primary)]">{c.name}</span>
            <span>
              {UNDO_VERB[c.action]}
              {own.length > 0 && !own.includes(c.name) ? " (changed later)" : ""}
            </span>
          </li>
        ))}
      </ul>
      <p>{oneEnv ? "This environment restarts once." : "The service restarts once, in every environment it runs in."}</p>
    </div>
  );
}

// RevisionGroup folds a run of consecutive config changes into one line so
// a burst of settings edits doesn't push the builds off screen.
export function RevisionGroup({
  project,
  revisions,
  canRevert,
  history,
  outcome,
}: {
  project: string;
  revisions: Revision[];
  canRevert: boolean;
  history: readonly Revision[];
  // The latest rollout's outcome, when one of these changes triggered it.
  outcome?: { id: string; outcome: RolloutOutcome } | null;
}) {
  const inGroup = outcome && revisions.some((r) => r.id === outcome.id) ? outcome : null;
  const [open, setOpen] = useState(false);
  const newest = revisions[0];
  const oldest = revisions[revisions.length - 1];
  return (
    <li>
      <button
        type="button"
        aria-expanded={open}
        onClick={() => setOpen((o) => !o)}
        className={cn(
          RAIL,
          "flex min-h-7 w-full items-center gap-3 rounded-md py-0.5 pr-3 text-left text-xs text-[var(--text-tertiary)] hover:text-[var(--text-secondary)] sm:pr-4",
        )}
      >
        <RailDot className="h-2 w-2 bg-[var(--bg-primary)] ring-1 ring-[var(--text-tertiary)]" />
        <span className="min-w-0 flex-1 truncate">
          <span className="text-[var(--text-secondary)]">{revisions.length} config changes</span>
          {" · "}
          {relativeTime(oldest.createdAt) === relativeTime(newest.createdAt)
            ? relativeTime(newest.createdAt)
            : `${relativeTime(oldest.createdAt)} – ${relativeTime(newest.createdAt)}`}
        </span>
        {inGroup && <OutcomeChip outcome={inGroup.outcome} />}
        <ChevronDown aria-hidden className={`h-3.5 w-3.5 shrink-0 transition-transform ${open ? "rotate-180" : ""}`} />
      </button>
      {open && (
        <ul>
          {revisions.map((r) => (
            <RevisionRow
              key={r.id}
              project={project}
              revision={r}
              canRevert={canRevert}
              history={history}
              outcome={inGroup?.id === r.id ? inGroup.outcome : undefined}
            />
          ))}
        </ul>
      )}
    </li>
  );
}
