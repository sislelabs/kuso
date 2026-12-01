"use client";

import { useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { ArrowUpRight } from "lucide-react";
import { toast } from "sonner";
import { Button } from "@/components/ui/button";
import { ConfirmDialog } from "@/components/shared/ConfirmDialog";
import { Perms, useCanOnProject } from "@/features/auth";
import { promotableFrom, usePromoteImage } from "@/features/services";
import { snapshotRollout, trackRollout } from "@/features/projects/rolloutToast";
import { toastError } from "@/lib/errors";
import type { KusoEnvironment } from "@/types/projects";

// PromoteControl moves the exact image this environment runs to production.
// It renders nothing where there is nothing to promote.
export function PromoteControl({
  project,
  service,
  env,
  canWrite,
}: {
  project: string;
  service: string;
  env?: KusoEnvironment;
  canWrite: boolean;
}) {
  const source = promotableFrom(project, service, env);
  const promote = usePromoteImage(project, source?.service ?? service);
  const qc = useQueryClient();
  const [open, setOpen] = useState(false);
  const canProduction = useCanOnProject(project, Perms.ServicesWrite, "production");
  if (!source || !canWrite || !canProduction) return null;

  const run = async () => {
    try {
      const snap = await snapshotRollout(project, source.service, "production");
      const out = await promote.mutateAsync({ from: source.from });
      setOpen(false);
      if (out.unchanged) {
        toast.success(`Production already runs ${out.image}`);
        return;
      }
      trackRollout(snap, {
        label: `${source.service} in production`,
        qc,
        startedText: out.pending ? `${out.image} deploys to production once its release hook succeeds` : `Promoting ${out.image} to production`,
      });
    } catch (e) {
      toastError(e, "Couldn't promote the image");
    }
  };

  return (
    <>
      <Button size="sm" variant="secondary" className="h-7 px-2.5 text-xs" disabled={promote.isPending} onClick={() => setOpen(true)}>
        <ArrowUpRight className="h-3 w-3" />
        {promote.isPending ? "Promoting…" : "Promote to production…"}
      </Button>
      <ConfirmDialog
        open={open}
        title={`Promote ${source.from} to production?`}
        destructive={false}
        confirmLabel="Promote"
        pending={promote.isPending}
        body={
          <span>
            Production switches to exactly the image {source.from} runs now
            {source.tag ? (
              <>
                {" "}
                (<span className="break-all font-mono text-[var(--text-primary)]">{source.tag}</span>)
              </>
            ) : null}
            . Nothing is rebuilt, and production&apos;s release hook runs first if it has one. Roll it back from production&apos;s deployments.
          </span>
        }
        onConfirm={() => void run()}
        onCancel={() => setOpen(false)}
      />
    </>
  );
}
