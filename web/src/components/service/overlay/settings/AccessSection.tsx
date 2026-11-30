"use client";

import { useId, useState } from "react";
import { Lock } from "lucide-react";
import { toast } from "sonner";
import { Button } from "@/components/ui/button";
import { CopyButton } from "@/components/ui/copy-button";
import { Input } from "@/components/ui/input";
import { ConfirmDialog } from "@/components/shared/ConfirmDialog";
import { useEnvAccess, useEnvAccessMutations, type EnvAccess } from "@/features/services";
import { toastError } from "@/lib/errors";
import type { KusoEnvironment } from "@/types/projects";
import { Callout, Code, Field, FieldGrid, Section, WithSuffix, inputClass, monoInputClass, textareaClass } from "./_primitives";
import { MAX_MESSAGE, accessStatus, maintenanceBody, messageError, minutesError, passwordError, usernameError } from "./accessForm";

// AccessSection: password protection and maintenance mode for the viewed
// environment only. Both apply on click and neither restarts pods.
export function AccessSection({
  project,
  service,
  envName,
  env,
  envLoading,
  canWrite,
}: {
  project: string;
  service: string;
  envName: string;
  env?: KusoEnvironment;
  envLoading: boolean;
  canWrite: boolean;
}) {
  const preview = env?.spec.kind === "preview";
  const access = useEnvAccess(project, service, envName, !!env && !preview);
  return (
    <Section
      id="access"
      scope={{ env: envName }}
      applies="now"
      title="Access"
      icon={Lock}
      status={accessStatus(env)}
      description={
        <>
          Who can reach the <Code>{envName}</Code> environment from outside. Traffic inside the cluster isn&apos;t affected.
        </>
      }
    >
      {envLoading && !env ? (
        <p className="text-xs text-[var(--text-tertiary)]">Loading access…</p>
      ) : !env ? (
        <Callout>
          This service has no <Code>{envName}</Code> environment yet.
        </Callout>
      ) : preview ? (
        <Callout>
          Preview environments take their password from the project&apos;s preview settings and have no maintenance mode.
        </Callout>
      ) : access.isError && !access.data ? (
        <p className="text-xs text-[var(--text-tertiary)]">Couldn&apos;t load access settings. A newer kuso server may be needed.</p>
      ) : !access.data ? (
        <p className="text-xs text-[var(--text-tertiary)]">Loading access…</p>
      ) : (
        <>
          <PasswordControl project={project} service={service} envName={envName} access={access.data} canWrite={canWrite} />
          <div className="border-t border-[var(--border-subtle)]" />
          <MaintenanceControl
            key={JSON.stringify(access.data.maintenance)}
            project={project}
            service={service}
            envName={envName}
            access={access.data}
            canWrite={canWrite}
          />
        </>
      )}
    </Section>
  );
}

interface ControlProps {
  project: string;
  service: string;
  envName: string;
  access: EnvAccess;
  canWrite: boolean;
}

function PasswordControl({ project, service, envName, access, canWrite }: ControlProps) {
  const { setPassword, clearPassword } = useEnvAccessMutations(project, service, envName);
  const ids = useId();
  const on = access.password.enabled;
  const [editing, setEditing] = useState(false);
  const [removing, setRemoving] = useState(false);
  const [username, setUsername] = useState(access.password.username ?? "");
  const [password, setPasswordText] = useState("");
  // The generated password: held here until dismissed, never refetched.
  const [issued, setIssued] = useState<{ username: string; password: string } | null>(null);

  const userErr = usernameError(username);
  const pwErr = passwordError(password);

  const save = async () => {
    try {
      const out = await setPassword.mutateAsync({
        ...(username.trim() ? { username: username.trim() } : {}),
        ...(password ? { password } : {}),
      });
      setIssued(out.password ? { username: out.username, password: out.password } : null);
      setPasswordText("");
      setEditing(false);
      toast.success(on ? "Password changed" : `Password set. ${envName} asks for it within a few seconds.`);
    } catch (e) {
      toastError(e, "Couldn't set the password");
    }
  };

  const remove = async () => {
    try {
      await clearPassword.mutateAsync();
      setIssued(null);
      toast.success(`Password removed. ${envName} is public within a few seconds.`);
    } catch (e) {
      toastError(e, "Couldn't remove the password");
    } finally {
      setRemoving(false);
    }
  };

  return (
    <Field
      label="Password"
      hint={
        on ? (
          <>
            Visitors must sign in{access.password.username ? <> as <Code>{access.password.username}</Code></> : null}.
          </>
        ) : (
          "Off. Anyone with the URL can open it."
        )
      }
    >
      {issued && (
        <div className="rounded-md border border-[var(--success)]/40 bg-[var(--success-subtle)] p-3 text-xs">
          <p className="text-[var(--text-primary)]">Copy the password now. kuso never shows it again.</p>
          <dl className="mt-2 grid grid-cols-[auto_minmax(0,1fr)] items-center gap-x-3 gap-y-1">
            <dt className="text-[var(--text-secondary)]">Username</dt>
            <dd className="font-mono text-[var(--text-primary)]">{issued.username}</dd>
            <dt className="text-[var(--text-secondary)]">Password</dt>
            <dd className="flex min-w-0 items-center gap-1 font-mono text-[var(--text-primary)]">
              <span className="min-w-0 break-all">{issued.password}</span>
              <CopyButton value={issued.password} label="Copy password" />
            </dd>
          </dl>
          <Button type="button" variant="ghost" size="sm" className="mt-2" onClick={() => setIssued(null)}>
            Dismiss
          </Button>
        </div>
      )}
      {canWrite && editing ? (
        <form
          className="space-y-3"
          autoComplete="off"
          onSubmit={(e) => {
            e.preventDefault();
            if (!userErr && !pwErr) void save();
          }}
        >
          <FieldGrid>
            <Field label="Username" htmlFor={`${ids}-user`} hint={userErr ?? "Blank uses visitor."}>
              <Input
                id={`${ids}-user`}
                value={username}
                onChange={(e) => setUsername(e.target.value)}
                aria-invalid={!!userErr}
                autoComplete="off"
                spellCheck={false}
                placeholder="visitor"
                className={monoInputClass}
              />
            </Field>
            <Field label="Password" htmlFor={`${ids}-pw`} hint={pwErr ?? "Blank generates one. 8 characters or more."}>
              <Input
                id={`${ids}-pw`}
                type="password"
                value={password}
                onChange={(e) => setPasswordText(e.target.value)}
                aria-invalid={!!pwErr}
                autoComplete="new-password"
                className={monoInputClass}
              />
            </Field>
          </FieldGrid>
          <Callout tone="warning">
            The password travels in the <Code>Authorization</Code> header and kuso removes it before the app sees the request. An API
            here that expects its own <Code>Authorization</Code> header, and webhooks, stop working.
          </Callout>
          <div className="flex gap-2">
            <Button type="submit" size="sm" disabled={setPassword.isPending || !!userErr || !!pwErr}>
              {setPassword.isPending ? "Saving…" : on ? "Change password" : "Set password"}
            </Button>
            <Button type="button" variant="ghost" size="sm" onClick={() => setEditing(false)}>
              Cancel
            </Button>
          </div>
        </form>
      ) : canWrite ? (
        <div className="flex gap-2">
          <Button type="button" variant="outline" size="sm" onClick={() => setEditing(true)}>
            {on ? "Change password" : "Set password"}
          </Button>
          {on && (
            <Button type="button" variant="ghost" size="sm" onClick={() => setRemoving(true)}>
              Remove
            </Button>
          )}
        </div>
      ) : null}
      <ConfirmDialog
        open={removing}
        title={`Make ${envName} public?`}
        body={<p className="text-[13px]">Anyone with the URL can open it as soon as the ingress updates.</p>}
        confirmLabel="Remove password"
        pending={clearPassword.isPending}
        onConfirm={() => void remove()}
        onCancel={() => setRemoving(false)}
      />
    </Field>
  );
}

