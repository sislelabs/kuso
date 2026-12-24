import { useEffect, useRef, useState } from "react";
import { restoreDraft } from "./restore-draft";
import { changedFields, keepEdits } from "./unsaved-guard";

// useStoredForm edits a copy of what is stored. When that changes under the
// form (a save landed, or someone else's edit did), only the fields that
// weren't edited here follow it.
export function useStoredForm<T extends object>(stored: T, draftKey?: string) {
  const storedKey = JSON.stringify(stored);
  const [form, setForm] = useState(stored);
  const base = useRef(stored);
  useEffect(() => {
    const was = base.current;
    const now = JSON.parse(storedKey) as T;
    base.current = now;
    const draft = draftKey ? restoreDraft<T>(draftKey) : null;
    setForm((cur) => ({ ...keepEdits(cur, was, now), ...draft }));
  }, [storedKey, draftKey]);
  return {
    form,
    setForm,
    dirty: JSON.stringify(form) !== storedKey,
    reset: () => setForm(stored),
    draft: () => changedFields(form, stored),
    // What was sent is no longer an edit: the server's version of it, which
    // may be spelled differently, takes its place.
    markSaved: (sent: T) => {
      base.current = sent;
    },
  };
}
