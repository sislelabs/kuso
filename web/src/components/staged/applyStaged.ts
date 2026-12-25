import type { QueryClient } from "@tanstack/react-query";
import { ApiError } from "@/lib/api-client";
import { answerLost } from "@/lib/error-kind";
import { describeError } from "@/lib/errors";
import { ChangeRequested, inRequestMode } from "@/lib/requestMode";
import type { KusoEnvVar } from "@/types/projects";
import {
  getService,
  getServiceEnv,
  patchService,
  setServiceEnvValue,
  triggerBuild,
  unsetServiceEnvVar,
  type TriggerBuildResult,
} from "@/features/services/api";
import { applyServiceChanges, type SeenVar, type ServiceChangesResult } from "@/features/staged";
import type { StagedService } from "@/features/staged";
import type { FormState } from "@/components/service/overlay/settings/_primitives";
import type { LiveVar } from "./liveEnv";
import { planService, unseenChanges, type ServicePlan } from "./plan";

export interface ServiceApplyOutcome {
  appliedEnv: string[];
  settingsApplied: boolean;
  // Item key ("env:NAME" | "settings") → error.
  errors: Record<string, string>;
  // The server predates the batch endpoint: items went one by one and the
  // pods may have restarted more than once.
  sequential: boolean;
  // Set when the plan builds: the build the apply started, or why it
  // couldn't start (the settings are applied either way).
  build?: { ok: true; result: TriggerBuildResult } | { ok: false; error: string };
  // Request mode: nothing was applied, the whole batch became one change
  // request for the project admins.
  requested?: ChangeRequested;
  // The server never answered, and what is live doesn't show all of it
  // applied: whether it still will be is unknown.
  unanswered?: boolean;
}

// applyStagedService applies one service's staged edits. It reads the
// service fresh so the patch is built against what's deployed now, then
// sends everything in one request (one rollout per environment). An old
// server without the batch endpoint gets the per-item calls instead.
export async function applyStagedService(
  project: string,
  service: string,
  staged: StagedService,
  message: string,
  opts: {
    neverDeployed?: boolean;
    envSeen?: Record<string, SeenVar | null>;
    // The settings the review showed as current.
    settingsSeen?: FormState;
    // Reads the server's variables the way the editor writes them.
    toLive?: (vars: readonly KusoEnvVar[]) => ReadonlyMap<string, LiveVar>;
  } = {},
): Promise<ServiceApplyOutcome> {
  const svc = await getService(project, service);
  const plan = planService(svc, staged, opts);
  if (unseenChanges(staged, opts.settingsSeen, plan.baseline).length > 0) {
    return {
      appliedEnv: [],
      settingsApplied: false,
      errors: { request: "Nothing was applied: someone changed a setting you staged after this review was opened. Check its current value, then deploy again." },
      sequential: false,
    };
  }
  const errors: Record<string, string> = {};
  if (plan.settingsError) errors.settings = plan.settingsError;
  const settingsStaged = !!staged.settings && Object.keys(staged.settings.fields).length > 0;
  const patch = plan.settingsError ? undefined : plan.patch;

  let res: ServiceChangesResult | null = null;
  let sequential = false;
  let unanswered = false;
  if (plan.envSet.length || plan.envUnset.length || patch) {
    try {
      res = await applyServiceChanges(project, service, {
        envSet: plan.envSet,
        envUnset: plan.envUnset,
        patch,
        message: message.trim() || undefined,
        // The editor badges a value that overrides a shared secret; the
        // server refuses one only for callers that never saw it.
        force: true,
        // A change request is applied later, as the admin who approves it,
        // so what this user saw isn't theirs to match.
        envSeen: inRequestMode(project) ? undefined : opts.envSeen,
      });
    } catch (e) {
      if (e instanceof ChangeRequested) return { appliedEnv: [], settingsApplied: false, errors, sequential, requested: e };
      if (e instanceof ApiError && e.code === "env_changed") {
        return { appliedEnv: [], settingsApplied: false, errors: { ...errors, request: e.message }, sequential };
      }
      if (answerLost(e)) {
        if (inRequestMode(project)) {
          errors.request = "The server didn't answer. Look under Change requests before asking again.";
          return { appliedEnv: [], settingsApplied: false, errors, sequential, unanswered: true };
        }
        res = await findApplied(project, service, staged, plan, opts.toLive);
        unanswered = res.results.some((r) => !r.ok);
      } else if (!(e instanceof ApiError && (e.status === 404 || e.status === 405))) {
        const msg = describeError(e, "Request failed");
        for (const s of plan.envSet) errors[`env:${s.name}`] = msg;
        for (const n of plan.envUnset) errors[`env:${n}`] = msg;
        if (patch) errors.settings = msg;
        return { appliedEnv: [], settingsApplied: false, errors, sequential };
      } else {
        sequential = true;
        res = await applySequentially(project, service, plan.envSet, plan.envUnset, patch);
      }
    }
  }

  const appliedEnv: string[] = [];
  let settingsApplied = settingsStaged && !plan.settingsError && !patch; // nothing effective to send
  for (const r of res?.results ?? []) {
    if (r.kind === "patch") {
      if (r.ok) settingsApplied = true;
      else errors.settings = r.error ?? "Failed";
    } else if (r.name) {
      if (r.ok) appliedEnv.push(r.name);
      else errors[`env:${r.name}`] = r.error ?? "Failed";
    }
  }
  if (res?.flushError) {
    // Items are saved but the env CRs weren't rewritten: say so instead of
    // reporting a clean deploy.
    errors.rollout = `Saved, but the rollout didn't start: ${res.flushError}. Redeploy the service to apply.`;
  }
  // Source changes are stored, not built: start the build that deploys them.
  let build: ServiceApplyOutcome["build"];
  if (plan.builds && Object.keys(errors).length === 0) {
    try {
      build = { ok: true, result: await triggerBuild(project, service) };
    } catch (e) {
      build = { ok: false, error: describeError(e, "Request failed") };
    }
  }
  return { appliedEnv, settingsApplied, errors, sequential, build, ...(unanswered ? { unanswered } : {}) };
}

