"use client";

import { createContext, useContext, useId } from "react";
import type React from "react";
import { Check, CircleAlert, Zap } from "lucide-react";
import type { KusoService, KusoVolume, KusoVolumeBackup } from "@/types/projects";
import { Button } from "@/components/ui/button";
import { Switch } from "@/components/ui/switch";
import { StagedChip } from "@/components/staged/StagedChip";

export { Switch } from "@/components/ui/switch";
export { Segmented } from "@/components/ui/segmented";
import { formatCommand } from "@/lib/command";
import { cn } from "@/lib/utils";
import { displayImageTag } from "@/features/services/imageRef";
import { formatBuildArgs } from "./servicePatchExtras";
import { formatVerifyChecks } from "./verifyChecks";

// ----- shape of the entire editable surface -----

export interface PlacementRow {
  key: string;
  value: string;
}

export interface VolumeRow {
  name: string;
  mountPath: string;
  sizeGi: number;
  // Not editable in the form, but the server replaces the volume list
  // wholesale on PATCH and both are immutable on a bound PVC: dropping
  // them turns RWX into RWO and wedges the helm upgrade.
  storageClass?: string;
  accessMode?: string;
  backup?: KusoVolumeBackup;
}

export interface FormState {
  // Source
  repoURL: string;
  repoBranch: string;
  repoPath: string;
  privateSubmodules: string;
  repoInstallationID: number; // 0 = unchanged / inherit
  // repoProvider is the git-host override. "" = auto (server infers from
  // the URL host: gitlab.* → gitlab, else github). "github" | "gitlab"
  // force it. Kept as a free string so we never widen the union in the
  // form state; the write path narrows it before sending.
  repoProvider: string;
  // repoToken is the GitLab clone credential for a private GitLab repo.
  // WRITE-ONLY: the server never returns it, so this is ALWAYS "" in the
  // baseline (see fromSvc) and is never pre-filled from a read. A blank
  // field on save leaves any existing stored token untouched — the write
  // path only sends it when the user actually typed a value.
  repoToken: string;
  // watchPaths: push-build globs, one per line. "" = server default.
  watchPaths: string;
  // Networking. Custom domains aren't form state: they apply
  // immediately through the env domain endpoints (DomainsCard).
  port: string;
  internal: boolean;
  // Ingress limits. "" = inherit (project, then platform default).
  limitMaxConcurrent: string;
  limitRate: string;
  limitBurst: string;
  // Scale
  scaleMin: string;
  scaleMax: string;
  scaleCPU: string;
  // Autoscale speed overrides. "" = chart default.
  scaleUpWindow: string;
  scaleUpPods: string;
  scaleUpPercent: string;
  scaleDownWindow: string;
  // Sleep wake-on exclude paths (newline-separated). When the service
  // sleeps (min=0), any request to a listed path keeps the WHOLE
  // deployment warm — so a Stripe/GitHub webhook on a sleeping service
  // doesn't cold-start-503 the callback. Empty = no exclusions.
  sleepExcludePaths: string;
  // Sleep: sleepEnabled is spec.sleep.enabled (production env only);
  // sleepAfter is afterMinutes as a string; sleepNonProduction mirrors
  // spec.sleep.nonProduction ("" = default on).
  sleepEnabled: boolean;
  sleepAfter: string;
  sleepNonProduction: string;
  sleepServeStale: boolean;
  // Resources (pod CPU/memory requests+limits). Empty string = unset
  // (chart default). e.g. cpuRequest "100m", memRequest "128Mi".
  cpuRequest: string;
  cpuLimit: string;
  memRequest: string;
  memLimit: string;
  // Build
  runtime: string;
  // dockerfile overrides the Dockerfile filename for runtime=dockerfile
  // (relative to repo path). Empty = "Dockerfile".
  dockerfile: string;
  // Image reference for runtime=image services (registry path + tag).
  // Editing + saving these is the redeploy path for image services —
  // they bypass the build pipeline entirely.
  imageRepository: string;
  imageTag: string;
  // imagePullSecret: registry-credential Secret name ("" = anonymous).
  imagePullSecret: string;
  // Storage
  volumes: VolumeRow[];
  // Placement
  placement: PlacementRow[];
  placementNodes: string[];
  // Deploy
  previewsDisabled: boolean;
  waitForCI: boolean;
  // Uptime check: uptimeEnabled is the inverse of spec.uptime.disabled;
  // uptimePath "" = health check path, or "/".
  uptimeEnabled: boolean;
  uptimePath: string;
  // Deploy check: verifyChecks is one PATH[=STATUS][ Ns][#TEXT] per line.
  verifyGuard: boolean;
  verifyWindow: string;
  verifyChecks: string;
  // Security (advanced) — opt-in escape hatch for images that self-drop
  // root at runtime (setpriv/gosu/su-exec). capAdd is comma-separated
  // capability names without the CAP_ prefix, e.g. "SETUID, SETGID".
  // Empty capAdd + allowPrivilegeEscalation=false = kuso's hardened
  // default (drop ALL, no escalation).
  capAdd: string;
  allowPrivilegeEscalation: boolean;
  // userNamespace = spec.securityContext.hostUsers === false.
  userNamespace: boolean;
  // HTTP health check (spec.healthcheck). Off = TCP probes only. The
  // number fields are strings so blank can mean "server default".
  hcEnabled: boolean;
  hcPath: string;
  hcPort: string;
  hcDelay: string;
  hcPeriod: string;
  hcTimeout: string;
  hcThreshold: string;
  hcLivenessPath: string;
  hcLivenessThreshold: string;
  stopGrace: string;
  // Release hook — a one-off Job that runs before each deploy is
  // promoted (migrations etc). releaseCommand is the argv as command
  // text (lib/command); empty = no hook. releaseTimeout
  // is the cap in seconds as a string; "" = server default (900).
  releaseCommand: string;
  releaseTimeout: string;
  releaseRehearse: boolean;
  // Egress gates (spec.privateEgress / spec.platformApiEgress).
  privateEgress: boolean;
  platformApiEgress: boolean;
  snapshotBeforeDeploy: boolean;
  // Start command: the stored argv as command text; "" = image default.
  startCommand: string;
  // Build-time config. buildArgs is KEY=VALUE per line; publicEnv is
  // one env-var name per line.
  buildArgs: string;
  publicEnv: string;
  staticBuilderImage: string;
  staticRuntimeImage: string;
  staticBuildCmd: string;
  staticOutputDir: string;
  buildpacksBuilderImage: string;
  buildpacksLifecycleImage: string;
}

