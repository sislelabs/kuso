"use client";

import { useEffect, useId, useRef, useState } from "react";

type Checks<K extends string> = Partial<Record<K, string | false | null | undefined>>;

// The failing fields of a submit, in the order the form lists them.
export function failingFields<K extends string>(checks: Checks<K>): [K, string][] {
  return (Object.entries(checks) as [K, Checks<K>[K]][]).flatMap(([k, msg]) => (msg ? [[k, msg] as [K, string]] : []));
}

// useFieldErrors puts a form's validation next to the fields it is about:
//
//   const f = useFieldErrors<"name" | "url">();
//   if (!f.check({ name: !name && "Enter a name", url: !url && "Enter a URL" })) return;
//   <Input {...f.field("name", hintId)} /> <FieldError {...f.error("name")} />
//
// check() marks every failing field and moves focus to the first. A
// field's message goes away as soon as it is edited.
export function useFieldErrors<K extends string>() {
  const base = useId();
  const [errors, setErrors] = useState<Partial<Record<K, string>>>({});
  const focusNext = useRef<K | null>(null);
  const errorId = (k: K) => `${base}${k}-error`;

  // After the commit that renders the message, so it is read on focus.
  useEffect(() => {
    const k = focusNext.current;
    if (!k) return;
    focusNext.current = null;
    document.querySelector<HTMLElement>(`[data-field="${CSS.escape(base + k)}"]`)?.focus();
  }, [errors, base]);

  const clear = (k: K) =>
    setErrors((prev) => {
      if (!prev[k]) return prev;
      const next = { ...prev };
      delete next[k];
      return next;
    });

  return {
    check(checks: Checks<K>): boolean {
      const failing = failingFields(checks);
      focusNext.current = failing[0]?.[0] ?? null;
      const next: Partial<Record<K, string>> = {};
      for (const [k, msg] of failing) next[k] = msg;
      setErrors(next);
      return failing.length === 0;
    },
    clear,
    message: (k: K): string | undefined => errors[k],
    field: (k: K, describedBy?: string) => ({
      "data-field": base + k,
      "aria-invalid": errors[k] ? true : undefined,
      "aria-describedby": [describedBy, errors[k] && errorId(k)].filter(Boolean).join(" ") || undefined,
      onInput: () => clear(k),
    }),
    error: (k: K) => ({ id: errorId(k), children: errors[k] }),
  };
}
