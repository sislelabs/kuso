"use client";

import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { toast } from "sonner";
import { Labeled } from "@/components/ui/labeled";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { useCanOnProject, Perms } from "@/features/auth";
import { listRetainedAddons, reattachAddon, type RetainedAddon } from "@/features/projects";
import { relativeTime } from "@/lib/format";
import { addonLabel } from "./AddonIcon";

// Deleted addons whose data was kept, each with a typed-name "bring back".
export function RetainedAddons({ project, open, onDone }: { project: string; open: boolean; onDone: () => void }) {
  const canWrite = useCanOnProject(project, Perms.AddonsWrite);
  const list = useQuery({
    queryKey: ["projects", project, "retained-addons"],
    queryFn: () => listRetainedAddons(project),
    enabled: open && canWrite,
  });
  const items = list.data ?? [];
  if (items.length === 0) return null;
  return (
    <section className="space-y-2 border-b border-[var(--border-subtle)] p-3">
      <h2 className="text-xs font-medium text-[var(--text-tertiary)]">Deleted, data kept</h2>
      <ul className="space-y-2">
        {items.map((r) => (
          <RetainedRow key={r.name} project={project} item={r} onDone={onDone} />
        ))}
      </ul>
    </section>
  );
}

function RetainedRow({ project, item, onDone }: { project: string; item: RetainedAddon; onDone: () => void }) {
  const qc = useQueryClient();
  const [asking, setAsking] = useState(false);
  const [confirm, setConfirm] = useState("");
  const [version, setVersion] = useState("");
  const back = useMutation({
    mutationFn: () => reattachAddon(project, item.name, { confirm, version: version.trim() || undefined }),
    onSuccess: () => {
      toast.success(`Addon ${item.name} is back with its data`);
      qc.invalidateQueries({ queryKey: ["projects", project] });
      onDone();
    },
  });
  const ready = confirm === item.name && (!item.needsVersion || version.trim() !== "");
  return (
    <li className="rounded-md border border-[var(--border-subtle)] bg-[var(--bg-secondary)] px-3 py-2">
      <div className="flex items-center gap-3">
        <div className="min-w-0 flex-1 text-xs">
          <span className="font-mono">{item.name}</span>
          <span className="ml-2 text-[var(--text-tertiary)]">
            {addonLabel(item.kind)} {item.version}
            {item.deletedAt ? ` · deleted ${relativeTime(item.deletedAt)}` : ""}
          </span>
        </div>
        {item.needsKind && (
          <span className="text-xs text-[var(--text-tertiary)]">
            Its connection Secret is gone: kuso project addon reattach {project} {item.name} --kind … --version …
          </span>
        )}
        {!asking && !item.needsKind && (
          <Button size="sm" variant="outline" onClick={() => setAsking(true)}>
            Bring back…
          </Button>
        )}
      </div>
      {asking && (
        <form
          className="mt-2 space-y-2"
          onSubmit={(e) => {
            e.preventDefault();
            if (ready) back.mutate();
          }}
        >
          <p className="text-xs text-[var(--text-tertiary)]">
            Starts {item.name} again on its old data, with the same password. Type its name to confirm.
            {item.needsAdmin ? " Only an instance admin can do this one." : ""}
          </p>
          <div className="flex flex-wrap items-end gap-2">
            <Labeled label={`Type ${item.name} to confirm`} className="flex-1">
              <Input
                value={confirm}
                onChange={(e) => setConfirm(e.target.value)}
                placeholder={item.name}
                className="h-7 font-mono text-xs"
                spellCheck={false}
                autoFocus
              />
            </Labeled>
            {item.needsVersion && (
              <Labeled label="Engine version that wrote the data">
                <Input
                  value={version}
                  onChange={(e) => setVersion(e.target.value)}
                  placeholder="e.g. 16"
                  className="h-7 font-mono text-xs"
                  spellCheck={false}
                />
              </Labeled>
            )}
            <Button type="submit" size="sm" disabled={!ready || back.isPending} disabledReason={back.isPending ? undefined : confirm !== item.name ? "Type the name to confirm" : "Enter the engine version"}>
              {back.isPending ? "Bringing back…" : "Bring back"}
            </Button>
          </div>
          {back.isError && (
            <p role="alert" className="text-xs text-[var(--error)]">
              {back.error instanceof Error ? back.error.message : "Failed"}
            </p>
          )}
        </form>
      )}
    </li>
  );
}
