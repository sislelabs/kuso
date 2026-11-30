"use client";

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { clearPreviewPassword, envsQueryKey, getPreviewPassword, setPreviewPassword } from "@/features/projects";
import { Code } from "@/components/service/overlay/settings/_primitives";
import { PasswordEditor } from "@/components/service/overlay/settings/PasswordEditor";

// PreviewPasswordField: one password in front of every PR preview of the
// project, live ones included. Applies on click, not with the form.
export function PreviewPasswordField({ project, canWrite }: { project: string; canWrite: boolean }) {
  const qc = useQueryClient();
  const queryKey = ["projects", project, "previews", "password"] as const;
  const state = useQuery({
    queryKey,
    queryFn: () => getPreviewPassword(project),
    retry: false,
    meta: { skipGlobalErrorToast: true },
  });
  const onSuccess = () => {
    qc.invalidateQueries({ queryKey });
    qc.invalidateQueries({ queryKey: envsQueryKey(project) });
  };
  const save = useMutation({
    meta: { skipGlobalErrorToast: true },
    mutationFn: (body: { username?: string; password?: string }) => setPreviewPassword(project, body),
    onSuccess,
  });
  const clear = useMutation({
    meta: { skipGlobalErrorToast: true },
    mutationFn: () => clearPreviewPassword(project),
    onSuccess,
  });
  // Servers older than the endpoint have no control to offer.
  if (!state.data) return null;
  const { enabled, username, source, secret, previews, total } = state.data;
  return (
    <PasswordEditor
      enabled={enabled}
      username={username}
      subject="Previews"
      offHint="Off. Anyone with a preview's URL can open it."
      onHint={
        source === "secret" ? (
          <>
            Visitors sign in with a login from the Secret <Code>{secret}</Code>. Setting a password here replaces it.
          </>
        ) : (
          <>
            Visitors must sign in{username ? <> as <Code>{username}</Code></> : null}. In front of {previews} of {total} live previews.
          </>
        )
      }
      canWrite={canWrite}
      save={save}
      clear={clear}
    />
  );
}
