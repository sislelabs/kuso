"use client";

import { toast } from "sonner";
import { useCanOnProject, Perms } from "@/features/auth";
import { useAddonVulns, useProjectVulns, useRescanVulns, type VulnOwner } from "@/features/vulns";
import { useAddons } from "@/features/projects";
import { VulnReport } from "@/components/vulns/VulnReport";
import { AddonImageUpdatePanel } from "@/components/vulns/AddonImageUpdatePanel";
import { ENV_GROUP_LABEL } from "@/lib/env-group";

export function VulnerabilitiesTab({ project, addon }: { project: string; addon: string }) {
  const owner: VulnOwner = { kind: "addon", project, name: addon };
  const cr = useAddons(project).data?.find((a) => a.metadata.name === addon);
  const canEdit = useCanOnProject(project, Perms.AddonsWrite, cr?.metadata.labels?.[ENV_GROUP_LABEL]);
  const rescan = useRescanVulns(owner);
  const q = useAddonVulns(project, addon, rescan.data?.scanId ?? null);
  // The addon response carries no mode; the project rollup has the
  // instance mode (shared cache with the canvas badges).
  const projectVulns = useProjectVulns(project);

  return (
    <div className="p-6">
      <VulnReport
        owner={owner}
        query={q}
        canEdit={canEdit}
        modeOff={projectVulns.data?.mode === "off"}
        header={
          q.data?.imageUpdate ? (
            <AddonImageUpdatePanel project={project} addon={addon} update={q.data.imageUpdate} canEdit={canEdit} />
          ) : undefined
        }
        modeOffHint="Vulnerability scanning is disabled for this instance. An admin can enable it under Settings → Vulnerability scanning."
        onRescan={() => rescan.mutate(undefined, { onSuccess: () => toast.success("Rescan queued") })}
        rescanPending={rescan.isPending}
      />
    </div>
  );
}
