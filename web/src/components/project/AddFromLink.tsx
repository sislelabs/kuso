"use client";

import { useEffect, useState } from "react";
import dynamic from "next/dynamic";
import { usePathname, useSearchParams } from "next/navigation";
import { Perms, useCanOnProject, useNoWriteReason, useProjectRole, useSession } from "@/features/auth";
import { setQueryURL } from "@/lib/query-url";
import { toast } from "@/lib/toast";

const AddAddonDialog = dynamic(() => import("@/components/addon/AddAddonDialog").then((m) => m.AddAddonDialog), { ssr: false });
const AddCronDialog = dynamic(() => import("@/components/cron/AddCronDialog").then((m) => m.AddCronDialog), { ssr: false });

export type AddKind = "addon" | "cron";

export function addKind(param: string | null | undefined): AddKind | null {
  return param === "addon" || param === "cron" ? param : null;
}

// mayOpenAdd: a new addon can be sent to the project admins as a change
// request, which the dialog offers an editor held by the production rule. A
// cron can't.
export function mayOpenAdd(kind: AddKind, role: string, allowed: boolean): boolean {
  return allowed || (kind === "addon" && role === "editor");
}

// AddFromLink opens the add dialog that ?add=addon|cron names (the ⌘K palette
// links there). It belongs to the project page, not to one of its views. The
// param goes from the URL so a reload doesn't open the dialog again.
export function AddFromLink({ project }: { project: string }) {
  const search = useSearchParams();
  const pathname = usePathname();
  const signedIn = !!useSession().data;
  const role = useProjectRole(project);
  const canAddons = useCanOnProject(project, Perms.AddonsWrite);
  const canCrons = useCanOnProject(project, Perms.ServicesWrite);
  const reason = useNoWriteReason(project);
  const [open, setOpen] = useState<AddKind | null>(null);
  // Mounted on first use and kept, so closing still plays its exit.
  const [used, setUsed] = useState<AddKind | null>(null);
  const wanted = addKind(search?.get("add"));

  useEffect(() => {
    // The role isn't known until the session has loaded.
    if (!wanted || !signedIn) return;
    if (mayOpenAdd(wanted, role, wanted === "addon" ? canAddons : canCrons)) {
      setUsed(wanted);
      setOpen(wanted);
    } else {
      toast.error(wanted === "addon" ? "You can't add a database here" : "You can't add a cron job here", { description: reason });
    }
    const next = new URLSearchParams(search?.toString() ?? "");
    next.delete("add");
    const qs = next.toString();
    setQueryURL(qs ? `${pathname}?${qs}` : pathname);
  }, [wanted, signedIn, role, canAddons, canCrons, reason, search, pathname]);

  const close = () => setOpen(null);
  return (
    <>
      {used === "addon" && <AddAddonDialog project={project} open={open === "addon"} onClose={close} />}
      {used === "cron" && <AddCronDialog project={project} open={open === "cron"} onClose={close} />}
    </>
  );
}