export interface SectionProps {
  state: FormState;
  setState: React.Dispatch<React.SetStateAction<FormState>>;
  // false locks the fields that choose code run with the service's
  // secrets (command, image, release hook, build command and images,
  // build args). The server requires the project admin role for them.
  canExec?: boolean;
}

// SettingsEnvContext is the environment a cloned service belongs to
// ("staging" for api-staging), "" for the project's own service. A clone's
// service-wide settings reach only that environment.
export const SettingsEnvContext = createContext("");

// SettingsAdvancedContext is true while the page shows its Advanced
// settings; Basics cards hide their own advanced fields until then.
export const SettingsAdvancedContext = createContext(true);

export function useShowAdvanced(): boolean {
  return useContext(SettingsAdvancedContext);
}

export const EXEC_LOCK_HINT =
  "Only a project admin can change this: it picks code that runs with the service's secrets.";

export function ExecLockNote({ locked }: { locked: boolean }) {
  if (!locked) return null;
  return <Callout>{EXEC_LOCK_HINT}</Callout>;
}

export interface NodeSummary {
  name: string;
  ready: boolean;
  region?: string;
  kusoLabels?: Record<string, string>;
}

export const RUNTIMES = ["dockerfile", "nixpacks", "static"] as const;

// ----- form ⇄ CR mapping -----

function numStr(n: number | undefined): string {
  return n ? String(n) : "";
}

