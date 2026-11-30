import type { DomainRules, KusoEnvironmentSpec } from "@/types/projects";

type EnvHosts = Pick<KusoEnvironmentSpec, "host" | "additionalHosts" | "domainRoutes">;

// rulesFor is the routing rules of one of an env's hosts.
export function rulesFor(spec: EnvHosts | undefined, host: string): DomainRules {
  const route = spec?.domainRoutes?.find((r) => r.host.toLowerCase() === host.toLowerCase());
  if (!route) return {};
  const { path, stripPath, redirectTo, headers } = route;
  return { path, stripPath, redirectTo, headers };
}

// customPublicHost is the custom host the app answers on: one that serves
// the whole host, else one limited to a path. A redirect never is.
export function customPublicHost(spec: EnvHosts | undefined): { host: string; path: string } | undefined {
  const hosts = (spec?.additionalHosts ?? [])
    .filter((h) => !!h)
    .map((host) => ({ host, rules: rulesFor(spec, host) }))
    .filter((h) => !h.rules.redirectTo);
  const pick = hosts.find((h) => !h.rules.path) ?? hosts[0];
  return pick && { host: pick.host, path: pick.rules.path ?? "" };
}

// ruleLabels are the short notes shown next to a domain.
export function ruleLabels(rules: DomainRules): string[] {
  const out: string[] = [];
  if (rules.redirectTo) out.push(`Redirects to ${rules.redirectTo}`);
  if (rules.path) out.push(rules.stripPath ? `Only ${rules.path}, stripped` : `Only ${rules.path}`);
  const n = Object.keys(rules.headers ?? {}).length;
  if (n > 0) out.push(n === 1 ? "1 response header" : `${n} response headers`);
  return out;
}

export function headersToText(headers: Record<string, string> | undefined): string {
  return Object.entries(headers ?? {})
    .map(([k, v]) => `${k}: ${v}`)
    .join("\n");
}

export type ParsedHeaders = { ok: true; headers: Record<string, string> } | { ok: false; error: string };

// parseHeaders reads "Name: value" lines. The server decides which names
// are allowed; this only catches what isn't a header line at all.
export function parseHeaders(text: string): ParsedHeaders {
  const headers: Record<string, string> = {};
  for (const line of text.split("\n")) {
    if (!line.trim()) continue;
    const at = line.indexOf(":");
    const name = line.slice(0, Math.max(at, 0)).trim();
    const value = line.slice(at + 1).trim();
    if (at < 0 || !/^[A-Za-z0-9-]+$/.test(name) || !value) {
      return { ok: false, error: `"${line.trim()}" isn't a header. Write one per line, as Name: value` };
    }
    headers[name] = value;
  }
  return { ok: true, headers };
}

export function pathError(path: string): string | null {
  if (!path || path === "/") return null;
  return /^(\/[A-Za-z0-9._~-]+)+\/?$/.test(path)
    ? null
    : "Start the path with / and use only letters, digits and . _ ~ -";
}
