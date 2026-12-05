"use client";

import { useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { ArrowUpRight } from "lucide-react";
import { toast } from "sonner";
import { Button } from "@/components/ui/button";
import { ConfirmDialog } from "@/components/shared/ConfirmDialog";
import { Perms, useCanOnProject } from "@/features/auth";
import { buildBlock, promotableFrom, promotionNeedsForce, usePromoteImage, useService, useTriggerBuild } from "@/features/services";
import { snapshotRollout, trackRollout } from "@/features/projects/rolloutToast";
import { describeError, toastError } from "@/lib/errors";
import { useServingRevert, withoutRegistry } from "@/features/revisions";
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
  const rebuild = useTriggerBuild(project, source?.service ?? service);
  const target = useService(project, source?.service ?? service);
  // A service kuso doesn't build (an image, a worker) has nothing to rebuild.
  const canRebuild = !!target.data && !buildBlock(target.data.spec);
  const qc = useQueryClient();
  const [open, setOpen] = useState(false);
  // Why the server refused to move the image unchanged; the dialog then
  // offers the two ways on instead of ending in a toast.
  const [blocked, setBlocked] = useState<string | null>(null);
  const canProduction = useCanOnProject(project, Perms.Deploy, "production");
  // The server takes force from project admins only.
  const canForce = useCanOnProject(project, Perms.SecretsRead, "production");
  // What the env serves can be older than its image: a newer one that
  // never came up healthy. Read only while the dialog is open.
  const serving = useServingRevert(project, source?.service ?? service, open ? source?.from : undefined);
  if (!source || !canWrite || !canProduction) return null;
  const servingImage = serving.data?.servingImage ? withoutRegistry(serving.data.servingImage) : undefined;
  const servingTag = servingImage && !servingImage.includes("@") ? servingImage.slice(servingImage.lastIndexOf(":") + 1) : undefined;
  const notServing = !!servingTag && !!source.tag && servingTag !== source.tag;

  const close = () => {
    setOpen(false);
    setBlocked(null);
  };

  const run = async (force: boolean) => {
    try {
      const snap = await snapshotRollout(project, source.service, "production");
      const out = await promote.mutateAsync({ from: source.from, ...(force ? { force: true } : {}) });
      close();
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
      if (!force && promotionNeedsForce(e)) {
        setBlocked(describeError(e, "The image can't move to production unchanged"));
        return;
      }
      toastError(e, "Couldn't promote the image");
    }
  };

  const rebuildProduction = async () => {
    try {
      await rebuild.mutateAsync({});
      close();
      toast.success(`Building ${source.service} for production`);
    } catch (e) {
      toastError(e, "Couldn't start the build");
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
        title={blocked ? `${source.from}'s image can't move unchanged` : `Promote ${source.from} to production?`}
        destructive={false}
        confirmLabel={blocked ? (canForce ? "Promote anyway" : canRebuild ? "Rebuild for production" : "Close") : notServing ? "Close" : "Promote"}
        pending={promote.isPending || rebuild.isPending}
        body={
          blocked ? (
            <span className="space-y-2">
              <span className="block break-words">{blocked}</span>
              <span className="block">
                {canForce
                  ? "Promote anyway if the image doesn't contain those values (they are read at run time). Otherwise rebuild production from its branch."
                  : "Rebuilding production from its branch picks up production's own values. Only a project admin can promote the image anyway."}
              </span>
              {canForce && canRebuild && (
                <Button size="sm" variant="secondary" disabled={rebuild.isPending} onClick={() => void rebuildProduction()}>
                  Rebuild for production instead
                </Button>
              )}
            </span>
          ) : (
            <span className="space-y-2">
              <span className="block">
                Production switches to exactly {source.from}&apos;s image
                {source.tag ? (
                  <>
                    {" "}
                    (<span className="break-all font-mono text-[var(--text-primary)]">{source.tag}</span>)
                  </>
                ) : null}
                . Nothing is rebuilt, and production&apos;s release hook runs first if it has one. If the image was built with
                variables production doesn&apos;t share, kuso stops and offers a rebuild. Roll it back from production&apos;s
                deployments.
              </span>
              {notServing && (
                <span className="block text-[var(--warning)]">
                  {source.from} still serves <span className="break-all font-mono">{servingImage}</span>: {source.tag} hasn&apos;t
                  come up healthy there, so it can&apos;t move to production until it does.
                </span>
              )}
            </span>
          )
        }
        onConfirm={() =>
          void (blocked ? (canForce ? run(true) : canRebuild ? rebuildProduction() : close()) : notServing ? close() : run(false))
        }
        onCancel={close}
      />
    </>
  );
}
