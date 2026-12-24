"use client";

import { useId, useState } from "react";
import { Lock } from "lucide-react";
import { toast } from "sonner";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { ConfirmDialog } from "@/components/shared/ConfirmDialog";
import { useEnvAccess, useEnvAccessMutations, type EnvAccess } from "@/features/services";
import { toastError } from "@/lib/errors";
import type { KusoEnvironment } from "@/types/projects";
import { useOverlayDirty } from "../../workspace/dirtyContext";
import { Callout, Code, Field, FieldGrid, Section, WithSuffix, inputClass, textareaClass } from "./_primitives";
import { MAX_MESSAGE, accessStatus, maintenanceBody, messageError, minutesError } from "./accessForm";
import { AllowListControl } from "./AllowListControl";
import { PasswordEditor } from "./PasswordEditor";

// AccessSection: password, IP allowlist and maintenance mode for the viewed
// environment only. All apply on click and none restarts pods.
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
          Preview environments take their password from the project&apos;s preview settings and have no IP allowlist or maintenance mode.
        </Callout>
      ) : access.isError && !access.data ? (
        <p className="text-xs text-[var(--text-tertiary)]">Couldn&apos;t load access settings. A newer kuso server may be needed.</p>
      ) : !access.data ? (
        <p className="text-xs text-[var(--text-tertiary)]">Loading access…</p>
      ) : (
        <>
          <PasswordControl project={project} service={service} envName={envName} access={access.data} canWrite={canWrite} />
          <div className="border-t border-[var(--border-subtle)]" />
          {access.data.ipAllowList && (
            <>
              <AllowListControl
                key={JSON.stringify(access.data.ipAllowList.ranges ?? [])}
                project={project}
                service={service}
                envName={envName}
                list={access.data.ipAllowList}
                canWrite={canWrite}
              />
              <div className="border-t border-[var(--border-subtle)]" />
            </>
          )}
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
  return (
    <PasswordEditor
      enabled={access.password.enabled}
      username={access.password.username}
      subject={envName}
      offHint="Off. Anyone with the URL can open it."
      canWrite={canWrite}
      save={setPassword}
      clear={clearPassword}
    />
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
  useOverlayDirty("maintenance", dirty && canWrite, {
    onDiscard: () => {
      setMessage(current.message ?? "");
      setMinutes(currentMinutes);
    },
  });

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