function MaintenanceControl({ project, service, envName, access, canWrite }: ControlProps) {
  const { setMaintenance } = useEnvAccessMutations(project, service, envName);
  const ids = useId();
  const current = access.maintenance;
  const currentMinutes = current.retryAfterSeconds ? String(Math.ceil(current.retryAfterSeconds / 60)) : "";
  const [message, setMessage] = useState(current.message ?? "");
  const [minutes, setMinutes] = useState(currentMinutes);
  const [confirming, setConfirming] = useState(false);

  const msgErr = messageError(message);
  const minErr = minutesError(minutes);
  const invalid = !!msgErr || !!minErr;
  const dirty = message.trim() !== (current.message ?? "") || minutes.trim() !== currentMinutes;

  const apply = async (enabled: boolean) => {
    try {
      await setMaintenance.mutateAsync(maintenanceBody(enabled, message, minutes));
      toast.success(!enabled ? `${envName} serves traffic again` : current.enabled ? "Maintenance page updated" : "Maintenance is on within a few seconds");
    } catch (e) {
      toastError(e, "Couldn't change maintenance mode");
    } finally {
      setConfirming(false);
    }
  };

  return (
    <Field
      label="Maintenance mode"
      hint={
        current.enabled
          ? "On. Visitors get a 503 page; pods keep running and uptime checks are paused."
          : "Off. When on, visitors get a 503 page while pods keep running."
      }
    >
      {canWrite && (
        <FieldGrid>
          <Field
            label="Message"
            htmlFor={`${ids}-msg`}
            hint={msgErr ?? `Optional plain text. ${MAX_MESSAGE} characters or fewer.`}
          >
            <textarea
              id={`${ids}-msg`}
              rows={2}
              value={message}
              onChange={(e) => setMessage(e.target.value)}
              aria-invalid={!!msgErr}
              placeholder="Back at 14:00 UTC"
              className={textareaClass}
            />
          </Field>
          <Field label="Retry after" htmlFor={`${ids}-retry`} hint={minErr ?? "Sent as Retry-After. Blank is 5 minutes."}>
            <WithSuffix suffix="min">
              <Input
                id={`${ids}-retry`}
                inputMode="numeric"
                value={minutes}
                onChange={(e) => setMinutes(e.target.value)}
                aria-invalid={!!minErr}
                placeholder="5"
                className={inputClass}
              />
            </WithSuffix>
          </Field>
        </FieldGrid>
      )}
      {canWrite && (
        <div className="flex gap-2">
          {current.enabled ? (
            <>
              <Button type="button" size="sm" disabled={setMaintenance.isPending} onClick={() => void apply(false)}>
                Turn off
              </Button>
              <Button
                type="button"
                variant="outline"
                size="sm"
                disabled={!dirty || invalid || setMaintenance.isPending}
                onClick={() => void apply(true)}
              >
                Update page
              </Button>
            </>
          ) : (
            <Button
              type="button"
              variant="outline"
              size="sm"
              disabled={invalid || setMaintenance.isPending}
              onClick={() => setConfirming(true)}
            >
              Turn on
            </Button>
          )}
        </div>
      )}
      <ConfirmDialog
        open={confirming}
        title={`Put ${envName} in maintenance?`}
        body={<p className="text-[13px]">Every visitor gets a 503 page until you turn it off.</p>}
        confirmLabel="Turn on maintenance"
        pending={setMaintenance.isPending}
        onConfirm={() => void apply(true)}
        onCancel={() => setConfirming(false)}
      />
    </Field>
  );
}
