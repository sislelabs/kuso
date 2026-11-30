"use client";

import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { ShieldCheck } from "lucide-react";
import { toast } from "sonner";
import {
  confirmTOTP,
  disableTOTP,
  enrollTOTP,
  getTOTPStatus,
  groupSecret,
  replaceRecoveryCodes,
  type TOTPEnrollment,
} from "@/features/profile/totp";
import { SettingsField, SettingsNotice, SettingsSection } from "@/components/settings/SettingsSection";
import { Button } from "@/components/ui/button";
import { QRCode } from "@/components/ui/qr-code";
import { CopyButton } from "@/components/ui/copy-button";
import { Input } from "@/components/ui/input";
import { toastError } from "@/lib/errors";

const statusKey = ["users", "me", "totp"] as const;

// Two-factor login for the signed-in user's own password.
export function TwoFactorSection() {
  const qc = useQueryClient();
  const status = useQuery({ queryKey: statusKey, queryFn: getTOTPStatus });
  const [password, setPassword] = useState("");
  const [code, setCode] = useState("");
  const [enrollment, setEnrollment] = useState<TOTPEnrollment | null>(null);
  const [recovery, setRecovery] = useState<string[] | null>(null);
  const [busy, setBusy] = useState(false);

  const run = async (fn: () => Promise<void>, failure: string) => {
    setBusy(true);
    try {
      await fn();
      setPassword("");
      setCode("");
      await qc.invalidateQueries({ queryKey: statusKey });
    } catch (e) {
      toastError(e, failure);
    } finally {
      setBusy(false);
    }
  };

  const enroll = () => run(async () => setEnrollment(await enrollTOTP(password)), "Couldn't start two-factor setup");
  const confirm = () =>
    run(async () => {
      const out = await confirmTOTP(code);
      setEnrollment(null);
      setRecovery(out.recoveryCodes);
      toast.success("Two-factor login is on");
    }, "Couldn't confirm the code");
  const replace = () =>
    run(async () => setRecovery((await replaceRecoveryCodes(code)).recoveryCodes), "Couldn't replace the recovery codes");
  const disable = () =>
    run(async () => {
      await disableTOTP(password, code);
      setRecovery(null);
      toast.success("Two-factor login is off");
    }, "Couldn't turn two-factor login off");

  if (!status.data) {
    if (!status.isError) return null;
    return (
      <SettingsSection title="Two-factor login">
        <SettingsNotice tone="error" title="Couldn't load the two-factor status">
          Reload the page to try again.
        </SettingsNotice>
      </SettingsSection>
    );
  }
  const { enabled, hasPassword, recoveryCodes } = status.data;
  if (!hasPassword && !enabled) return null;

  const passwordField = (
    <SettingsField label="Current password" htmlFor="totpPassword">
      <Input
        id="totpPassword"
        type="password"
        autoComplete="current-password"
        value={password}
        onChange={(e) => setPassword(e.target.value)}
      />
    </SettingsField>
  );
  const codeField = (label: string) => (
    <SettingsField label={label} htmlFor="totpCode">
      <Input
        id="totpCode"
        autoComplete="one-time-code"
        value={code}
        onChange={(e) => setCode(e.target.value)}
        className="max-w-60 font-mono"
      />
    </SettingsField>
  );

  let footer = (
    <Button type="submit" size="sm" disabled={busy || password === ""}>
      <ShieldCheck className="h-3.5 w-3.5" />
      Set up
    </Button>
  );
  let body = passwordField;
  let submit = enroll;
  if (enabled) {
    submit = disable;
    footer = (
      <div className="flex gap-2">
        <Button type="button" size="sm" variant="outline" disabled={busy || code === ""} onClick={() => void replace()}>
          New recovery codes
        </Button>
        <Button type="submit" size="sm" variant="destructive" disabled={busy || code === "" || password === ""}>
          Turn off
        </Button>
      </div>
    );
    body = (
      <>
        {codeField("Code, or a recovery code")}
        {passwordField}
      </>
    );
  } else if (enrollment) {
    submit = confirm;
    footer = (
      <Button type="submit" size="sm" disabled={busy || code === ""}>
        Turn on
      </Button>
    );
    body = (
      <>
        <SettingsField label="Scan with your authenticator app">
          <QRCode value={enrollment.uri} label="QR code to set up two-factor login" />
        </SettingsField>
        <SettingsField label="Setup key" hint="For an app that can't scan, or open the link on your phone.">
          <div className="flex items-center gap-1">
            <code className="min-w-0 font-mono text-sm break-all">{groupSecret(enrollment.secret)}</code>
            <CopyButton value={enrollment.secret} label="Copy setup key" size="xs" />
          </div>
          <a href={enrollment.uri} className="mt-1 inline-block text-xs underline">
            Open in an authenticator app
          </a>
        </SettingsField>
        {codeField("Code from the app")}
      </>
    );
  }

  return (
    <form
      onSubmit={(e) => {
        e.preventDefault();
        void submit();
      }}
    >
      <SettingsSection
        title="Two-factor login"
        description={
          enabled
            ? `On. ${recoveryCodes} recovery ${recoveryCodes === 1 ? "code" : "codes"} left.`
            : "Ask for an authenticator code after your password. API tokens and GitHub or OAuth2 sign-in are not affected."
        }
        footerHint={enabled ? "Turning it off takes your password and a code." : undefined}
        footer={footer}
      >
        {recovery && (
          <SettingsNotice tone="warning" title="Save these recovery codes">
            <p>Each one signs you in once if you lose your authenticator. They are not shown again.</p>
            <ul className="mt-2 grid grid-cols-1 gap-1 font-mono text-xs sm:grid-cols-2">
              {recovery.map((c) => (
                <li key={c}>{c}</li>
              ))}
            </ul>
            <div className="mt-2">
              <CopyButton value={recovery.join("\n")} label="Copy recovery codes" size="xs" />
            </div>
          </SettingsNotice>
        )}
        {body}
      </SettingsSection>
    </form>
  );
}
