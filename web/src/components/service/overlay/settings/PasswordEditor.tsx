"use client";

import { useId, useState } from "react";
import type { UseMutationResult } from "@tanstack/react-query";
import { toast } from "sonner";
import { Button } from "@/components/ui/button";
import { CopyButton } from "@/components/ui/copy-button";
import { Input } from "@/components/ui/input";
import { ConfirmDialog } from "@/components/shared/ConfirmDialog";
import type { EnvPasswordResult } from "@/features/services";
import { toastError } from "@/lib/errors";
import { Callout, Code, Field, FieldGrid, monoInputClass } from "./_primitives";
import { passwordError, usernameError } from "./accessForm";

interface PasswordEditorProps {
  enabled: boolean;
  username?: string;
  // What the password is in front of, for messages ("staging", "previews").
  subject: string;
  offHint: React.ReactNode;
  // Set when the password isn't one kuso made, e.g. a Secret named by hand.
  onHint?: React.ReactNode;
  canWrite: boolean;
  save: UseMutationResult<EnvPasswordResult, Error, { username?: string; password?: string }>;
  clear: UseMutationResult<void, Error, void>;
}

// PasswordEditor sets, replaces and removes one basic-auth password. A
// generated one is shown until dismissed and never again.
export function PasswordEditor({ enabled: on, username: current, subject, offHint, onHint, canWrite, save: setPassword, clear: clearPassword }: PasswordEditorProps) {
  const ids = useId();
  const [editing, setEditing] = useState(false);
  const [removing, setRemoving] = useState(false);
  const [username, setUsername] = useState(current ?? "");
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
      toast.success(on ? "Password changed" : `Password set. ${subject} will ask for it within a few seconds.`);
    } catch (e) {
      toastError(e, "Couldn't set the password");
    }
  };

  const remove = async () => {
    try {
      await clearPassword.mutateAsync();
      setIssued(null);
      toast.success(`Password removed. ${subject} will be public within a few seconds.`);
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
        on
          ? (onHint ?? (
              <>
                Visitors must sign in{current ? <> as <Code>{current}</Code></> : null}.
              </>
            ))
          : offHint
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
            here that expects its own <Code>Authorization</Code> header, and webhooks, stop working. An IP allowlist leaves the header alone.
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
        title={`Make ${subject} public?`}
        body={<p className="text-[13px]">Anyone with the URL can open it as soon as the ingress updates.</p>}
        confirmLabel="Remove password"
        pending={clearPassword.isPending}
        onConfirm={() => void remove()}
        onCancel={() => setRemoving(false)}
      />
    </Field>
  );
}
