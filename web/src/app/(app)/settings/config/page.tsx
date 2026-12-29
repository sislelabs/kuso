"use client";

import { useEffect, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api } from "@/lib/api-client";
import { Button } from "@/components/ui/button";
import { useCan, Perms } from "@/features/auth";
import { settingsPatch, updateClusterSettings } from "@/features/cluster-config/api";
import { DefaultPodSizeSection } from "@/components/settings/DefaultPodSizeSection";
import { InstanceInfoSection } from "@/components/settings/InstanceInfoSection";
import { PodSizePresetsSection } from "@/components/settings/PodSizePresetsSection";
import { instanceInfoQueryKey } from "@/features/instance-config";
import { toast } from "sonner";
import { keepEdits, useUnsavedGuard } from "@/lib/unsaved-guard";
import { toastError } from "@/lib/errors";
import { Save } from "lucide-react";
import { SettingsPage, SettingsPageLoading } from "@/components/settings/SettingsPage";
import { SettingsField, SettingsNotice, SettingsSection } from "@/components/settings/SettingsSection";
import { QueryErrorState } from "@/components/shared/QueryErrorState";

interface SettingsResp {
  settings: Record<string, unknown>;
}

const same = (a: unknown, b: unknown) => JSON.stringify(a) === JSON.stringify(b);

type Spec = Record<string, unknown>;

function parseSpec(raw: string): Spec | undefined {
  try {
    const v: unknown = JSON.parse(raw);
    return typeof v === "object" && v !== null && !Array.isArray(v) ? (v as Spec) : undefined;
  } catch {
    return undefined;
  }
}

const pretty = (spec: Spec) => JSON.stringify(spec, null, 2);

export default function ClusterConfigPage() {
  const canEdit = useCan(Perms.SettingsAdmin);
  const qc = useQueryClient();
  const settings = useQuery({
    queryKey: ["admin", "settings"],
    queryFn: async () => (await api<SettingsResp>("/api/config")).settings ?? {},
  });
  // The raw text and the stored spec it was written against.
  const [{ text: rawJson, base: rawBase }, setRaw] = useState<{ text: string; base: Spec }>({ text: "", base: {} });
  const setRawJson = (text: string) => setRaw((cur) => ({ ...cur, text }));
  const [rawError, setRawError] = useState<string | null>(null);
  // The raw spec can hold registry credentials and the OAuth client
  // secret, so it stays collapsed until asked for.
  const [showRaw, setShowRaw] = useState(false);

  // A refetch updates what wasn't edited here.
  useEffect(() => {
    if (!settings.data) return;
    const now = settings.data;
    setRaw((cur) => {
      const typed = cur.text === "" ? {} : parseSpec(cur.text);
      // Half-written JSON is merged when it is saved.
      if (!typed) return cur;
      const next = keepEdits(typed, cur.base, now);
      return { text: cur.text !== "" && same(next, typed) ? cur.text : pretty(next), base: now };
    });
  }, [settings.data]);

  const save = useMutation({
    mutationFn: (next: Spec) => updateClusterSettings(settingsPatch(settings.data ?? {}, next)),
    onSuccess: () => {
      toast.success("Cluster config saved");
      qc.invalidateQueries({ queryKey: ["admin", "settings"] });
      qc.invalidateQueries({ queryKey: instanceInfoQueryKey });
    },
    onError: (e) => toastError(e, "Save failed"),
  });

  const stored = settings.data ?? {};
  const typed = parseSpec(rawJson);
  const edited = rawJson !== "" && !same(typed, stored);
  const justSaved = save.isSuccess && same(save.variables, typed);
  // The spec can hold credentials, so the edits get no draft.
  useUnsavedGuard("cluster-config", settings.isSuccess && edited && !justSaved, { label: "Cluster config" });

  if (settings.isPending) {
    return <SettingsPageLoading title="Cluster config" rows={3} />;
  }
  // Saving without the loaded spec would write the form over settings
  // the page never saw.
  const loaded = settings.isSuccess;

  const rawDirty = rawJson !== pretty(stored);

  const onSaveRaw = () => {
    if (!canEdit) {
      toast.error("settings:admin permission required");
      return;
    }
    try {
      const parsed = JSON.parse(rawJson);
      if (typeof parsed !== "object" || parsed === null || Array.isArray(parsed)) {
        setRawError("must be a JSON object");
        return;
      }
      setRawError(null);
      const next = keepEdits<Spec>(parsed, rawBase, stored);
      setRaw({ text: pretty(next), base: stored });
      save.mutate(next);
    } catch (e) {
      setRawError(e instanceof Error ? e.message : "invalid JSON");
    }
  };

  return (
    <SettingsPage
      title="Cluster config"
      description="Cluster-wide knobs stored on the Kuso CR. The server re-reads them on every reload."
    >
      {!canEdit && (
        <SettingsNotice tone="neutral" title="Read-only">
          Changing cluster config needs the <code className="font-mono text-xs">settings:admin</code> permission.
        </SettingsNotice>
      )}

      <InstanceInfoSection />

      <DefaultPodSizeSection canEdit={canEdit} />

      <PodSizePresetsSection canEdit={canEdit} />

      <SettingsSection
        title="Raw spec"
        description="Edit the entire Kuso CR spec as JSON. It's validated before saving and may contain secrets (registry credentials, OAuth client secret)."
        actions={
          <Button size="sm" variant="outline" onClick={() => setShowRaw((v) => !v)} aria-expanded={showRaw}>
            {showRaw ? "Hide" : "Show"}
          </Button>
        }
        footer={
          showRaw ? (
              <Button size="sm" onClick={onSaveRaw} disabled={!canEdit || !loaded || save.isPending || !rawDirty}>
                <Save className="h-3 w-3" />
                {save.isPending ? "Saving…" : "Save raw"}
              </Button>
          ) : undefined
        }
      >
        {settings.isError && (
          <QueryErrorState what="cluster config" error={settings.error} onRetry={() => void settings.refetch()} />
        )}
        {showRaw ? (
          <SettingsField label="Spec JSON" htmlFor="cfg-raw" error={rawError ? `Parse error: ${rawError}` : undefined}>
            <textarea
              id="cfg-raw"
              value={rawJson}
              onChange={(e) => setRawJson(e.target.value)}
              spellCheck={false}
              rows={Math.min(28, Math.max(8, rawJson.split("\n").length))}
              disabled={!canEdit}
              className="w-full resize-y rounded-sm border bg-[var(--bg-primary)] p-3 font-mono text-xs text-[var(--text-primary)] outline-none focus-visible:border-ring focus-visible:ring-3 focus-visible:ring-ring/50 disabled:opacity-50"
            />
          </SettingsField>
        ) : null}
      </SettingsSection>
    </SettingsPage>
  );
}
