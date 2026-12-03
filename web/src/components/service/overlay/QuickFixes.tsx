"use client";

import { useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { toast } from "sonner";
import { Database, Link2, PencilLine, Rocket } from "lucide-react";
import { Button } from "@/components/ui/button";
import { createAddon, useSubscribedAddonsForServices } from "@/features/addons";
import { connectServices } from "@/features/addons/connectServices";
import { useCanOnProject, Perms } from "@/features/auth";
import { useAddons } from "@/features/projects";
import { toastError } from "@/lib/errors";
import { DATABASE_LABEL, fixesForMissingVar, type QuickFix } from "@/lib/quick-fix";
import { serviceShortName } from "@/lib/utils";

// useMissingVarFixes resolves what can be offered for a missing variable,
// against the project's databases and what this service already uses.
export function useMissingVarFixes(project: string, service: string, varName: string | null): QuickFix[] {
  const addons = useAddons(project);
  const [subscribed] = useSubscribedAddonsForServices(project, varName ? [service] : []);
  if (!varName) return [];
  const list = (addons.data ?? []).map((a) => ({ name: serviceShortName(project, a.metadata.name), kind: a.spec.kind }));
  return fixesForMissingVar(varName, list, subscribed?.data?.subscribed ?? []);
}

// QuickFixButtons runs a fix in one click: add the database the code is
// asking for and connect it, connect the one that exists, or jump to
// where the value or the release hook is set.
export function QuickFixButtons({
  project,
  service,
  fixes,
  onSetValue,
  onNavigate,
  size = "sm",
}: {
  project: string;
  service: string;
  fixes: readonly QuickFix[];
  // Inline editors set the value in place; otherwise this jumps to Variables.
  onSetValue?: (name: string) => void;
  onNavigate?: (tab: string, anchor?: string) => void;
  size?: "sm" | "xs";
}) {
  const qc = useQueryClient();
  const canAddDb = useCanOnProject(project, Perms.AddonsWrite);
  const canConnect = useCanOnProject(project, Perms.ServicesWrite);
  const [busy, setBusy] = useState<string | null>(null);

  const refresh = () => {
    void qc.invalidateQueries({ queryKey: ["projects", project] });
  };

  const run = async (fix: QuickFix) => {
    if (fix.kind === "set-value") {
      if (onSetValue) onSetValue(fix.varName);
      else onNavigate?.("variables");
      return;
    }
    if (fix.kind === "release-hook") {
      onNavigate?.("settings", "release");
      return;
    }
    setBusy(fix.kind);
    try {
      if (fix.kind === "add-database") {
        await createAddon(project, { name: fix.addonName, kind: fix.addonKind });
        const failed = await connectServices(project, fix.addonName, [service], new Set([service]));
        if (failed.length > 0) throw new Error(`${DATABASE_LABEL[fix.addonKind] ?? fix.addonKind} was added but couldn't be connected to ${service}`);
        toast.success(`${DATABASE_LABEL[fix.addonKind] ?? fix.addonKind} added and connected`, {
          description: `${service} restarts with ${fix.varName} set once the database is up, usually within a minute.`,
        });
      } else {
        const failed = await connectServices(project, fix.addon, [service], new Set([service]));
        if (failed.length > 0) throw new Error(`Couldn't connect ${fix.addon} to ${service}`);
        toast.success(`${fix.addon} connected`, { description: `${service} restarts with ${fix.varName} set.` });
      }
      refresh();
    } catch (e) {
      toastError(e, "That fix didn't apply");
    } finally {
      setBusy(null);
    }
  };

  const shown = fixes.filter((f) =>
    f.kind === "add-database" ? canAddDb : f.kind === "connect-database" ? canConnect : f.kind === "release-hook" ? !!onNavigate : !!(onSetValue || onNavigate),
  );
  if (shown.length === 0) return null;
  return (
    <div className="flex flex-wrap items-center gap-2">
      {shown.map((fix, i) => {
        const primary = i === 0 && fix.kind !== "set-value";
        const common = {
          size,
          variant: primary ? ("default" as const) : ("secondary" as const),
          disabled: busy !== null,
          onClick: () => void run(fix),
        };
        switch (fix.kind) {
          case "add-database":
            return (
              <Button key={fix.kind} {...common}>
                <Database className="h-3.5 w-3.5" />
                {busy === fix.kind ? "Adding…" : `Add ${DATABASE_LABEL[fix.addonKind] ?? fix.addonKind}`}
              </Button>
            );
          case "connect-database":
            return (
              <Button key={fix.kind} {...common}>
                <Link2 className="h-3.5 w-3.5" />
                {busy === fix.kind ? "Connecting…" : `Connect ${fix.addon}`}
              </Button>
            );
          case "set-value":
            return (
              <Button key={fix.kind} {...common} aria-label={`Set value for ${fix.varName}`}>
                <PencilLine className="h-3.5 w-3.5" />
                Set value
              </Button>
            );
          case "release-hook":
            return (
              <Button key={fix.kind} {...common}>
                <Rocket className="h-3.5 w-3.5" />
                Add release hook
              </Button>
            );
          default: {
            const _exhaustive: never = fix;
            return _exhaustive;
          }
        }
      })}
    </div>
  );
}
