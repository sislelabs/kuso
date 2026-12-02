"use client";

import { useState } from "react";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { api } from "@/lib/api-client";
import { Input } from "@/components/ui/input";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogTitle } from "@/components/ui/dialog";
import { X, Plus, Globe, Terminal } from "lucide-react";
import { toast } from "sonner";
import { parseCommand, requireCommand } from "@/lib/command";
import { toastError } from "@/lib/errors";
import { cn } from "@/lib/utils";
import { CommandPreview } from "@/components/shared/CommandPreview";
import { useFieldErrors } from "@/lib/use-field-errors";
import { FieldError } from "@/components/ui/field-error";
import { CronPicker } from "@/components/shared/CronPicker";
import { CronOnFailureFields, CronPolicyFields } from "./CronPolicyFields";
import { onFailureCreateField, onFailureForm, policyCreateFields, policyForm } from "./cronPatch";

interface Props {
  project: string;
  open: boolean;
  onClose: () => void;
}

// AddCronDialog opens from the canvas right-click menu. Two flavours:
//
//   http    → runs `curl <url>` on schedule. Useful for hitting a
//             /healthz endpoint, pinging a sibling service, calling
//             out to a webhook. The kuso-backup image already has
//             curl + ca-certificates baked in so no user image is
//             needed.
//
//   command → runs a user-supplied image with a user-supplied argv.
//             Useful for one-off scripts that don't belong to any
//             specific service ("delete users older than 90 days").
//
// Service-attached crons (the legacy kind) still live on the per-
// service Crons tab — those reuse a sibling service's image and
// envFromSecrets, so the right surface is the service overlay.
type Kind = "http" | "command";

