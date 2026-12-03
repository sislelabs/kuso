"use client";

import { useEffect, useId, useRef, useState } from "react";
import { motion, AnimatePresence } from "motion/react";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { api } from "@/lib/api-client";
import { Input } from "@/components/ui/input";
import { Button } from "@/components/ui/button";
import { ConfirmDialog } from "@/components/shared/ConfirmDialog";
import { X, Globe, Terminal, Box, Clock, Save, Trash2, RefreshCw, Package, KeyRound } from "lucide-react";
import type { LucideIcon } from "lucide-react";
import { toast } from "sonner";
import { CronRuns } from "./CronRuns";
import { cronPath } from "@/features/services/api";
import { formatCommand } from "@/lib/command";
import { toastError } from "@/lib/errors";
import { claimEscape, escapeHandledAbove } from "@/lib/escape-layer";
import { useCanOnProject, Perms } from "@/features/auth";
import { useCanChangeService } from "@/features/services";
import { ProductionGateNote } from "@/components/shared/ProductionGateNote";
import { useModalFocus } from "@/lib/use-modal-focus";
import { cn, serviceShortName } from "@/lib/utils";
import { CommandPreview } from "@/components/shared/CommandPreview";
import { CronPicker } from "@/components/shared/CronPicker";
import { nextRuns } from "@/lib/cron-next";
import {
  onFailureForm,
  policyForm,
  projectCronPatch,
  serviceCronPatch,
  type CronForm,
  type CronOnFailureForm,
  type CronPolicy,
} from "./cronPatch";
import { CronOnFailureFields, CronPolicyFields } from "./CronPolicyFields";

// EditCronDialog opens when a CronNode is clicked. Lets the user edit
// schedule / target / suspend state, and delete the cron entirely.
//
// What's editable depends on kind:
//   http    — URL, schedule, suspend
//   command — image, command, schedule, suspend
//   service — schedule, suspend, command (the parent service supplies
//             image + envFromSecrets via SyncFromService)
//
// The CR name is immutable (rename = clone-then-delete); we don't
// expose it here. Display name is editable in a separate row so users
// can change the canvas label without touching anything load-bearing.

interface CronShape {
  metadata: { name: string };
  spec: {
    project?: string;
    kind?: string;
    service?: string;
    url?: string;
    schedule?: string;
    command?: string[];
    suspend?: boolean;
    pinImage?: boolean;
    displayName?: string;
    // Resolved runtime detail — what the pod actually runs with.
    image?: { repository?: string; tag?: string; pullPolicy?: string; pullSecret?: string };
    envFromSecrets?: string[];
    concurrencyPolicy?: string;
    activeDeadlineSeconds?: number;
    startingDeadlineSeconds?: number;
    onFailure?: { webhookURL?: string; secretRef?: { name?: string; key?: string } };
  };
}

// The registry host is noise — the image identity is owner/repo:tag. Drop the
// in-cluster registry prefix so "kuso-registry.…:5000/scubatony/internal-system"
// reads as "scubatony/internal-system".
function shortImage(repo: string): string {
  const slash = repo.indexOf("/");
  const host = slash === -1 ? "" : repo.slice(0, slash);
  return /[.:]/.test(host) ? repo.slice(slash + 1) : repo;
}

function fmtRun(d: Date): string {
  // e.g. "Wed Jul 8, 11:00 UTC"
  return (
    d.toLocaleString("en-US", {
      weekday: "short",
      month: "short",
      day: "numeric",
      hour: "2-digit",
      minute: "2-digit",
      hour12: false,
      timeZone: "UTC",
    }) + " UTC"
  );
}

interface Props {
  project: string;
  cron: CronShape | null;
  onClose: () => void;
}

const KIND_ICONS: Record<string, LucideIcon> = {
  http: Globe,
  command: Terminal,
  service: Box,
};

function shortName(project: string, fqn: string): string {
  // Project-scoped cron: "<project>-<short>"
  // Service-attached cron: "<project>-<svc>-<short>"
  // The DELETE path is /api/projects/{p}/crons/{tail} for project
  // crons; the per-service variant uses a different route entirely.
  // We always pass the FULL tail (everything after "<project>-") to
  // the project-scope DELETE since that's what server's
  // DeleteProject expects.
  const prefix = project + "-";
  return fqn.startsWith(prefix) ? fqn.slice(prefix.length) : fqn;
}