export function fromSvc(svc?: KusoService): FormState {
  const repo = svc?.spec.repo;
  // Service-level installationId is on spec.github.installationId; the
  // type may not declare it yet (we ship that as a non-breaking
  // addition), so cast through unknown to read it without forcing a
  // type-system rev.
  const ghSpec = svc?.spec?.github;
  // provider may be surfaced on spec.repo.provider once the server
  // detects/stores it. It's non-secret, so we DO seed it into the
  // baseline (unlike the token) — an explicit value here means the
  // provider row shows the stored driver and isn't marked dirty on load.
  const repoProvider = (repo as { provider?: string } | undefined)?.provider ?? "";
  return {
    repoURL: repo?.url ?? "",
    repoBranch: repo?.defaultBranch ?? "",
    repoPath: repo?.path && repo.path !== "." ? repo.path : "",
    privateSubmodules: (repo?.privateSubmodules ?? []).join(", "),
    repoInstallationID: ghSpec?.installationId ?? 0,
    repoProvider,
    // Write-only — never returned by the server, so always blank on load.
    repoToken: "",
    watchPaths: (svc?.spec.watchPaths ?? []).join("\n"),
    port: String(svc?.spec.port ?? 8080),
    internal: !!svc?.spec?.internal,
    limitMaxConcurrent: String(svc?.spec?.requestLimits?.maxConcurrent || ""),
    limitRate: String(svc?.spec?.requestLimits?.ratePerSecond || ""),
    limitBurst: String(svc?.spec?.requestLimits?.burst || ""),
    scaleMin: String(svc?.spec.scale?.min ?? 1),
    scaleMax: String(svc?.spec.scale?.max ?? 5),
    scaleCPU: String(svc?.spec.scale?.targetCPU ?? 70),
    scaleUpWindow: String(svc?.spec.scale?.scaleUpStabilizationSeconds ?? ""),
    scaleUpPods: String(svc?.spec.scale?.scaleUpPods || ""),
    scaleUpPercent: String(svc?.spec.scale?.scaleUpPercent || ""),
    scaleDownWindow: String(svc?.spec.scale?.scaleDownStabilizationSeconds ?? ""),
    sleepExcludePaths: (svc?.spec?.sleep?.wakeOn?.excludePaths ?? []).join("\n"),
    sleepEnabled: !!svc?.spec.sleep?.enabled,
    sleepAfter: String(svc?.spec.sleep?.afterMinutes || 30),
    sleepNonProduction: svc?.spec.sleep?.nonProduction ?? "",
    sleepServeStale: !!svc?.spec.sleep?.serveStale,
    cpuRequest: String(svc?.spec.resources?.requests?.cpu ?? ""),
    cpuLimit: String(svc?.spec.resources?.limits?.cpu ?? ""),
    memRequest: String(svc?.spec.resources?.requests?.memory ?? ""),
    memLimit: String(svc?.spec.resources?.limits?.memory ?? ""),
    runtime: svc?.spec.runtime ?? "dockerfile",
    dockerfile: svc?.spec.dockerfile ?? "",
    imageRepository: svc?.spec.image?.repository ?? "",
    imageTag: displayImageTag(svc?.spec.image?.tag ?? ""),
    imagePullSecret: svc?.spec.image?.pullSecret ?? "",
    volumes: (svc?.spec.volumes ?? []).map((v: KusoVolume) => ({
      name: v.name,
      mountPath: v.mountPath,
      sizeGi: v.sizeGi ?? 1,
      ...(v.storageClass ? { storageClass: v.storageClass } : {}),
      ...(v.accessMode ? { accessMode: v.accessMode } : {}),
      ...(v.backup ? { backup: v.backup } : {}),
    })),
    placement: Object.entries(svc?.spec.placement?.labels ?? {}).map(([k, v]) => ({
      key: k,
      value: v,
    })),
    placementNodes: svc?.spec.placement?.nodes ?? [],
    // Per-service preview opt-out lives on spec.previews.disabled. The
    // KusoService type may not declare it (newer field), so cast.
    previewsDisabled:
      !!svc?.spec?.previews?.disabled,
    waitForCI: !!svc?.spec.waitForCI,
    uptimeEnabled: svc?.spec.uptime?.disabled !== true,
    uptimePath: svc?.spec.uptime?.path ?? "",
    verifyGuard: !!svc?.spec.verify?.guard,
    verifyWindow: svc?.spec.verify?.window ?? "",
    verifyChecks: formatVerifyChecks(svc?.spec.verify?.checks ?? []),
    capAdd: (svc?.spec.securityContext?.capabilities?.add ?? []).join(", "),
    allowPrivilegeEscalation: !!svc?.spec.securityContext?.allowPrivilegeEscalation,
    userNamespace: svc?.spec.securityContext?.hostUsers === false,
    hcEnabled: !!svc?.spec.healthcheck?.path,
    hcPath: svc?.spec.healthcheck?.path ?? "",
    hcPort: numStr(svc?.spec.healthcheck?.port),
    hcDelay: numStr(svc?.spec.healthcheck?.initialDelaySeconds),
    hcPeriod: numStr(svc?.spec.healthcheck?.periodSeconds),
    hcTimeout: numStr(svc?.spec.healthcheck?.timeoutSeconds),
    hcThreshold: numStr(svc?.spec.healthcheck?.failureThreshold),
    hcLivenessPath: svc?.spec.healthcheck?.livenessPath ?? "",
    hcLivenessThreshold: numStr(svc?.spec.healthcheck?.livenessFailureThreshold),
    stopGrace: numStr(svc?.spec.stopGraceSeconds),
    releaseCommand: formatCommand(svc?.spec.release?.command ?? []),
    releaseTimeout: svc?.spec.release?.timeoutSeconds ? String(svc.spec.release.timeoutSeconds) : "",
    releaseRehearse: !!svc?.spec.release?.rehearse,
    privateEgress: !!svc?.spec.privateEgress,
    platformApiEgress: !!svc?.spec.platformApiEgress,
    snapshotBeforeDeploy: !!svc?.spec.snapshotBeforeDeploy,
    startCommand: formatCommand(svc?.spec.command ?? []),
    buildArgs: formatBuildArgs(svc?.spec.buildArgs ?? {}),
    publicEnv: (svc?.spec.publicEnv ?? []).join("\n"),
    staticBuilderImage: svc?.spec.static?.builderImage ?? "",
    staticRuntimeImage: svc?.spec.static?.runtimeImage ?? "",
    staticBuildCmd: svc?.spec.static?.buildCmd ?? "",
    staticOutputDir: svc?.spec.static?.outputDir ?? "",
    buildpacksBuilderImage: svc?.spec.buildpacks?.builderImage ?? "",
    buildpacksLifecycleImage: svc?.spec.buildpacks?.lifecycleImage ?? "",
  };
}

