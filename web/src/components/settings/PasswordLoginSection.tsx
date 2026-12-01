"use client";

import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { toast } from "sonner";
import { QueryErrorState } from "@/components/shared/QueryErrorState";
import { SettingsNotice, SettingsSection } from "@/components/settings/SettingsSection";
import { Switch } from "@/components/ui/switch";
import { api } from "@/lib/api-client";
import { toastError } from "@/lib/errors";

interface AuthSettings {
  localLoginDisabled: boolean;
  oauthConfigured: boolean;
  forcedOn: boolean;
}

const path = "/api/admin/settings/auth";
const key = ["admin", "settings", "auth"] as const;

// The instance switch for username and password sign-in.
export function PasswordLoginSection() {
  const qc = useQueryClient();
  const settings = useQuery({ queryKey: key, queryFn: () => api<AuthSettings>(path) });
  const [saving, setSaving] = useState(false);
  if (!settings.data) {
    if (!settings.isError) return null;
    return <QueryErrorState what="the password login setting" error={settings.error} onRetry={() => void settings.refetch()} />;
  }
  const { localLoginDisabled, oauthConfigured, forcedOn } = settings.data;

  const set = async (allowed: boolean) => {
    setSaving(true);
    try {
      qc.setQueryData(key, await api<AuthSettings>(path, { method: "PUT", body: { localLoginDisabled: !allowed } }));
      toast.success(allowed ? "Password login is on" : "Password login is off");
    } catch (e) {
      toastError(e, "Save failed");
    } finally {
      setSaving(false);
    }
  };

  return (
    <SettingsSection title="Password login" description="Whether people can sign in with a username and password.">
      {forcedOn && (
        <SettingsNotice tone="warning" title="Forced on">
          KUSO_FORCE_LOCAL_LOGIN is set on the server, so password login works whatever this switch says.
        </SettingsNotice>
      )}
      <div className="flex items-start gap-3">
        <Switch
          on={!localLoginDisabled}
          onChange={(v) => void set(v)}
          disabled={saving || (!oauthConfigured && !localLoginDisabled)}
          labelledBy="password-login"
          describedBy="password-login-hint"
          className="mt-0.5"
        />
        <span className="min-w-0">
          <span id="password-login" className="block text-sm font-medium text-[var(--text-primary)]">
            Allow password login
          </span>
          <span id="password-login-hint" className="mt-0.5 block text-xs leading-relaxed text-[var(--text-secondary)]">
            {oauthConfigured
              ? "Turning it off needs a session that signed in through GitHub or OAuth2, as proof that works. API tokens keep working. If the provider breaks later, set KUSO_FORCE_LOCAL_LOGIN=true on kuso-server."
              : "Set up GitHub or OAuth2 sign-in before turning this off."}
          </span>
        </span>
      </div>
    </SettingsSection>
  );
}