export function EditCronDialog({ project, cron, onClose }: Props) {
  // Local state mirrors the form. Re-baselined when the parent swaps
  // cron prop (different node clicked) or refetch lands fresh data.
  const [displayName, setDisplayName] = useState("");
  const [schedule, setSchedule] = useState("0 3 * * *");
  const [url, setUrl] = useState("");
  const [imageRepo, setImageRepo] = useState("");
  const [imageTag, setImageTag] = useState("latest");
  const [cmd, setCmd] = useState("");
  const [suspend, setSuspend] = useState(false);
  const [pinImage, setPinImage] = useState(false);
  const [confirmDelete, setConfirmDelete] = useState(false);
  const [policy, setPolicy] = useState<CronPolicy>(policyForm());
  const [onFailure, setOnFailure] = useState<CronOnFailureForm>(onFailureForm());

  useEffect(() => {
    if (!cron) return;
    setDisplayName(cron.spec.displayName ?? "");
    setSchedule(cron.spec.schedule ?? "0 3 * * *");
    setUrl(cron.spec.url ?? "");
    setSuspend(!!cron.spec.suspend);
    setPinImage(!!cron.spec.pinImage);
    setCmd(formatCommand(cron.spec.command ?? []));
    setImageRepo(cron.spec.image?.repository ?? "");
    setImageTag(cron.spec.image?.tag ?? "latest");
    setPolicy(policyForm(cron.spec));
    setOnFailure(onFailureForm(cron.spec.onFailure));
  }, [cron]);

  const qc = useQueryClient();
  const canRun = useCanOnProject(project, Perms.Deploy);

  const isProjectScoped = cron
    ? !cron.spec.service || (cron.spec.kind ?? "service") !== "service"
    : false;
  const tail = cron ? shortName(project, cron.metadata.name) : "";
  // A project cron is production's; a service's is in its service's environment.
  const canWrite = useCanChangeService(project, isProjectScoped ? "" : serviceShortName(project, cron?.spec.service ?? ""));

  const save = useMutation({
    mutationFn: async () => {
      if (!cron) throw new Error("no cron");
      // Two surfaces:
      //   project-scoped (kind=http / kind=command): PATCH /api/
      //     projects/{p}/crons/{name} — preserves CR identity so
      //     helm-operator does an in-place update (no gap where
      //     the cronjob is missing).
      //   service-attached (kind=service): PATCH /api/.../services/
      //     {svc}/crons/{name} — the existing endpoint that knows
      //     how to re-resolve image + envFromSecrets from the
      //     parent service.
      const form: CronForm = {
        kind: (cron.spec.kind ?? "service").toLowerCase(),
        displayName,
        schedule,
        suspend,
        pinImage,
        url,
        imageRepo,
        imageTag,
        cmd,
        initialCommand: cron.spec.command ?? [],
        policy,
        initialPolicy: policyForm(cron.spec),
        onFailure,
        initialOnFailure: onFailureForm(cron.spec.onFailure),
      };
      if (isProjectScoped) {
        return api(
          `/api/projects/${encodeURIComponent(project)}/crons/${encodeURIComponent(tail)}`,
          { method: "PATCH", body: projectCronPatch(form, cron.spec.image) },
        );
      }
      // Service-attached cron: PATCH the existing endpoint.
      const svc = cron.spec.service ?? "";
      const cronShort = shortName(project + "-" + svc.replace(project + "-", ""), cron.metadata.name);
      return api(
        `/api/projects/${encodeURIComponent(project)}/services/${encodeURIComponent(svc)}/crons/${encodeURIComponent(cronShort)}`,
        { method: "PATCH", body: serviceCronPatch(form) },
      );
    },
    onSuccess: () => {
      toast.success("Cron saved");
      qc.invalidateQueries({ queryKey: ["projects", project] });
      qc.invalidateQueries({ queryKey: ["projects", project, "crons"] });
      onClose();
    },
    onError: (e) => toastError(e, "Save failed"),
  });

  const del = useMutation({
    mutationFn: async () => {
      if (!cron) throw new Error("no cron");
      if (isProjectScoped) {
        return api(
          `/api/projects/${encodeURIComponent(project)}/crons/${encodeURIComponent(tail)}`,
          { method: "DELETE" },
        );
      }
      const svc = cron.spec.service ?? "";
      const cronShort = shortName(project + "-" + svc.replace(project + "-", ""), cron.metadata.name);
      return api(
        `/api/projects/${encodeURIComponent(project)}/services/${encodeURIComponent(svc)}/crons/${encodeURIComponent(cronShort)}`,
        { method: "DELETE" },
      );
    },
    onSuccess: () => {
      toast.success("Cron deleted");
      qc.invalidateQueries({ queryKey: ["projects", project] });
      qc.invalidateQueries({ queryKey: ["projects", project, "crons"] });
      setConfirmDelete(false);
      onClose();
    },
    onError: (e) => toastError(e, "Delete failed"),
  });

  // Sync image — re-resolve the parent service's CURRENT production image tag +
  // envFromSecrets and repin the cron. Service-kind crons pin the tag at create
  // time and DON'T follow later deploys, so this is how you point one at a fresh
  // build. (kind=command / kind=http carry their own image, so no sync.)
  const sync = useMutation({
    mutationFn: async () => {
      if (!cron) throw new Error("no cron");
      const svc = cron.spec.service ?? "";
      const cronShort = shortName(project + "-" + svc.replace(project + "-", ""), cron.metadata.name);
      return api(
        `/api/projects/${encodeURIComponent(project)}/services/${encodeURIComponent(svc)}/crons/${encodeURIComponent(cronShort)}/sync`,
        { method: "POST" },
      );
    },
    onSuccess: () => {
      toast.success("Synced to the service's current image");
      qc.invalidateQueries({ queryKey: ["projects", project] });
      qc.invalidateQueries({ queryKey: ["projects", project, "crons"] });
    },
    onError: (e) => toastError(e, "Sync failed"),
  });

  const panelRef = useRef<HTMLDivElement>(null);
  const titleId = useId();
  const open = !!cron;
  useModalFocus(open, panelRef);
  useEffect(() => {
    if (!open) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== "Escape" || escapeHandledAbove(e, panelRef.current)) return;
      claimEscape(e);
      onClose();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [open, onClose]);

  if (!cron) return null;
  const kind = (cron.spec.kind ?? "service").toLowerCase();
  const Icon = KIND_ICONS[kind] ?? Clock;
  const cronTail = tail || cron.metadata.name;

  // Resolved runtime facts for the read-only "Runs from" block. The image/env
  // come off the CR (server bakes them in for kind=service); the upcoming runs
  // are computed from the (possibly just-edited) schedule so the preview tracks
  // the picker live.
  const img = cron.spec.image;
  const imageLabel =
    kind === "http"
      ? "kuso-backup (curl runtime)"
      : img?.repository
        ? `${shortImage(img.repository)}${img.tag ? `:${img.tag}` : ""}`
        : "—";
  const secrets = cron.spec.envFromSecrets ?? [];
  const upcoming = nextRuns(schedule.trim(), 3);
  const concurrency = cron.spec.concurrencyPolicy || "Forbid";
  const deadline = cron.spec.activeDeadlineSeconds;

  return (
    <AnimatePresence>
      {cron && (
        <div className="fixed inset-0 m-0 z-[55] flex" role="dialog" aria-modal="true" aria-labelledby={titleId}>
          {/* Backdrop — same shape as ServiceOverlay so the cron
              edit feels like the same kind of object the user is
              editing as a service: a slide-from-right side panel,
              not a centred modal. */}
          <motion.button
            type="button"
            aria-label="Close"
            tabIndex={-1}
            onClick={onClose}
            initial={{ opacity: 0 }}
            animate={{ opacity: 1 }}
            exit={{ opacity: 0 }}
            transition={{ duration: 0.15 }}
            className="absolute inset-0 bg-[var(--scrim)] backdrop-blur-[2px]"
          />
          <motion.div
            ref={panelRef}
            initial={{ x: "100%" }}
            animate={{ x: 0 }}
            exit={{ x: "100%" }}
            transition={{ type: "spring", stiffness: 320, damping: 34, mass: 0.8 }}
            className="relative z-10 ml-auto flex h-full w-full flex-col bg-[var(--bg-primary)] shadow-[var(--shadow-lg)] border-l border-[var(--border-subtle)] sm:max-w-lg"
          >
            <header className="flex items-start justify-between gap-3 border-b border-[var(--border-subtle)] px-4 py-3">
              <div className="flex min-w-0 items-start gap-2">
                <Icon className="mt-0.5 h-4 w-4 shrink-0 text-[var(--text-tertiary)]" />
                <div className="min-w-0">
                  <h2 id={titleId} className="truncate font-heading text-base font-semibold tracking-tight">
                    {displayName.trim() || cronTail}
                  </h2>
                  <p className="mt-0.5 truncate font-mono text-xs text-[var(--text-tertiary)]">
                    {project} · {cronTail} · {kind}
                  </p>
                </div>
              </div>
              <button
                type="button"
                onClick={onClose}
                aria-label="Close"
                className="rounded-md p-1 text-[var(--text-tertiary)] hover:bg-[var(--bg-tertiary)] hover:text-[var(--text-primary)]"
              >
                <X className="h-4 w-4" />
              </button>
            </header>

            <div className="flex-1 space-y-4 overflow-y-auto px-4 py-4">
              <CronRuns project={project} path={cronPath(project, cron)} canRun={canRun} />
              {!canWrite && <ProductionGateNote project={project} />}

              <fieldset disabled={!canWrite} className="min-w-0 space-y-4">

              <div>
                <label htmlFor="cron-edit-label" className="text-xs font-medium text-[var(--text-tertiary)]">
                  Label
                </label>
                <Input
                  id="cron-edit-label"
                  value={displayName}
                  onChange={(e) => setDisplayName(e.target.value)}
                  placeholder={cronTail}
                  className="mt-1 h-7 text-xs"
                  spellCheck={false}
                />
              </div>

              <div>
                <p className="text-xs font-medium text-[var(--text-tertiary)]">Schedule</p>
                <div className="mt-1.5">
                  <CronPicker value={schedule} onChange={setSchedule} />
                </div>
                {upcoming.length > 0 ? (
                  <p className="mt-1.5 font-mono text-xs text-[var(--text-tertiary)]">
                    next: {fmtRun(upcoming[0])}
                    {upcoming[1] ? ` · then ${fmtRun(upcoming[1])}` : ""}
                  </p>
                ) : (
                  <p className="mt-1.5 font-mono text-xs text-[var(--warning)]">
                    couldn&apos;t parse this schedule — double-check the 5 fields
                  </p>
                )}
              </div>

              {/* Runs from — read-only resolved runtime. The one piece of info
                  people ask for first ("which container / image is this?") plus
                  the injected secrets, concurrency, and timeout, so the dialog
                  answers "what will actually run" without leaving the page. */}
              <div className="rounded-md border border-[var(--border-subtle)] bg-[var(--bg-secondary)] px-3 py-2.5">
                <div className="mb-2 flex items-center justify-between">
                  <span className="text-xs font-medium text-[var(--text-tertiary)]">
                    runs from
                  </span>
                  {kind === "service" && (
                    <button
                      type="button"
                      onClick={() => sync.mutate()}
                      disabled={sync.isPending || save.isPending || del.isPending}
                      title="Re-pin to the service's current production image + secrets"
                      className="flex items-center gap-1 rounded px-1.5 py-0.5 text-xs font-medium text-[var(--text-secondary)] hover:bg-[var(--bg-tertiary)] hover:text-[var(--text-primary)] disabled:opacity-40"
                    >
                      <RefreshCw className={cn("h-3 w-3", sync.isPending && "animate-spin")} />
                      {sync.isPending ? "Syncing…" : "Sync image"}
                    </button>
                  )}
                </div>

                <dl className="space-y-1.5 text-xs">
                  <div className="flex items-start gap-2">
                    <dt className="flex w-[5.25rem] shrink-0 items-start gap-2 text-[var(--text-tertiary)]">
                      <Package aria-hidden className="mt-0.5 h-3 w-3 shrink-0" />
                      image
                    </dt>
                    <dd className="min-w-0 break-all font-mono text-[var(--text-secondary)]">{imageLabel}</dd>
                  </div>

                  <div className="flex items-start gap-2">
                    <dt className="flex w-[5.25rem] shrink-0 items-start gap-2 text-[var(--text-tertiary)]">
                      <Terminal aria-hidden className="mt-0.5 h-3 w-3 shrink-0" />
                      command
                    </dt>
                    <dd className="min-w-0 break-all font-mono text-[var(--text-secondary)]">
                      {kind === "http" ? `curl ${url || cron.spec.url || "—"}` : cmd.trim() || "—"}
                    </dd>
                  </div>

                  {secrets.length > 0 && (
                    <div className="flex items-start gap-2">
                      <dt className="flex w-[5.25rem] shrink-0 items-start gap-2 text-[var(--text-tertiary)]">
                        <KeyRound aria-hidden className="mt-0.5 h-3 w-3 shrink-0" />
                        env from
                      </dt>
                      <dd className="flex min-w-0 flex-wrap gap-1">
                        {secrets.map((s) => (
                          <span
                            key={s}
                            className="rounded bg-[var(--bg-tertiary)] px-1.5 py-0.5 font-mono text-xs text-[var(--text-secondary)]"
                          >
                            {s}
                          </span>
                        ))}
                      </dd>
                    </div>
                  )}

                  <div className="flex items-start gap-2">
                    <dt className="flex w-[5.25rem] shrink-0 items-start gap-2 text-[var(--text-tertiary)]">
                      <Clock aria-hidden className="mt-0.5 h-3 w-3 shrink-0" />
                      policy
                    </dt>
                    <dd className="min-w-0 font-mono text-[var(--text-secondary)]">
                      {concurrency}
                      {deadline ? ` · timeout ${deadline}s` : ""}
                    </dd>
                  </div>
                </dl>

                {kind === "service" && (
                  <p className="mt-2 border-t border-[var(--border-subtle)] pt-2 text-xs leading-relaxed text-[var(--text-tertiary)]">
                    Image + env are inherited from{" "}
                    <span className="font-mono text-[var(--text-secondary)]">{serviceShortName(project, cron.spec.service ?? "")}</span>.{" "}
                    {pinImage ? (
                      <>
                        The image is <span className="font-medium text-[var(--text-secondary)]">pinned</span> — it stays
                        on this build until you hit{" "}
                        <span className="font-medium text-[var(--text-secondary)]">Sync image</span> or unpin.
                      </>
                    ) : (
                      <>
                        The image <span className="font-medium text-[var(--text-secondary)]">follows every deploy</span>{" "}
                        of that service automatically; <span className="font-medium text-[var(--text-secondary)]">Sync image</span>{" "}
                        is only needed to pull env changes early.
                      </>
                    )}
                  </p>
                )}
              </div>

              {kind === "http" && (
                <div>
                  <label htmlFor="cron-edit-url" className="text-xs font-medium text-[var(--text-tertiary)]">
                    URL
                  </label>
                  <Input
                    id="cron-edit-url"
                    value={url}
                    onChange={(e) => setUrl(e.target.value)}
                    placeholder="https://api.example.com/cron/cleanup"
                    className="mt-1 h-7 font-mono text-xs"
                    spellCheck={false}
                  />
                </div>
              )}

              {kind === "command" && (
                <>
                  <div className="grid grid-cols-1 gap-2 sm:grid-cols-[1fr_120px]">
                    <div>
                      <label htmlFor="cron-edit-image" className="text-xs font-medium text-[var(--text-tertiary)]">
                        Image
                      </label>
                      <Input
                        id="cron-edit-image"
                        value={imageRepo}
                        onChange={(e) => setImageRepo(e.target.value)}
                        placeholder="ghcr.io/owner/repo"
                        className="mt-1 h-7 font-mono text-xs"
                        spellCheck={false}
                      />
                    </div>
                    <div>
                      <label htmlFor="cron-edit-tag" className="text-xs font-medium text-[var(--text-tertiary)]">
                        Tag
                      </label>
                      <Input
                        id="cron-edit-tag"
                        value={imageTag}
                        onChange={(e) => setImageTag(e.target.value)}
                        placeholder="latest"
                        className="mt-1 h-7 font-mono text-xs"
                        spellCheck={false}
                      />
                    </div>
                  </div>
                  <div>
                    <label htmlFor="cron-edit-command" className="text-xs font-medium text-[var(--text-tertiary)]">
                      Command
                    </label>
                    <Input
                      id="cron-edit-command"
                      value={cmd}
                      onChange={(e) => setCmd(e.target.value)}
                      placeholder='sh -c "rake cleanup"'
                      className="mt-1 h-7 font-mono text-xs"
                      spellCheck={false}
                    />
                    <CommandPreview value={cmd} />
                  </div>
                </>
              )}

              {kind === "service" && (
                <div>
                  <label htmlFor="cron-edit-command-2" className="text-xs font-medium text-[var(--text-tertiary)]">
                    Command
                  </label>
                  <Input
                    id="cron-edit-command-2"
                    value={cmd}
                    onChange={(e) => setCmd(e.target.value)}
                    placeholder="rails runner Cleanup.run"
                    className="mt-1 h-7 font-mono text-xs"
                    spellCheck={false}
                  />
                  <CommandPreview value={cmd} />
                </div>
              )}

              {kind === "service" && (
                <label className={cn(
                  "flex cursor-pointer items-center gap-2 rounded-md border px-3 py-2 text-xs",
                  pinImage
                    ? "border-[var(--warning)]/40 bg-[var(--warning-subtle)]"
                    : "border-[var(--border-subtle)] bg-[var(--bg-secondary)]",
                )}>
                  <input
                    type="checkbox"
                    checked={pinImage}
                    onChange={(e) => setPinImage(e.target.checked)}
                    className="h-3.5 w-3.5 cursor-pointer accent-[var(--accent)]"
                  />
                  <span>
                    Pin the image — stay on the current build instead of following{" "}
                    {cron.spec.service ? serviceShortName(project, cron.spec.service) : "the service"}&apos;s deploys. Use when this job must run a
                    known-good build rather than whatever shipped that day.
                  </span>
                </label>
              )}

              <label className={cn(
                "flex cursor-pointer items-center gap-2 rounded-md border px-3 py-2 text-xs",
                suspend
                  ? "border-[var(--warning)]/40 bg-[var(--warning-subtle)]"
                  : "border-[var(--border-subtle)] bg-[var(--bg-secondary)]",
              )}>
                <input
                  type="checkbox"
                  checked={suspend}
                  onChange={(e) => setSuspend(e.target.checked)}
                  className="h-3.5 w-3.5 cursor-pointer accent-[var(--accent)]"
                />
                <span>
                  Pause this cron — schedule stays saved but no Jobs run until
                  unpaused.
                </span>
              </label>

              <CronPolicyFields value={policy} onChange={setPolicy} />

              {isProjectScoped && (
                <CronOnFailureFields value={onFailure} onChange={setOnFailure} project={project} />
              )}
              </fieldset>
            </div>

            <footer className="flex items-center justify-between gap-2 border-t border-[var(--border-subtle)] px-4 py-3">
              <Button
                variant="ghost"
                size="sm"
                type="button"
                onClick={() => setConfirmDelete(true)}
                disabled={!canWrite || save.isPending || del.isPending}
                className="text-[var(--error)] hover:text-[var(--error)]"
              >
                <Trash2 className="h-3.5 w-3.5" />
                Delete
              </Button>
              <div className="flex items-center gap-2">
                <Button
                  variant="ghost"
                  size="sm"
                  onClick={onClose}
                  disabled={save.isPending || del.isPending}
                >
                  Cancel
                </Button>
                <Button
                  size="sm"
                  onClick={() => save.mutate()}
                  disabled={!canWrite || save.isPending || del.isPending}
                >
                  <Save className="h-3 w-3" />
                  {save.isPending ? "Saving…" : "Save"}
                </Button>
              </div>
            </footer>
          </motion.div>

          <ConfirmDialog
            open={confirmDelete}
            title="Delete this cron?"
            destructive
            confirmLabel={del.isPending ? "Deleting…" : "Delete"}
            pending={del.isPending}
            body={
              <p className="text-xs text-[var(--text-secondary)]">
                Its schedule and run history are removed, and a run in progress is stopped.
              </p>
            }
            onConfirm={() => del.mutate()}
            onCancel={() => {
              if (!del.isPending) setConfirmDelete(false);
            }}
          />
        </div>
      )}
    </AnimatePresence>
  );
}
