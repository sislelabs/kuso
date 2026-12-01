// The environments a project grant is limited to; [] is no limit. Mirrors
// auth.EnvNonProduction and GrantEnvironmentNames on the server.

export const NON_PRODUCTION = "non-production";

export function envLimitLabel(envs: readonly string[]): string {
  if (envs.length === 0) return "Every environment";
  if (envs.length === 1 && envs[0] === NON_PRODUCTION) return "All but production";
  return `Only ${envs.join(", ")}`;
}

// envLimitOptions lists what a picker offers: no limit, all but production,
// each environment, and the current value when it is none of those.
export function envLimitOptions(names: readonly string[], current: readonly string[]): string[][] {
  const out: string[][] = [[], [NON_PRODUCTION], ...names.filter((n) => n !== "production").map((n) => [n])];
  if (!out.some((o) => o.join(",") === current.join(","))) out.push([...current]);
  return out;
}

export function parseEnvLimit(value: string): string[] {
  return value === "" ? [] : value.split(",");
}

// coversEnvironment is the server's rule: production and an unlabelled
// environment are never inside a limit.
export function coversEnvironment(limit: readonly string[], env: string): boolean {
  if (env === "" || env === "production") return false;
  return limit.includes(env) || limit.includes(NON_PRODUCTION);
}
