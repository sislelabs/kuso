"use client";

import { useId, useState } from "react";
import { toast } from "sonner";
import { Button } from "@/components/ui/button";
import { ConfirmDialog } from "@/components/shared/ConfirmDialog";
import { useEnvAccessMutations, type EnvIPAllowList } from "@/features/services";
import { toastError } from "@/lib/errors";
import { Callout, Code, Field, SwitchField, textareaClass } from "./_primitives";
import { parseRanges, rangesError } from "./accessForm";
import { InfraDetails } from "@/components/shared/InfraDetails";

// The server explains a refused mode in ingress terms; people get a plain
// line, admins the exact reason one click down.
function Unavailable({ reason, warning }: { reason: string; warning?: boolean }) {
  return (
    <Callout tone={warning ? "warning" : "info"}>
      <p>
        {warning
          ? "This server can no longer check addresses reliably, so the allowlist may not hold."
          : "IP allowlists aren't available on this server yet. An admin can turn them on (Settings, Health)."}
      </p>
      <InfraDetails label="Details for admins" className="mt-2">
        <p className="break-words font-mono text-xs">{reason}</p>
      </InfraDetails>
    </Callout>
  );
}

interface AllowListControlProps {
  project: string;
  service: string;
  envName: string;
  list: EnvIPAllowList;
  canWrite: boolean;
}

// AllowListControl limits the env's hosts to some client addresses. The
// server refuses a mode it can't trust here; its reason is shown up front.
export function AllowListControl({ project, service, envName, list, canWrite }: AllowListControlProps) {
  const { setIPAllowList, clearIPAllowList } = useEnvAccessMutations(project, service, envName);
  const id = useId();
  const saved = (list.ranges ?? []).join("\n");
  const [text, setText] = useState(saved);
  const [behindProxy, setBehindProxy] = useState(list.behindProxy ?? false);
  const [confirming, setConfirming] = useState<"set" | "clear" | null>(null);

  const reason = behindProxy ? list.proxyReason : list.directReason;
  const error = rangesError(text);
  const dirty = parseRanges(text).join("\n") !== saved || behindProxy !== (list.behindProxy ?? false);
  const usable = !list.directReason || !list.proxyReason;

  const save = async () => {
    try {
      await setIPAllowList.mutateAsync({ ranges: parseRanges(text), behindProxy });
      toast.success("IP allowlist saved. It takes effect once the ingress has it.");
    } catch (e) {
      toastError(e, "Couldn't save the IP allowlist");
    } finally {
      setConfirming(null);
    }
  };
  const clear = async () => {
    try {
      await clearIPAllowList.mutateAsync();
      toast.success("IP allowlist removed");
    } catch (e) {
      toastError(e, "Couldn't remove the IP allowlist");
    } finally {
      setConfirming(null);
    }
  };

  return (
    <Field
      label="IP allowlist"
      htmlFor={canWrite && (usable || list.enabled) ? id : undefined}
      hint={
        !list.enabled
          ? "Off. Any address can connect. The Authorization header is left alone, so APIs keep working."
          : list.applied
            ? "On. Other addresses get a 403."
            : "Saved, but it isn't enforced yet. If this lasts, ask an admin to update kuso."
      }
    >
      {reason && (list.enabled || !usable) && <Unavailable reason={reason} warning={list.enabled} />}
      {canWrite && (usable || list.enabled) ? (
        <>
          <textarea
            id={id}
            rows={3}
            value={text}
            onChange={(e) => setText(e.target.value)}
            aria-invalid={!!error}
            placeholder={"203.0.113.7\n198.51.100.0/24"}
            spellCheck={false}
            className={textareaClass}
          />
          <p className="text-xs text-[var(--text-secondary)]">{error ?? "One address or CIDR range per line."}</p>
          <SwitchField
            label="Clients come through a proxy"
            hint={
              list.proxyReason
                ? "Not available on this server yet."
                : "The address is the one the proxy reports. Clients that skip the proxy are refused."
            }
            on={behindProxy}
            onChange={setBehindProxy}
            disabled={!!list.proxyReason && !behindProxy}
          />
          {!behindProxy && list.directReason && !list.proxyReason && <Unavailable reason={list.directReason} />}
          <div className="flex gap-2">
            <Button
              type="button"
              variant="outline"
              size="sm"
              disabled={!dirty || !!error || parseRanges(text).length === 0 || !!reason || setIPAllowList.isPending}
              onClick={() => setConfirming("set")}
            >
              {list.enabled ? "Update list" : "Turn on"}
            </Button>
            {list.enabled && (
              <Button type="button" variant="ghost" size="sm" onClick={() => setConfirming("clear")}>
                Remove
              </Button>
            )}
          </div>
        </>
      ) : list.enabled ? (
        <p className="break-all font-mono text-xs text-[var(--text-primary)]">{(list.ranges ?? []).join(", ")}</p>
      ) : null}
      <ConfirmDialog
        open={confirming !== null}
        title={confirming === "clear" ? `Let every address reach ${envName}?` : `Limit who can reach ${envName}?`}
        body={
          <p className="text-[13px]">
            {confirming === "clear" ? (
              "Its hosts answer any address as soon as the ingress updates."
            ) : (
              <>
                Only <Code>{parseRanges(text).join(", ")}</Code> can connect. Everyone else gets a 403.
              </>
            )}
          </p>
        }
        confirmLabel={confirming === "clear" ? "Remove allowlist" : "Save allowlist"}
        pending={setIPAllowList.isPending || clearIPAllowList.isPending}
        onConfirm={() => void (confirming === "clear" ? clear() : save())}
        onCancel={() => setConfirming(null)}
      />
    </Field>
  );
}