// isEqual compares two form states. JSON.stringify is fine for this
// shape (no Date / Map / Set).
export function isEqual(a: FormState, b: FormState): boolean {
  return JSON.stringify(a) === JSON.stringify(b);
}


// ----- layout primitives shared by every section -----
//
// Vercel-style cards: title + description, then each field as label and
// hint ABOVE a full-width control, then a footer with the card's save
// state. Hints are sans at 12px; mono is reserved for literal values.

// Shared control classes so textareas match <Input>; selects use ui/select.
export const textareaClass =
  "block w-full min-w-0 rounded-sm border bg-input px-3 py-2 font-mono text-[12px] leading-5 text-[var(--text-primary)] outline-none transition-colors placeholder:text-muted-foreground focus-visible:border-ring focus-visible:ring-3 focus-visible:ring-ring/50 disabled:cursor-not-allowed disabled:opacity-50";
export const inputClass = "h-8 text-[13px] md:text-[13px]";
export const monoInputClass = "h-8 font-mono text-[12px] md:text-[12px]";

export interface SectionSaveStatus {
  // "staged": edits wait for the staged-changes deploy (no Save here).
  // "immediate": the card saves on its own and says so (volumes).
  // Unset: a plain per-card save (project settings).
  mode?: "staged" | "immediate";
  dirty: boolean;
  saving: boolean;
  // Set for a few seconds after a successful save of this card.
  saved: boolean;
  error: string | null;
}

export interface SettingsSaveApi {
  canWrite: boolean;
  status: (section: string) => SectionSaveStatus | null;
  save: (section: string) => void;
  discard: (section: string) => void;
}

