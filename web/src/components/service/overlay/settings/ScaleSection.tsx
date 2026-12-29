"use client";

import { ServiceCost } from "@/components/needs/ResourceCost";
import { Select } from "@/components/ui/select";
import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Layers3 } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { listPodSizes } from "@/features/cluster-config/api";
import { matchPodSize, podSizeFields } from "@/features/services";
import {
  Section,
  Callout,
  Field,
  FieldGrid,
  SwitchField,
  WithSuffix,
  monoInputClass,
  textareaClass,
  useShowAdvanced,
  type SectionProps,
} from "./_primitives";
import { formatCPU, formatMemory, plainCPU, plainMemory, scaleImpact, type ScaleImpact } from "./scaleImpact";
import { sleepConflict, sleepsWhenIdle, toggleSleep } from "./sleepScale";

const CUSTOM = "__custom";

type NumField = "scaleMin" | "scaleMax" | "scaleCPU" | "scaleUpWindow" | "scaleUpPods" | "scaleUpPercent" | "scaleDownWindow" | "sleepAfter";

// ScaleSection is one card for how many instances run and whether
// production sleeps: sleep owns "zero when idle", so there is no second
// control (min replicas 0) that means the same thing.
export function ScaleSection({
  state,
  setState,
  environments,
  project,
  service,
}: SectionProps & { environments: number; project?: string; service?: string }) {
  const showAdvanced = useShowAdvanced();
  const min = Number(state.scaleMin);
  const max = Number(state.scaleMax);
  const sleeps = sleepsWhenIdle(state);
  const conflict = sleepConflict(state);
  const keptWarm = state.sleepExcludePaths.trim() !== "";
  const floor = Math.max(min, 1);
  const autoscales = max > floor;
  const nonProdOn = state.sleepNonProduction !== "off";
  const hint = sleeps
    ? keptWarm
      ? "Kept warm by paths"
      : `Sleeps after ${state.sleepAfter || "30"} min`
    : autoscales
      ? `${floor}–${max} instances`
      : `${floor} instance${floor === 1 ? "" : "s"} always on`;

  // Same cache key as the admin DefaultPodSizeSection.
  const sizes = useQuery({ queryKey: ["admin", "podsizes"], queryFn: listPodSizes });
  const presets = sizes.data ?? [];
  const matched = matchPodSize(presets, state);
  const [customOpen, setCustomOpen] = useState(false);
  const showCustom = customOpen || matched === null;
  const selectValue = showCustom ? CUSTOM : (matched ?? "");

  const onPick = (v: string) => {
    if (v === CUSTOM) {
      setCustomOpen(true);
      return;
    }
    setCustomOpen(false);
    const preset = presets.find((p) => p.Name === v);
    setState((s) => ({
      ...s,
      ...(preset ? podSizeFields(preset) : { cpuRequest: "", cpuLimit: "", memRequest: "", memLimit: "" }),
    }));
  };

  const selectedPreset = presets.find((p) => p.Name === matched);

  const num = (field: NumField, id: string, opts: { min?: number; max?: number; placeholder?: string; label?: string }) => (
    <Input
      id={id}
      type="number"
      inputMode="numeric"
      value={state[field]}
      onChange={(e) => setState((s) => ({ ...s, [field]: e.target.value }))}
      min={opts.min}
      max={opts.max}
      placeholder={opts.placeholder}
      aria-label={opts.label}
      className={monoInputClass}
    />
  );
  const quantity = (field: "cpuRequest" | "cpuLimit" | "memRequest" | "memLimit", id: string, placeholder: string, label: string) => (
    <Input
      id={id}
      aria-label={label}
      value={state[field]}
      onChange={(e) => setState((s) => ({ ...s, [field]: e.target.value }))}
      placeholder={placeholder}
      className={monoInputClass}
      spellCheck={false}
    />
  );

  return (
    <Section
      id="scale"
      title="Scale and sleep"
      icon={Layers3}
      status={hint}
      description="How many instances run, how big each one is, and whether production sleeps when nobody is using it."
      footerNote="Deploying restarts the service in every environment it runs in."
    >
      <SwitchField
        label="Sleep when idle"
        hint={
          sleeps
            ? `Production stops after ${state.sleepAfter || "30"} minutes without a request and starts again on the next one, which waits a few seconds.`
            : "Production keeps running even with no traffic. Other environments still sleep when idle."
        }
        on={sleeps}
        stateLabel={sleeps ? "Sleeps" : "Always on"}
        onChange={(on) => setState((s) => toggleSleep(s, on))}
      />
      {conflict && (
        <Callout tone="warning">
          <p>
            Sleep is on, but {min} instances are set to keep running. A service can&apos;t do both, so this won&apos;t
            deploy until you pick one.
          </p>
          <div className="mt-2 flex flex-wrap gap-2">
            <Button size="sm" variant="secondary" onClick={() => setState((s) => ({ ...s, scaleMin: "1" }))}>
              Sleep, wake with 1 instance
            </Button>
            <Button size="sm" variant="secondary" onClick={() => setState((s) => ({ ...s, sleepEnabled: false }))}>
              Keep {min} running
            </Button>
          </div>
        </Callout>
      )}
      {sleeps ? (
        <FieldGrid>
          <Field label="Idle time before sleeping" hint="Below 6 it still takes 5 to 7 minutes." htmlFor="sleep-after">
            <WithSuffix suffix="minutes">{num("sleepAfter", "sleep-after", { min: 1 })}</WithSuffix>
          </Field>
          <Field label="Most instances when busy" hint="Above 1 adds instances under load." htmlFor="scale-max">
            {num("scaleMax", "scale-max", { min: 1 })}
          </Field>
        </FieldGrid>
      ) : (
        <FieldGrid>
          <Field label="Instances" hint="How many always run." htmlFor="scale-min">
            {num("scaleMin", "scale-min", { min: 1 })}
          </Field>
          <Field label="Most instances when busy" hint="Above the first number adds instances under load." htmlFor="scale-max">
            {num("scaleMax", "scale-max", { min: 1 })}
          </Field>
        </FieldGrid>
      )}
      <Field
        label="Size"
        htmlFor="scale-pod-size"
        hint={
          sizes.isError ? (
            "Couldn't load the size list. The current size is kept."
          ) : selectedPreset ? (
            <>
              Each instance gets {selectedPreset.CPURequest ? plainCPU(selectedPreset.CPURequest) : "no guaranteed"} CPU and{" "}
              {selectedPreset.MemoryRequest ? plainMemory(selectedPreset.MemoryRequest) : "no guaranteed"} memory, and can
              use up to {selectedPreset.CPULimit ? plainCPU(selectedPreset.CPULimit) : "any"} CPU and{" "}
              {selectedPreset.MemoryLimit ? plainMemory(selectedPreset.MemoryLimit) : "any"} memory.
            </>
          ) : matched === "" ? (
            "No size set: each instance uses whatever the server has spare."
          ) : (
            "CPU and memory for each instance. Sizes come from cluster settings."
          )
        }
      >
        <Select size="sm" id="scale-pod-size" value={selectValue} onChange={(e) => onPick(e.target.value)} wrapperClassName="sm:max-w-xs">
          <option value="">None</option>
          {presets.map((p) => (
            <option key={p.ID} value={p.Name}>
              {p.Name}
            </option>
          ))}
          <option value={CUSTOM}>Custom…</option>
        </Select>
      </Field>
      {showCustom && (
        // The first number is guaranteed, the second is the hard ceiling.
        <FieldGrid>
          <Field label="CPU guaranteed / most" hint={<>Cores, e.g. <span className="font-mono">250m</span> or <span className="font-mono">1</span>.</>}>
            <div className="flex items-center gap-2">
              {quantity("cpuRequest", "scale-cpu-req", "auto", "CPU guaranteed, in cores")}
              <span aria-hidden className="text-xs text-[var(--text-tertiary)]">/</span>
              {quantity("cpuLimit", "scale-cpu-lim", "auto", "Most CPU, in cores")}
            </div>
          </Field>
          <Field label="Memory guaranteed / most" hint={<>e.g. <span className="font-mono">512Mi</span> or <span className="font-mono">1Gi</span>.</>}>
            <div className="flex items-center gap-2">
              {quantity("memRequest", "scale-mem-req", "auto", "Memory guaranteed, in Mi or Gi")}
              <span aria-hidden className="text-xs text-[var(--text-tertiary)]">/</span>
              {quantity("memLimit", "scale-mem-lim", "auto", "Most memory, in Mi or Gi")}
            </div>
          </Field>
        </FieldGrid>
      )}
      <ScaleImpactSummary
        impact={scaleImpact({
          min: state.scaleMin,
          max: state.scaleMax,
          cpuRequest: state.cpuRequest,
          memRequest: state.memRequest,
          cpuLimit: state.cpuLimit,
          memLimit: state.memLimit,
          environments,
        })}
      />
      {project && service && <ServiceCost project={project} service={service} />}
      {showAdvanced && (
        <div className="space-y-5 border-t border-[var(--border-subtle)] pt-5">
          <Field label="CPU target" hint="Add an instance once average CPU passes this share of the CPU each one reserves. Above 100% is fine when little is reserved." htmlFor="scale-cpu">
            <WithSuffix suffix="%">{num("scaleCPU", "scale-cpu", { min: 1, max: 1000 })}</WithSuffix>
          </Field>
          {autoscales && (
            <FieldGrid cols={3}>
              <Field label="Scale-up delay" hint="Sustained load before adding instances." htmlFor="scale-up-window">
                <WithSuffix suffix="sec">{num("scaleUpWindow", "scale-up-window", { min: 0, max: 3600, placeholder: "120" })}</WithSuffix>
              </Field>
              <Field label="Scale-up step" hint="Instances, or % of the current count, added per minute; whichever is more.">
                <div className="flex items-center gap-2">
                  {num("scaleUpPods", "scale-up-pods", { min: 1, max: 100, placeholder: "1", label: "Instances added per minute" })}
                  <span className="text-xs text-[var(--text-secondary)]">inst.</span>
                  {num("scaleUpPercent", "scale-up-pct", { min: 1, max: 1000, placeholder: "off", label: "Percent of current instances added per minute" })}
                  <span className="text-xs text-[var(--text-secondary)]">%</span>
                </div>
              </Field>
              <Field label="Scale-down delay" hint="Low load before removing instances." htmlFor="scale-down-window">
                <WithSuffix suffix="sec">{num("scaleDownWindow", "scale-down-window", { min: 0, max: 3600, placeholder: "300" })}</WithSuffix>
              </Field>
            </FieldGrid>
          )}
          <SwitchField
            label="Sleep other environments when idle"
            hint="Staging, other named environments and PR previews."
            on={nonProdOn}
            stateLabel={nonProdOn ? "Sleeps" : "Always on"}
            onChange={() => setState((s) => ({ ...s, sleepNonProduction: s.sleepNonProduction === "off" ? "on" : "off" }))}
          />
          <SwitchField
            label="Serve last page while waking"
            hint="Anonymous visitors get the last cached copy of a page at once while the app starts. For public sites; logged-in and non-GET requests still wait."
            on={state.sleepServeStale}
            stateLabel={state.sleepServeStale ? "Stale copy" : "Wait"}
            onChange={() => setState((s) => ({ ...s, sleepServeStale: !s.sleepServeStale }))}
          />
          <Field
            label="Keep-warm paths"
            hint="One path per line, e.g. webhook endpoints that can't wait for a cold start. While any are set, this service never sleeps."
            htmlFor="sleep-keep-warm"
          >
            <textarea
              id="sleep-keep-warm"
              value={state.sleepExcludePaths}
              onChange={(e) => setState((s) => ({ ...s, sleepExcludePaths: e.target.value }))}
              placeholder={"e.g. /api/webhooks/stripe\n/api/callbacks/github"}
              rows={3}
              spellCheck={false}
              className={textareaClass}
            />
          </Field>
        </div>
      )}
    </Section>
  );
}

