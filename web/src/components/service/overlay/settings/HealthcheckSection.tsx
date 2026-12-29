"use client";

import { HeartPulse } from "lucide-react";
import { Input } from "@/components/ui/input";
import { stopsFirst } from "@/lib/rollout-gap";
import { Section, Field, FieldGrid, SwitchField, WithSuffix, Callout, Code, monoInputClass, type SectionProps } from "./_primitives";
import { HC_DEFAULTS, secondsUntilRestart } from "./healthcheckPatch";
import { HealthcheckTestButton, HealthcheckTestResultView, useHealthcheckTestRunner } from "./HealthcheckTest";
import { Button } from "@/components/ui/button";
import { HEALTH_CANDIDATES, useDetectedHealthPath } from "./healthDetect";

const healthCandidateList = HEALTH_CANDIDATES.join(", ");

// HealthcheckSection edits spec.healthcheck. Off = the chart's default TCP
// readiness check (the port accepts connections) with no liveness probe.
// On = HTTP readiness AND liveness against the path, so a process that
// still accepts connections but has stopped answering gets restarted.
export function HealthcheckSection({
  state,
  setState,
  project,
  service,
  env,
}: SectionProps & { project: string; service: string; env: string }) {
  const on = state.hcEnabled;
  const tester = useHealthcheckTestRunner({ project, service, env, path: state.hcPath, port: state.hcPort || state.port });
  const set = (patch: Partial<typeof state>) => setState((s) => ({ ...s, ...patch }));
  const restartAfter = secondsUntilRestart(state);
  const detected = useDetectedHealthPath({ project, service, env });
  const suggestion = !on ? detected.data : null;
  const num = (id: string, value: string, key: "hcDelay" | "hcPeriod" | "hcTimeout" | "hcThreshold" | "hcLivenessThreshold", placeholder: number, suffix: string) => (
    <WithSuffix suffix={suffix}>
      <Input
        id={id}
        type="number"
        inputMode="numeric"
        min={1}
        value={value}
        onChange={(e) => {
          const v = e.target.value;
          setState((s) => ({ ...s, [key]: v }));
        }}
        placeholder={String(placeholder)}
        className={monoInputClass}
      />
    </WithSuffix>
  );

  return (
    <Section
      id="healthcheck"
      title="Health check"
      icon={HeartPulse}
      status={on && state.hcPath.trim() ? `HTTP ${state.hcPath.trim()}` : "Port check"}
      description="How kuso decides a new version is ready for traffic, and when to restart one that stopped responding."
      footerNote="Deploying restarts the service with the new check."
    >
      <SwitchField
        label="HTTP health check"
        hint={
          on ? (
            <>
              kuso sends <Code>GET {state.hcPath.trim() || "/health"}</Code> to each instance. A 2xx or 3xx answer means
              healthy.
            </>
          ) : (
            "Off: a new version gets traffic as soon as its port accepts connections, and it's never restarted for being unresponsive."
          )
        }
        on={on}
        onChange={(v) => set({ hcEnabled: v, ...(v && !state.hcPath.trim() ? { hcPath: suggestion ?? "/health" } : {}) })}
      />
      {!on && !suggestion && detected.canProbe && (
        <div className="flex flex-wrap items-center gap-3 text-xs leading-relaxed text-[var(--text-secondary)]">
          <span className="min-w-0 flex-1 basis-60">
            {detected.isFetched && !detected.isFetching ? (
              <>None of {healthCandidateList} answered with a 2xx.</>
            ) : (
              <>
                kuso can try {healthCandidateList} on a running instance. A path your app doesn&apos;t have shows in its
                logs as a 404.
              </>
            )}
          </span>
          <Button size="sm" variant="secondary" onClick={detected.detect} disabled={detected.isFetching}>
            {detected.isFetching ? "Looking…" : "Look for a health path"}
          </Button>
        </div>
      )}
      {suggestion && (
        <Callout>
          <div className="flex flex-wrap items-center gap-3">
            <span className="min-w-0 flex-1 basis-60">
              Your app answers <Code>GET {suggestion}</Code> with a 2xx. Using it lets kuso hold traffic until the app is
              really up.
            </span>
            <Button size="sm" variant="secondary" onClick={() => set({ hcEnabled: true, hcPath: suggestion })}>
              Use {suggestion} as health check
            </Button>
          </div>
        </Callout>
      )}
      {on && (
        <>
          <FieldGrid>
            <Field label="Path" hint="Must answer without authentication." htmlFor="hc-path">
              <div className="flex items-center gap-2">
                <Input
                  id="hc-path"
                  value={state.hcPath}
                  onChange={(e) => set({ hcPath: e.target.value })}
                  placeholder="/health"
                  spellCheck={false}
                  className={monoInputClass}
                />
                <HealthcheckTestButton runner={tester} />
              </div>
            </Field>
            <Field label="Port" hint="Blank uses the service port." htmlFor="hc-port">
              <Input
                id="hc-port"
                type="number"
                inputMode="numeric"
                min={1}
                max={65535}
                value={state.hcPort}
                onChange={(e) => set({ hcPort: e.target.value })}
                placeholder={state.port || "service port"}
                className={monoInputClass}
              />
            </Field>
          </FieldGrid>
          <HealthcheckTestResultView runner={tester} />
          <FieldGrid>
            <Field
              label="Initial delay"
              hint="Wait this long after the app starts listening before the first check."
              htmlFor="hc-delay"
            >
              {num("hc-delay", state.hcDelay, "hcDelay", HC_DEFAULTS.delay, "seconds")}
            </Field>
            <Field label="Check interval" hint="How often each instance is checked." htmlFor="hc-period">
              {num("hc-period", state.hcPeriod, "hcPeriod", HC_DEFAULTS.period, "seconds")}
            </Field>
            <Field label="Timeout" hint="A slower answer counts as a failure." htmlFor="hc-timeout">
              {num("hc-timeout", state.hcTimeout, "hcTimeout", HC_DEFAULTS.timeout, "seconds")}
            </Field>
            <Field
              label="Failure threshold"
              hint="Failed checks in a row before an instance is taken out of traffic."
              htmlFor="hc-threshold"
            >
              {num("hc-threshold", state.hcThreshold, "hcThreshold", HC_DEFAULTS.threshold, "failures")}
            </Field>
            <Field
              label="Restart path"
              hint="Failing here restarts the instance. Use a path that doesn't ask the database. Blank uses the path above."
              htmlFor="hc-liveness-path"
            >
              <Input
                id="hc-liveness-path"
                value={state.hcLivenessPath}
                onChange={(e) => set({ hcLivenessPath: e.target.value })}
                placeholder={state.hcPath.trim() || "/health"}
                spellCheck={false}
                className={monoInputClass}
              />
            </Field>
            <Field
              label="Failures before a restart"
              hint="Failed checks in a row before an instance is restarted."
              htmlFor="hc-liveness-threshold"
            >
              {num("hc-liveness-threshold", state.hcLivenessThreshold, "hcLivenessThreshold", Number(state.hcThreshold) || HC_DEFAULTS.threshold, "failures")}
            </Field>
          </FieldGrid>
          <p className="text-xs leading-relaxed text-[var(--text-secondary)]">
            Blank fields use the defaults. With these values an instance that stops answering is restarted after about{" "}
            {restartAfter} seconds. Slow-booting apps are safe: the check only starts once the
            port is open.
          </p>
          <Callout tone="warning">
            If the path doesn&apos;t answer, the new version never becomes ready: the deploy stalls and{" "}
            {stopsFirst(state.volumes) ? "the service stays down (its disk lets only one instance run)" : "the previous version keeps serving"}.
            Check the path responds in your app before saving.
          </Callout>
        </>
      )}
    </Section>
  );
}