const SettingsSaveContext = createContext<SettingsSaveApi | null>(null);
export const SettingsSaveProvider = SettingsSaveContext.Provider;

export function useCanWriteSettings(): boolean {
  return useContext(SettingsSaveContext)?.canWrite ?? false;
}

export function Section({
  id,
  title,
  icon: Icon,
  description,
  status,
  footerNote,
  children,
  tone = "default",
  scope = "all",
  applies,
}: {
  id: string;
  title: string;
  // How a card without a staged/immediate save commits: "now" for cards
  // whose controls write on click (domains, alert rules), "none" for
  // cards that only link elsewhere. Saveable cards get it from context.
  applies?: "now" | "none";
  // Which environments a save touches: "all" for service-spec fields,
  // an env name for per-environment cards, "none" to say nothing.
  scope?: "all" | "none" | { env: string };
  icon: React.ComponentType<{ className?: string }>;
  description?: React.ReactNode;
  // Short summary pill in the header ("autoscales 1 → 3").
  status?: React.ReactNode;
  // Shown in the footer while the card is clean, e.g. what a save does.
  footerNote?: React.ReactNode;
  children: React.ReactNode;
  tone?: "default" | "danger";
}) {
  const headingId = useId();
  const cloneOf = useContext(SettingsEnvContext);
  const saveCtx = useContext(SettingsSaveContext);
  const st = saveCtx?.status(id);
  // A service-spec card the caller may not change (a viewer, or an editor
  // under the production rule) is read-only, not editable-then-refused.
  // Volumes also holds the environment's backups, which have their own gate.
  const locked = !!st && !saveCtx?.canWrite && id !== "volumes";
  const staged = !!st && st.mode === "staged" && st.dirty;
  const commit: CommitMode | null = st?.mode === "staged" ? "staged" : st?.mode === "immediate" || applies === "now" ? "now" : null;
  return (
    <section
      id={id}
      aria-labelledby={headingId}
      data-staged={staged || undefined}
      className={cn(
        "scroll-mt-16 md:scroll-mt-4 rounded-lg border bg-[var(--bg-secondary)]",
        tone === "danger" ? "border-[var(--error)]/35" : "border-[var(--border-subtle)]",
        staged && "border-l-[3px] border-l-[var(--accent)]",
      )}
    >
      <header className="flex items-start gap-3 px-4 pt-4 sm:px-5 sm:pt-5">
        <Icon
          className={cn(
            "mt-0.5 h-4 w-4 shrink-0",
            tone === "danger" ? "text-[var(--error)]" : "text-[var(--text-tertiary)]",
          )}
        />
        <div className="min-w-0 flex-1">
          <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
            <h2
              id={headingId}
              data-section-heading
              tabIndex={-1}
              className={cn(
                "outline-none focus-visible:underline focus-visible:underline-offset-4",
                "font-heading text-[15px] font-semibold tracking-tight",
                tone === "danger" && "text-[var(--error)]",
              )}
            >
              {title}
            </h2>
            {staged ? <StagedChip /> : commit === "now" && <CommitModeChip />}
            {scope !== "none" && (
              <span className="text-xs text-[var(--text-tertiary)]">
                {scope !== "all"
                  ? `Only the ${scope.env} environment`
                  : cloneOf
                    ? `Only ${cloneOf}`
                    : "Applies to all environments"}
              </span>
            )}
            {status && (
              <span className="rounded-full border border-[var(--border-subtle)] px-2 py-0.5 text-xs text-[var(--text-secondary)]">
                {status}
              </span>
            )}
          </div>
          {description && (
            <p className="mt-1 text-[13px] leading-relaxed text-[var(--text-secondary)]">{description}</p>
          )}
        </div>
      </header>
      <fieldset disabled={locked} className="min-w-0 space-y-5 px-4 py-4 sm:px-5 sm:py-5">
        {children}
      </fieldset>
      <SectionFooter section={id} note={footerNote} />
    </section>
  );
}

type CommitMode = "staged" | "now";