function range([lo, hi]: [number, number], fmt: (n: number) => string): string {
  return lo === hi ? fmt(lo) : `${fmt(lo)}–${fmt(hi)}`;
}

// ScaleImpactSummary turns per-instance sizes into what the service as a
// whole reserves: per environment across the instance range, and the
// worst case across every environment it runs in.
function ScaleImpactSummary({ impact }: { impact: ScaleImpact | null }) {
  if (!impact) return null;
  const { cpuRequest, memRequest, cpuLimit, memLimit, minPods, maxPods, environments } = impact;
  const pods = minPods === maxPods ? `${minPods} instance${minPods === 1 ? "" : "s"}` : `${minPods}–${maxPods} instances`;
  const reserved = [cpuRequest && `${range(cpuRequest, formatCPU)} CPU`, memRequest && `${range(memRequest, formatMemory)} memory`]
    .filter(Boolean)
    .join(" and ");
  const ceiling = [cpuLimit && `${range(cpuLimit, formatCPU)} CPU`, memLimit && `${range(memLimit, formatMemory)} memory`]
    .filter(Boolean)
    .join(" and ");
  const worst = [cpuRequest && `${formatCPU(cpuRequest[1] * environments)} CPU`, memRequest && `${formatMemory(memRequest[1] * environments)} memory`]
    .filter(Boolean)
    .join(" and ");
  return (
    <div className="rounded-md border border-[var(--border-subtle)] bg-[var(--bg-primary)]/50 px-3 py-2.5 text-xs leading-relaxed text-[var(--text-secondary)]">
      <p className="font-medium text-[var(--text-primary)]">Total for this service</p>
      <p className="mt-0.5">
        {reserved ? <>Each environment reserves {reserved} ({pods}).</> : <>No size set, so nothing is reserved ({pods} per environment).</>}
        {ceiling && <> Capped at {ceiling}.</>}
      </p>
      {environments > 1 && worst && (
        <p className="mt-0.5">
          Across its {environments} environments: up to {worst} at the most instances.
        </p>
      )}
    </div>
  );
}
