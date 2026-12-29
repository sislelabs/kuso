import type { PatchServiceBody } from "@/features/services";
import { formatCommand, parseCommand } from "@/lib/command";
import { fromOneLine, toOneLine } from "@/lib/one-line";
import type { FormState } from "./_primitives";

// Mirrors the server's envNameValid: build-arg keys and public-env names
// become env vars, so they must be POSIX identifiers.
const ENV_NAME_RE = /^[A-Za-z_][A-Za-z0-9_]*$/;

const buildArgLine = (key: string, value: string) => `${key}=${toOneLine(value)}`;

export function formatBuildArgs(args: Record<string, string>): string {
  return Object.keys(args)
    .sort()
    .map((k) => buildArgLine(k, args[k] ?? ""))
    .join("\n");
}

// stored keeps the value of every line the user didn't touch.
export function parseBuildArgs(
  text: string,
  stored: Record<string, string> = {},
): { args: Record<string, string> } | { error: string } {
  const args: Record<string, string> = {};
  for (const raw of text.split("\n")) {
    const line = raw.trim();
    if (!line) continue;
    const eq = line.indexOf("=");
    const key = (eq === -1 ? line : line.slice(0, eq)).trim();
    if (!ENV_NAME_RE.test(key)) {
      return { error: `Build arg "${key}" must be a POSIX env-var name (letters, digits, _; not starting with a digit)` };
    }
    if (key in args) return { error: `Build arg "${key}" is listed twice` };
    const was = Object.hasOwn(stored, key) ? stored[key] : undefined;
    if (was !== undefined && raw === buildArgLine(key, was)) {
      args[key] = was;
      continue;
    }
    const value = eq === -1 ? "" : line.slice(eq + 1);
    args[key] = was !== undefined && toOneLine(was) !== was ? fromOneLine(value) : value;
  }
  return { args };
}

export function parsePublicEnv(text: string): { names: string[] } | { error: string } {
  const names: string[] = [];
  for (const raw of text.split(/[\n,]/)) {
    const name = raw.trim();
    if (!name) continue;
    if (!ENV_NAME_RE.test(name)) return { error: `Public env "${name}" must be a POSIX env-var name` };
    if (!names.includes(name)) names.push(name);
  }
  return { names };
}

// extraServicePatch builds the PATCH fields for the settings added in the
// CLI-parity pass (egress, snapshot, start command, build-time config).
// Only changed fields are included; blocks the server replaces wholesale
// (static, buildpacks, buildArgs, publicEnv) are sent whole.
export function extraServicePatch(
  state: FormState,
  base: FormState,
  stored: { command?: string[]; buildArgs?: Record<string, string> },
): { body: PatchServiceBody } | { error: string } {
  const body: PatchServiceBody = {};
  if (state.privateEgress !== base.privateEgress) body.privateEgress = state.privateEgress;
  if (state.platformApiEgress !== base.platformApiEgress) body.platformApiEgress = state.platformApiEgress;
  if (state.snapshotBeforeDeploy !== base.snapshotBeforeDeploy) {
    body.snapshotBeforeDeploy = state.snapshotBeforeDeploy;
  }
  if (state.privateSubmodules !== base.privateSubmodules) {
    const repos = state.privateSubmodules.split(/[\s,]+/).filter(Boolean);
    const bad = repos.find((r) => !/^[\w.-]+(\/[\w.-]+)+$/.test(r));
    if (bad) return { error: `Private submodules: "${bad}" is not a repository, write owner/name` };
    body.privateSubmodules = repos;
  }
  if (state.stopGrace !== base.stopGrace) {
    const seconds = Number(state.stopGrace.trim() || "0");
    if (!Number.isInteger(seconds) || seconds < 0 || seconds > 600) {
      return { error: "Time to finish must be a whole number of seconds, 600 at most" };
    }
    body.stopGraceSeconds = seconds;
  }
  if (state.startCommand !== base.startCommand) {
    const parsed = state.startCommand.trim()
      ? parseCommand(state.startCommand)
      : ({ kind: "ok", argv: [] } as const);
    if (parsed.kind === "error") return { error: `Start command: ${parsed.error}` };
    const same = formatCommand(parsed.argv) === formatCommand(stored.command ?? []);
    if (!same) body.command = [...parsed.argv];
  }
  if (state.buildArgs !== base.buildArgs) {
    const parsed = parseBuildArgs(state.buildArgs, stored.buildArgs);
    if ("error" in parsed) return parsed;
    body.buildArgs = parsed.args;
  }
  if (state.publicEnv !== base.publicEnv) {
    const parsed = parsePublicEnv(state.publicEnv);
    if ("error" in parsed) return parsed;
    body.publicEnv = parsed.names;
  }
  if (
    state.staticBuilderImage !== base.staticBuilderImage ||
    state.staticRuntimeImage !== base.staticRuntimeImage ||
    state.staticBuildCmd !== base.staticBuildCmd ||
    state.staticOutputDir !== base.staticOutputDir
  ) {
    body.static = dropEmpty({
      builderImage: state.staticBuilderImage,
      runtimeImage: state.staticRuntimeImage,
      buildCmd: state.staticBuildCmd,
      outputDir: state.staticOutputDir,
    });
  }
  if (
    state.buildpacksBuilderImage !== base.buildpacksBuilderImage ||
    state.buildpacksLifecycleImage !== base.buildpacksLifecycleImage
  ) {
    body.buildpacks = dropEmpty({
      builderImage: state.buildpacksBuilderImage,
      lifecycleImage: state.buildpacksLifecycleImage,
    });
  }
  return { body };
}

function dropEmpty<T extends Record<string, string>>(o: T): Partial<T> {
  const out: Partial<T> = {};
  for (const k of Object.keys(o) as (keyof T)[]) {
    const v = o[k].trim();
    if (v) out[k] = v as T[keyof T];
  }
  return out;
}