// The settings page says once, at the top, that edits are staged. Only
// the cards that write at once carry a chip.
function CommitModeChip() {
  const title = "Changes here take effect as soon as you save or click. They aren't staged.";
  return (
    <span
      title={title}
      className="inline-flex items-center gap-1 rounded-full border border-[var(--border-subtle)] px-2 py-px text-xs text-[var(--text-secondary)]"
    >
      <Zap aria-hidden className="h-3 w-3" />
      Applies now
      <span className="sr-only">. {title}</span>
    </span>
  );
}

function SectionFooter({ section, note }: { section: string; note?: React.ReactNode }) {
  const ctx = useContext(SettingsSaveContext);
  const st = ctx?.status(section);
  if (!ctx || !st) return null;
  const staged = st.mode === "staged";
  let left: React.ReactNode = note ? <span>{note}</span> : null;
  if (st.error) {
    left = (
      <span role="alert" className="inline-flex items-start gap-1.5 text-[var(--error)]">
        <CircleAlert className="mt-px h-3.5 w-3.5 shrink-0" />
        <span className="break-words">{st.error}</span>
      </span>
    );
  } else if (st.dirty) {
    left = staged ? (
      <span className="text-[var(--text-primary)]">Staged. Deploys with your other staged changes.</span>
    ) : (
      <span className="inline-flex items-center gap-1.5 text-[var(--text-primary)]">
        <span aria-hidden className="h-1.5 w-1.5 rounded-full bg-[var(--warning)]" />
        Unsaved changes
      </span>
    );
  } else if (st.saved) {
    left = (
      <span className="inline-flex items-center gap-1.5 text-[var(--success)]">
        <Check className="h-3.5 w-3.5" />
        Saved
      </span>
    );
  }
  // A clean staged card has nothing to say; only its live region stays.
  if (staged && ctx.canWrite && !st.dirty && !left) return <footer><div aria-live="polite" /></footer>;
  return (
    <footer className="flex min-h-12 flex-wrap items-center gap-x-3 gap-y-2 rounded-b-lg border-t border-[var(--border-subtle)] bg-[var(--bg-primary)]/40 px-4 py-2.5 sm:px-5">
      <div aria-live="polite" className="min-w-0 flex-1 basis-52 text-xs leading-relaxed text-[var(--text-secondary)]">
        {left}
      </div>
      {!ctx.canWrite ? (
        <span className="text-xs text-[var(--text-tertiary)]">Read-only for your role</span>
      ) : staged ? (
        st.dirty && (
          <Button variant="ghost" size="sm" onClick={() => ctx.discard(section)}>
            Discard
          </Button>
        )
      ) : (
        <div className="flex shrink-0 items-center gap-2">
          {st.mode === "immediate" && <span className="text-xs text-[var(--text-tertiary)]">Applies immediately</span>}
          {st.dirty && (
            <Button variant="ghost" size="sm" onClick={() => ctx.discard(section)} disabled={st.saving}>
              Discard
            </Button>
          )}
          <Button
            size="sm"
            variant={st.dirty ? "default" : "outline"}
            onClick={() => ctx.save(section)}
            disabled={!st.dirty || st.saving}
            disabledReason={!st.dirty && !st.saving ? "No changes to save in this section" : undefined}
          >
            {st.saving ? "Saving…" : "Save"}
          </Button>
        </div>
      )}
    </footer>
  );
}

// A search or deep-link jump outlines the field it lands on for a moment
// (reveal.ts sets data-flash).
const FLASH_CLASS =
  "rounded-md transition-shadow duration-500 data-[flash=true]:ring-2 data-[flash=true]:ring-[var(--ring)] data-[flash=true]:ring-offset-4 data-[flash=true]:ring-offset-[var(--bg-secondary)]";

