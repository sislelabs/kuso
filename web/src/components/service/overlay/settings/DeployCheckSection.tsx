"use client";

import { ShieldCheck } from "lucide-react";
import { Input } from "@/components/ui/input";
import { Section, Field, SwitchField, Code, monoInputClass, textareaClass, type SectionProps } from "./_primitives";

export function DeployCheckSection({ state, setState, worker }: SectionProps & { worker: boolean }) {
  const watch = state.verifyWindow.trim() || "2m";
  return (
    <Section
      id="deploycheck"
      title="Deploy check"
      icon={ShieldCheck}
      status={state.verifyGuard ? `Watches ${watch}, goes back on a regression` : `Watches ${watch}`}
      description="After a new version serves, kuso watches it and says whether it is healthy: new errors, more 5xx answers, slower responses, restarts. The verdict shows on each deployment and in notifications."
    >
      <SwitchField
        label="Go back automatically"
        hint="On a regression, kuso goes back to the version that served before. It never does after a release hook ran on the new image; it tells you instead."
        on={state.verifyGuard}
        onChange={(v) => setState((s) => ({ ...s, verifyGuard: v }))}
      />
      <Field label="Watch for" hint="How long a new version is watched: 30s to 30m." htmlFor="verify-window">
        <Input
          id="verify-window"
          value={state.verifyWindow}
          onChange={(e) => setState((s) => ({ ...s, verifyWindow: e.target.value }))}
          spellCheck={false}
          placeholder="2m"
          className={monoInputClass}
        />
      </Field>
      {!worker && (
        <Field
          label="Checks"
          hint={
            <>
              Pages the new version must answer before it counts as deployed, one per line: <Code>/checkout=200#Add to cart</Code>{" "}
              (path, expected status, text the page contains). Add a time for a slow page: <Code>/report 25s</Code>. A failed check takes the deploy back.
            </>
          }
          htmlFor="verify-checks"
        >
          <textarea
            id="verify-checks"
            value={state.verifyChecks}
            onChange={(e) => setState((s) => ({ ...s, verifyChecks: e.target.value }))}
            placeholder={"/health\n/checkout=200#Add to cart"}
            rows={3}
            spellCheck={false}
            className={textareaClass}
          />
        </Field>
      )}
    </Section>
  );
}
