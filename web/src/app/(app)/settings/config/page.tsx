"use client";

import { useEffect, useRef, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api } from "@/lib/api-client";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { useCan, Perms } from "@/features/auth";
import { settingsPatch, updateClusterSettings } from "@/features/cluster-config/api";
import { DefaultPodSizeSection } from "@/components/settings/DefaultPodSizeSection";
import { InstanceInfoSection } from "@/components/settings/InstanceInfoSection";
import { PodSizePresetsSection } from "@/components/settings/PodSizePresetsSection";
import { RunpacksSection } from "@/components/settings/RunpacksSection";
import { instanceInfoQueryKey } from "@/features/instance-config";
import { toast } from "sonner";
import { restoreDraft } from "@/lib/restore-draft";
import { keepEdits, useUnsavedGuard } from "@/lib/unsaved-guard";
import { toastError } from "@/lib/errors";
import { Save } from "lucide-react";
import { SettingsPage, SettingsPageLoading } from "@/components/settings/SettingsPage";
import { SettingsField, SettingsNotice, SettingsSection } from "@/components/settings/SettingsSection";
import { QueryErrorState } from "@/components/shared/QueryErrorState";

interface SettingsResp {
  settings: Record<string, unknown>;
}

// Only keys the server actually reads belong here. baseDomain, ingressClass
// and letsEncryptEmail used to be listed but nothing consumed them, so the
// form said "saved" for settings with no effect.
const FIELDS: { key: string; label: string; hint: string; placeholder?: string }[] = [
  {
    key: "clusterissuer",
    label: "ClusterIssuer",
    hint: "The cert-manager issuer shown for this instance. Environment certificates still use letsencrypt-prod.",
    placeholder: "e.g. letsencrypt-prod",
  },
];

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

// fieldEdits is what the form fields changed. An edited raw spec can hold
// credentials, so it has no draft and the browser asks instead.
function fieldEdits(stored: Record<string, unknown>, draft: Record<string, unknown>, raw: unknown): Record<string, unknown> | undefined {
  const edits = Object.fromEntries(FIELDS.filter((f) => !same(draft[f.key], stored[f.key])).map((f) => [f.key, draft[f.key]]));
  return same(draft, { ...stored, ...edits }) && same(raw, draft) ? edits : undefined;
}

export default function ClusterConfigPage() {
  const canEdit = useCan(Perms.SettingsAdmin);
  const qc = useQueryClient();
  const settings = useQuery({
    queryKey: ["admin", "settings"],
    queryFn: async () => (await api<SettingsResp>("/api/config")).settings ?? {},
  });
  const [draft, setDraft] = useState<Record<string, unknown>>({});
  // The raw text and the stored spec it was written against.
  const [{ text: rawJson, base: rawBase }, setRaw] = useState<{ text: string; base: Spec }>({ text: "", base: {} });
  const setRawJson = (text: string) => setRaw((cur) => ({ ...cur, text }));
  const [rawError, setRawError] = useState<string | null>(null);
  // The raw spec can hold registry credentials and the OAuth client
  // secret, so it stays collapsed until asked for.
  const [showRaw, setShowRaw] = useState(false);

  // A refetch updates what wasn't edited here, in the fields and in the text.
  const base = useRef<Spec>({});
  useEffect(() => {
    if (!settings.data) return;
    const now = settings.data;
    const was = base.current;
    base.current = now;
    const stashed = restoreDraft<Spec>("cluster-config");
    setDraft((cur) => ({ ...keepEdits(cur, was, now), ...stashed }));
    setRaw((cur) => {
      const typed = cur.text === "" ? {} : parseSpec(cur.text);
      // Half-written JSON is merged when it is saved.
      if (!typed) return cur;
      const next = { ...keepEdits(typed, cur.base, now), ...stashed };
      return { text: same(next, typed) ? cur.text : pretty(next), base: now };
    });
  }, [settings.data]);

  const save = useMutation({
    mutationFn: async (next: Spec) => {
      await updateClusterSettings(settingsPatch(settings.data ?? {}, next));
      base.current = next;
    },
    onSuccess: () => {
      toast.success("Cluster config saved");
      qc.invalidateQueries({ queryKey: ["admin", "settings"] });
      qc.invalidateQueries({ queryKey: instanceInfoQueryKey });
    },
    onError: (e) => toastError(e, "Save failed"),
  });

  const stored = settings.data ?? {};
  const edited = !same(draft, stored) || (rawJson !== "" && !same(parseSpec(rawJson), draft));
  const justSaved = save.isSuccess && same(save.variables, draft) && same(parseSpec(rawJson), draft);
  useUnsavedGuard("cluster-config", settings.isSuccess && edited && !justSaved, {
    label: "Cluster config",
    draft: () => fieldEdits(stored, draft, parseSpec(rawJson)),
  });

  if (settings.isPending) {
    return <SettingsPageLoading title="Cluster config" rows={3} />;
  }
  // Saving without the loaded spec would write the form over settings
  // the page never saw.
  const loaded = settings.isSuccess;

  const formDirty = JSON.stringify(draft) !== JSON.stringify(settings.data ?? {});
  const rawDirty = rawJson !== JSON.stringify(settings.data ?? {}, null, 2);

  // The fields write into the raw text too, which only works while it parses.
  const rawBroken = loaded && rawJson !== "" && !parseSpec(rawJson);
  const setField = (key: string, val: string) => {
    setDraft((cur) => ({ ...cur, [key]: val }));
    setRaw((cur) => ({ ...cur, text: pretty({ ...parseSpec(cur.text), [key]: val }) }));
  };

  const onSaveFriendly = () => {
    if (!canEdit) {
      toast.error("settings:admin permission required");
      return;
    }
    save.mutate(draft);
  };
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
      setDraft(next);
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

      <SettingsSection
        title="Certificates"
        footer={
          <Button size="sm" onClick={onSaveFriendly} disabled={!canEdit || !loaded || save.isPending || !formDirty}>
            <Save className="h-3 w-3" />
            {save.isPending ? "Saving…" : "Save"}
          </Button>
        }
      >
        {settings.isError && (
          <QueryErrorState what="cluster config" error={settings.error} onRetry={() => void settings.refetch()} />
        )}
        {loaded && FIELDS.map((f) => (
          <SettingsField key={f.key} label={f.label} hint={rawBroken ? "Fix the JSON in the raw spec below to edit this." : f.hint} htmlFor={`cfg-${f.key}`}>
            <Input
              id={`cfg-${f.key}`}
              value={String(draft[f.key] ?? "")}
              onChange={(e) => setField(f.key, e.target.value)}
              placeholder={f.placeholder}
              className="font-mono"
              disabled={!canEdit || rawBroken}
              spellCheck={false}
            />
          </SettingsField>
        ))}
      </SettingsSection>

      <DefaultPodSizeSection canEdit={canEdit} />

      <PodSizePresetsSection canEdit={canEdit} />

      <RunpacksSection canEdit={canEdit} />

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
            <>
              <Button
                size="sm"
                variant="outline"
                onClick={() => setRawJson(JSON.stringify(draft, null, 2))}
                disabled={!canEdit}
              >
                Sync from form
              </Button>
              <Button size="sm" onClick={onSaveRaw} disabled={!canEdit || !loaded || save.isPending || !rawDirty}>
                <Save className="h-3 w-3" />
                {save.isPending ? "Saving…" : "Save raw"}
              </Button>
            </>
          ) : undefined
        }
      >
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