// Between looks at the live service after a lost answer. The server may
// still be working on the request, or be restarting.
const LOOK_AGAIN_MS = [1000, 2000, 4000, 8000];

// findApplied works out what became of a request whose answer was lost, by
// comparing the live service with what was sent.
async function findApplied(
  project: string,
  service: string,
  staged: StagedService,
  sent: ServicePlan,
  toLive: ((vars: readonly KusoEnvVar[]) => ReadonlyMap<string, LiveVar>) | undefined,
): Promise<ServiceChangesResult> {
  const sentEnv = sent.envSet.length > 0 || sent.envUnset.length > 0;
  let results: ServiceChangesResult["results"] = [];
  for (const wait of LOOK_AGAIN_MS) {
    await new Promise((r) => setTimeout(r, wait));
    let svc, env;
    try {
      [svc, env] = await Promise.all([
        getService(project, service),
        sentEnv && toLive ? getServiceEnv(project, service, true) : undefined,
      ]);
    } catch {
      // Still away.
    }
    const vars = env && toLive?.(env.envVars);
    const outcome = (live: boolean | undefined) =>
      live
        ? { ok: true }
        : {
            ok: false,
            error:
              live === false
                ? "The server didn't answer, and this isn't in place yet. Deploy again to send it once more."
                : "The server didn't answer, and the value it has now can't be read. Check it before deploying again.",
          };
    const now = svc && planService(svc, staged);
    results = [
      ...sent.envSet.map((e) => {
        const v = vars?.get(e.name);
        return { kind: "env-set" as const, name: e.name, ...outcome(vars && (v ? (v.value === undefined ? undefined : v.value === e.value) : false)) };
      }),
      ...sent.envUnset.map((name) => ({ kind: "env-unset" as const, name, ...outcome(vars && !vars.has(name)) })),
      ...(sent.patch ? [{ kind: "patch" as const, ...outcome(now && !now.settingsError && !now.patch) }] : []),
    ];
    if (results.every((r) => r.ok)) break;
  }
  return { results, rolledOut: true };
}

async function applySequentially(
  project: string,
  service: string,
  envSet: { name: string; value: string }[],
  envUnset: string[],
  patch: Parameters<typeof patchService>[2] | undefined,
): Promise<ServiceChangesResult> {
  const results: ServiceChangesResult["results"] = [];
  for (const s of envSet) {
    try {
      await setServiceEnvValue(project, service, s.name, s.value);
      results.push({ kind: "env-set", name: s.name, ok: true });
    } catch (e) {
      results.push({ kind: "env-set", name: s.name, ok: false, error: describeError(e, "Failed") });
    }
  }
  for (const name of envUnset) {
    try {
      await unsetServiceEnvVar(project, service, name);
      results.push({ kind: "env-unset", name, ok: true });
    } catch (e) {
      const gone = e instanceof ApiError && e.status === 404;
      results.push({ kind: "env-unset", name, ok: gone, error: gone ? undefined : describeError(e, "Failed") });
    }
  }
  if (patch) {
    try {
      await patchService(project, service, patch);
      results.push({ kind: "patch", ok: true });
    } catch (e) {
      results.push({ kind: "patch", ok: false, error: describeError(e, "Failed") });
    }
  }
  return { results, rolledOut: true };
}

export async function refreshServiceQueries(qc: QueryClient, project: string, service: string) {
  await Promise.all([
    qc.invalidateQueries({ queryKey: ["projects", project, "services", service] }),
    qc.invalidateQueries({ queryKey: ["projects", project, "envs"] }),
    qc.invalidateQueries({ queryKey: ["projects", project], exact: true }),
  ]);
}