export function AddCronDialog({ project, open, onClose }: Props) {
  const [kind, setKind] = useState<Kind>("http");
  const [name, setName] = useState("");
  const [displayName, setDisplayName] = useState("");
  const [schedule, setSchedule] = useState("0 3 * * *");
  const [url, setUrl] = useState("");
  const [imageRepo, setImageRepo] = useState("");
  const [imageTag, setImageTag] = useState("latest");
  const [cmd, setCmd] = useState("");
  const [suspend, setSuspend] = useState(false);
  const [policy, setPolicy] = useState(policyForm());
  const [onFailure, setOnFailure] = useState(onFailureForm());

  const qc = useQueryClient();

  const create = useMutation({
    mutationFn: async () => {
      const body: {
        name: string;
        displayName?: string;
        kind: Kind;
        schedule: string;
        url?: string;
        image?: { repository: string; tag?: string };
        command?: string[];
        suspend?: boolean;
      } & Record<string, unknown> = {
        name: name.trim(),
        displayName: displayName.trim() || undefined,
        kind,
        schedule: schedule.trim(),
        ...(suspend ? { suspend: true } : {}),
        ...policyCreateFields(policy),
        ...onFailureCreateField(onFailure),
      };
      if (kind === "http") {
        body.url = url.trim();
      } else {
        body.image = {
          repository: imageRepo.trim(),
          ...(imageTag.trim() ? { tag: imageTag.trim() } : {}),
        };
        body.command = cmd.trim() ? requireCommand(cmd) : [];
      }
      return api(`/api/projects/${encodeURIComponent(project)}/crons`, {
        method: "POST",
        body,
      });
    },
    onSuccess: () => {
      toast.success(`Cron "${name}" added`);
      qc.invalidateQueries({ queryKey: ["projects", project] });
      qc.invalidateQueries({ queryKey: ["projects", project, "crons"] });
      onClose();
      // Reset for the next open.
      setName("");
      setDisplayName("");
      setUrl("");
      setImageRepo("");
      setImageTag("latest");
      setCmd("");
      setSuspend(false);
      setPolicy(policyForm());
      setOnFailure(onFailureForm());
    },
    onError: (e) => toastError(e, "Failed to add cron"),
  });

  const f = useFieldErrors<"name" | "schedule" | "url" | "image" | "command">();

  const onSubmit = () => {
    const n = name.trim();
    const parsed = parseCommand(cmd);
    const ok = f.check({
      name: !n
        ? "Give the cron a name"
        : !/^[a-z0-9](?:[a-z0-9-]{0,30}[a-z0-9])?$/.test(n) &&
          "Use lowercase letters, digits and dashes, at most 32 characters",
      schedule: !schedule.trim() && "Enter a cron expression",
      url: kind === "http" && !url.trim() && "Enter the URL to call",
      image: kind === "command" && !imageRepo.trim() && "Enter the image to run",
      command: kind === "command" && (!cmd.trim() ? "Enter the command to run" : parsed.kind === "error" && parsed.error),
    });
    if (ok) create.mutate();
  };

  // A half-filled form shouldn't vanish on a stray backdrop click.
  const dirty = !!(name.trim() || displayName.trim() || url.trim() || imageRepo.trim() || cmd.trim());

  return (
    <Dialog
      open={open}
      onOpenChange={(next) => {
        if (!next && !create.isPending) onClose();
      }}
      disablePointerDismissal={dirty || create.isPending}
    >
      <DialogContent
        showCloseButton={false}
        className="flex max-h-[calc(100dvh-2rem)] flex-col gap-0 overflow-hidden p-0 sm:max-w-lg"
      >
        <form
          noValidate
          className="flex min-h-0 flex-1 flex-col short:overflow-y-auto"
          onSubmit={(e) => {
            e.preventDefault();
            if (!create.isPending) onSubmit();
          }}
        >
            <header className="flex shrink-0 items-start justify-between gap-3 border-b border-[var(--border-subtle)] px-5 py-3.5">
              <div>
                <DialogTitle className="font-heading text-base font-semibold tracking-tight">
                  Add cron job
                </DialogTitle>
                <DialogDescription className="mt-0.5 text-xs text-[var(--text-secondary)]">
                  A recurring job in <span className="font-mono">{project}</span>.
                </DialogDescription>
              </div>
              <button
                type="button"
                onClick={onClose}
                disabled={create.isPending}
                aria-label="Close"
                className="rounded-md p-1 text-[var(--text-tertiary)] hover:bg-[var(--bg-tertiary)] hover:text-[var(--text-primary)]"
              >
                <X className="h-4 w-4" />
              </button>
            </header>

            <div className="min-h-0 flex-1 space-y-4 overflow-y-auto overscroll-contain px-5 py-4 short:flex-none short:overflow-visible">
              {/* Kind picker */}
              <div className="grid grid-cols-2 gap-2">
                <KindTile
                  selected={kind === "http"}
                  onClick={() => setKind("http")}
                  icon={Globe}
                  label="HTTP probe"
                  hint="Call a URL on a schedule"
                />
                <KindTile
                  selected={kind === "command"}
                  onClick={() => setKind("command")}
                  icon={Terminal}
                  label="Command"
                  hint="Run an image with arguments"
                />
              </div>

              <div className="grid grid-cols-2 gap-2">
                <div>
                  <label htmlFor="cron-new-name" className="text-xs font-medium text-[var(--text-tertiary)]">
                    Name
                  </label>
                  <Input
                    id="cron-new-name"
                    value={name}
                    onChange={(e) => setName(e.target.value)}
                    placeholder="nightly-cleanup"
                    className="mt-1 h-8 font-mono text-xs md:text-xs"
                    spellCheck={false}
                    {...f.field("name")}
                  />
                  <FieldError {...f.error("name")} />
                </div>
                <div>
                  <label htmlFor="cron-new-label" className="text-xs font-medium text-[var(--text-tertiary)]">
                    Label (optional)
                  </label>
                  <Input
                    id="cron-new-label"
                    value={displayName}
                    onChange={(e) => setDisplayName(e.target.value)}
                    placeholder="Nightly Cleanup"
                    className="mt-1 h-8 text-xs md:text-xs"
                    spellCheck={false}
                  />
                </div>
              </div>

              <div>
                <p className="text-xs font-medium text-[var(--text-tertiary)]">Schedule</p>
                <div className="mt-1.5">
                  <CronPicker value={schedule} onChange={setSchedule} customInputProps={f.field("schedule")} />
                  <FieldError {...f.error("schedule")} />
                </div>
              </div>

              {kind === "http" && (
                <div>
                  <label htmlFor="cron-new-url" className="text-xs font-medium text-[var(--text-tertiary)]">
                    URL
                  </label>
                  <Input
                    id="cron-new-url"
                    value={url}
                    onChange={(e) => setUrl(e.target.value)}
                    placeholder="https://api.example.com/cron/cleanup"
                    className="mt-1 h-8 font-mono text-xs md:text-xs"
                    spellCheck={false}
                    {...f.field("url", "cron-new-url-hint")}
                  />
                  <FieldError {...f.error("url")} />
                  <p id="cron-new-url-hint" className="mt-1 text-xs text-[var(--text-tertiary)]">
                    Cron fails on non-2xx. Add auth via the URL (token query
                    string). To call a service of this project, use its
                    in-cluster address:{" "}
                    <code className="break-all">{`http://${project}-<service>-production/cron/...`}</code>.
                    References like <code>{"${{ web.URL }}"}</code> aren&apos;t
                    resolved here.
                  </p>
                </div>
              )}

              {kind === "command" && (
                <>
                  <div className="grid grid-cols-[1fr_120px] gap-2">
                    <div>
                      <label htmlFor="cron-new-image" className="text-xs font-medium text-[var(--text-tertiary)]">
                        Image
                      </label>
                      <Input
                        id="cron-new-image"
                        value={imageRepo}
                        onChange={(e) => setImageRepo(e.target.value)}
                        placeholder="ghcr.io/owner/repo"
                        className="mt-1 h-8 font-mono text-xs md:text-xs"
                        spellCheck={false}
                        {...f.field("image")}
                      />
                      <FieldError {...f.error("image")} />
                    </div>
                    <div>
                      <label htmlFor="cron-new-tag" className="text-xs font-medium text-[var(--text-tertiary)]">
                        Tag
                      </label>
                      <Input
                        id="cron-new-tag"
                        value={imageTag}
                        onChange={(e) => setImageTag(e.target.value)}
                        placeholder="latest"
                        className="mt-1 h-8 font-mono text-xs md:text-xs"
                        spellCheck={false}
                      />
                    </div>
                  </div>
                  <div>
                    <label htmlFor="cron-new-command" className="text-xs font-medium text-[var(--text-tertiary)]">
                      Command
                    </label>
                    <Input
                      id="cron-new-command"
                      value={cmd}
                      onChange={(e) => setCmd(e.target.value)}
                      placeholder='sh -c "rake cleanup"'
                      className="mt-1 h-8 font-mono text-xs md:text-xs"
                      spellCheck={false}
                      {...f.field("command", "cron-new-command-hint")}
                    />
                    <FieldError {...f.error("command")} />
                    <div id="cron-new-command-hint"><CommandPreview value={cmd} /></div>
                  </div>
                </>
              )}

              <CronPolicyFields value={policy} onChange={setPolicy} />
              <CronOnFailureFields value={onFailure} onChange={setOnFailure} project={project} />
              <label className="flex cursor-pointer items-center gap-2 text-xs text-[var(--text-secondary)]">
                <input
                  type="checkbox"
                  checked={suspend}
                  onChange={(e) => setSuspend(e.target.checked)}
                  className="h-3.5 w-3.5 cursor-pointer accent-[var(--accent)]"
                />
                Create paused: nothing runs until you unpause it
              </label>
            </div>

            <footer className="flex shrink-0 items-center justify-end gap-2 border-t border-[var(--border-subtle)] px-5 py-3">
              <Button type="button" variant="ghost" size="sm" onClick={onClose} disabled={create.isPending}>
                Cancel
              </Button>
              <Button type="submit" size="sm" disabled={create.isPending}>
                <Plus className="h-3 w-3" />
                {create.isPending ? "Adding…" : "Add cron job"}
              </Button>
            </footer>
        </form>
      </DialogContent>
    </Dialog>
  );
}

function KindTile({
  selected,
  onClick,
  icon: Icon,
  label,
  hint,
}: {
  selected: boolean;
  onClick: () => void;
  icon: typeof Globe;
  label: string;
  hint: string;
}) {
  return (
    <button
      type="button"
      aria-pressed={selected}
      onClick={onClick}
      className={cn(
        "flex flex-col items-start gap-1 rounded-md border px-3 py-2 text-left transition-colors",
        selected
          ? "border-[var(--accent)]/60 bg-[var(--accent)]/10"
          : "border-[var(--border-subtle)] bg-[var(--bg-secondary)] hover:border-[var(--border-default)]",
      )}
    >
      <Icon className={cn("h-4 w-4", selected ? "text-[var(--accent)]" : "text-[var(--text-tertiary)]")} />
      <span className="text-xs font-medium">{label}</span>
      <span className="text-xs text-[var(--text-secondary)]">{hint}</span>
    </button>
  );
}