// Field: label + hint above a full-width control.
export function Field({
  label,
  hint,
  htmlFor,
  children,
  className,
  anchorId,
}: {
  label: React.ReactNode;
  hint?: React.ReactNode;
  // Deep-link target (#branch): CTAs and settings search land on the
  // field itself, not just its card.
  anchorId?: string;
  // When set, the label is a real <label for>; otherwise the control
  // should carry its own aria-label.
  htmlFor?: string;
  children: React.ReactNode;
  className?: string;
}) {
  return (
    <div
      id={anchorId}
      data-settings-field={htmlFor ?? anchorId ?? ""}
      className={cn("flex min-w-0 flex-col gap-2", FLASH_CLASS, anchorId && "scroll-mt-20 md:scroll-mt-6", className)}
    >
      <div className="space-y-0.5">
        {htmlFor ? (
          <label htmlFor={htmlFor} data-field-label className="block text-[13px] font-medium text-[var(--text-primary)]">
            {label}
          </label>
        ) : (
          <div data-field-label className="text-[13px] font-medium text-[var(--text-primary)]">
            {label}
          </div>
        )}
        {hint && <p className="text-xs leading-relaxed text-[var(--text-secondary)]">{hint}</p>}
      </div>
      <div className="mt-auto min-w-0 space-y-2">{children}</div>
    </div>
  );
}

// FieldGrid puts short related fields side by side on wider screens
// (min/max replicas, request/limit) and stacks them on phones.
export function FieldGrid({ children, cols = 2 }: { children: React.ReactNode; cols?: 2 | 3 }) {
  return (
    <div className={cn("grid grid-cols-1 gap-4", cols === 2 ? "sm:grid-cols-2" : "sm:grid-cols-3")}>
      {children}
    </div>
  );
}

// SwitchField: a boolean setting. Label + hint on the left, the switch on
// the right; the hint still gets the full remaining width.
export function SwitchField({
  label,
  hint,
  on,
  onChange,
  disabled,
  stateLabel,
}: {
  label: string;
  hint?: React.ReactNode;
  on: boolean;
  onChange: (next: boolean) => void;
  disabled?: boolean;
  // Optional word next to the switch ("Sleeps when idle" / "Always on").
  stateLabel?: string;
}) {
  const labelId = useId();
  const hintId = useId();
  const fieldId = useId();
  return (
    <div id={fieldId} data-settings-field={fieldId} className={cn("flex items-start justify-between gap-4", FLASH_CLASS)}>
      <div className="min-w-0 space-y-0.5">
        <div id={labelId} data-field-label className="text-[13px] font-medium text-[var(--text-primary)]">
          {label}
        </div>
        {hint && (
          <p id={hintId} className="text-xs leading-relaxed text-[var(--text-secondary)]">
            {hint}
          </p>
        )}
      </div>
      <div className="flex shrink-0 items-center gap-2 pt-0.5">
        {stateLabel && <span className="hidden text-xs text-[var(--text-secondary)] sm:inline">{stateLabel}</span>}
        <Switch
          on={on}
          onChange={onChange}
          disabled={disabled}
          labelledBy={labelId}
          describedBy={hint ? hintId : undefined}
        />
      </div>
    </div>
  );
}

// Suffix renders a unit after a short numeric input ("%", "min", "Gi").
export function WithSuffix({ suffix, children }: { suffix: string; children: React.ReactNode }) {
  return (
    <div className="flex items-center gap-2">
      <div className="w-28 shrink-0">{children}</div>
      <span className="text-xs text-[var(--text-secondary)]">{suffix}</span>
    </div>
  );
}

// Callout: an inline explanatory or warning block inside a card.
export function Callout({
  tone = "info",
  children,
}: {
  tone?: "info" | "warning" | "danger";
  children: React.ReactNode;
}) {
  return (
    <div
      className={cn(
        "rounded-md border px-3 py-2.5 text-xs leading-relaxed",
        tone === "info" && "border-[var(--border-subtle)] bg-[var(--bg-primary)]/50 text-[var(--text-secondary)]",
        tone === "warning" && "border-[var(--warning)]/35 bg-[var(--warning-subtle)] text-[var(--text-primary)]",
        tone === "danger" && "border-[var(--error)]/35 bg-[var(--error-subtle)] text-[var(--text-primary)]",
      )}
    >
      {children}
    </div>
  );
}

// Code renders an inline literal (path, key, host) inside sans prose.
export function Code({ children }: { children: React.ReactNode }) {
  return (
    <code className="rounded bg-[var(--bg-tertiary)] px-1 py-px font-mono text-xs text-[var(--text-primary)]">
      {children}
    </code>
  );
}
