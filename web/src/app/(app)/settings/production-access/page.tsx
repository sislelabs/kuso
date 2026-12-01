"use client";

import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Switch } from "@/components/ui/switch";
import { api } from "@/lib/api-client";
import { SettingsPage, SettingsPageLoading } from "@/components/settings/SettingsPage";
import { SettingsNotice, SettingsSection } from "@/components/settings/SettingsSection";
import { ConfirmDialog } from "@/components/shared/ConfirmDialog";
import { sessionQueryKey } from "@/features/auth";
import { toastError } from "@/lib/errors";

interface ProductionAccess {
  editorsMayEditProduction: boolean;
  editors: { userId: string; username: string; projects: string[] }[];
}

const PATH = "/api/admin/settings/production-access";
const KEY = ["admin", "settings", "production-access"] as const;

export default function ProductionAccessPage() {
  const qc = useQueryClient();
  const q = useQuery({ queryKey: KEY, queryFn: () => api<ProductionAccess>(PATH) });
  const [confirming, setConfirming] = useState(false);
  const save = useMutation({
    meta: { skipGlobalErrorToast: true },
    mutationFn: (on: boolean) => api<ProductionAccess>(PATH, { method: "PUT", body: { editorsMayEditProduction: on } }),
    onSuccess: (d) => {
      qc.setQueryData(KEY, d);
      void qc.invalidateQueries({ queryKey: sessionQueryKey });
      setConfirming(false);
    },
    onError: (e) => toastError(e, "Save failed"),
  });

  if (q.isPending) return <SettingsPageLoading title="Production access" rows={1} />;
  return (
    <SettingsPage
      title="Production access"
      description="Project editors deploy production and change every other environment. Changing what production runs with takes a project admin."
    >
      {q.isError && (
        <SettingsNotice tone="error" title="Current settings failed to load">
          Reload the page to try again.
        </SettingsNotice>
      )}
      {q.data && (
        <>
          <SettingsSection title="Editors and production">
            <div className="flex items-start gap-3">
              <Switch
                on={q.data.editorsMayEditProduction}
                onChange={(v) => (v ? setConfirming(true) : save.mutate(false))}
                disabled={save.isPending}
                labelledBy="editors-production"
                describedBy="editors-production-hint"
                className="mt-0.5"
              />
              <span className="min-w-0">
                <span id="editors-production" className="block text-sm font-medium text-[var(--text-primary)]">
                  Let editors change production
                </span>
                <span id="editors-production-hint" className="mt-0.5 block text-xs leading-relaxed text-[var(--text-secondary)]">
                  Variables, secrets, settings, domains, addons and crons of production, in every project. Editors still
                  can&apos;t read its secrets or run code with them. Applies at once.
                </span>
              </span>
            </div>
          </SettingsSection>
          <SettingsSection
            title="Who this is about"
            description={
              q.data.editors.length === 0
                ? "Nobody is editor of a project with production in it."
                : "Make someone project admin in the project's settings if they should change production."
            }
          >
            <ul className="space-y-1 text-sm">
              {q.data.editors.map((e) => (
                <li key={e.userId} className="flex flex-wrap gap-x-2">
                  <span className="text-[var(--text-primary)]">{e.username}</span>
                  <span className="text-[var(--text-secondary)]">{e.projects.join(", ")}</span>
                </li>
              ))}
            </ul>
          </SettingsSection>
        </>
      )}
      <ConfirmDialog
        open={confirming}
        title="Let editors change production?"
        body="Every project editor on this instance can change production's variables, settings, addons and domains from their next request."
        confirmLabel="Let editors change it"
        pending={save.isPending}
        onConfirm={() => save.mutate(true)}
        onCancel={() => setConfirming(false)}
      />
    </SettingsPage>
  );
}
