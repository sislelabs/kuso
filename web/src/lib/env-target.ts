import { cloneBaseName, envGroupName, resourceGroup } from "@/lib/env-group";
import { serviceShortName } from "@/lib/utils";
import type { KusoEnvironmentSummary } from "@/types/projects";

interface Named {
  metadata: { name: string; labels?: Record<string, string>; annotations?: Record<string, string> };
}

const SOURCE_SERVICE = "kuso.sislelabs.com/env-group-source-service";

// sourceServiceOf is the short name of the service an env group's copy was
// made from ("web" for "web-staging"), or service itself when it is no
// copy. Routes under /env-groups/{group}/services/ take this name; sending
// the copy's makes the server add the group suffix a second time.
export function sourceServiceOf(project: string, service: string, svc: Named | undefined): string {
  const src = svc?.metadata.annotations?.[SOURCE_SERVICE];
  if (src) return serviceShortName(project, src);
  const group = resourceGroup(svc?.metadata.labels);
  return group === "production" ? service : cloneBaseName(service, group);
}

// serviceLabel is the name a person reads for a service: its display name,
// else its short name, and for an env group's copy the name of the service
// it copies ("web", not "web-staging"); the environment is shown beside it.
export function serviceLabel(project: string, svc: Named & { spec?: { displayName?: string } }): string {
  const group = resourceGroup(svc.metadata.labels);
  const own = svc.spec?.displayName?.trim();
  if (own) return cloneBaseName(own, group);
  return sourceServiceOf(project, serviceShortName(project, svc.metadata.name), svc);
}

// shortNameFromURL reads the short name a URL segment means. URLs written
// by notifications have carried both "web" and "<project>-web", and a
// service may itself start with the project's name (the staging clone of
// service "shop" in project "shop" is "shop-staging"), so only the project's
// own list can tell them apart. null = not known yet.
export function shortNameFromURL(project: string, name: string, items: readonly Named[] | undefined): string | null {
  const stripped = serviceShortName(project, name);
  if (stripped === name) return name;
  if (!items) return null;
  const shorts = new Set(items.map((i) => serviceShortName(project, i.metadata.name)));
  if (shorts.has(name)) return name;
  return shorts.has(stripped) ? stripped : name;
}

// counterpartIn finds the resource that stands for `name` in env-group
// `group`: itself when it is shared, else the group's clone of it (or, from
// a clone, the base). null when the group has none.
export function counterpartIn(project: string, name: string, group: string, items: readonly Named[]): string | null {
  const rows = items.map((i) => ({ short: serviceShortName(project, i.metadata.name), group: resourceGroup(i.metadata.labels) }));
  const self = rows.find((r) => r.short === name);
  if (!self) return null;
  if (self.group === group) return name;
  const base = cloneBaseName(name, self.group);
  return rows.find((r) => r.group === group && cloneBaseName(r.short, group) === base)?.short ?? null;
}

export type EnvPlacement =
  | { kind: "here" }
  // Opened under an env it isn't part of; this is where it is.
  | { kind: "elsewhere"; service: string; env: string }
  // The env has no such service.
  | { kind: "absent" };

// placeService decides what a service page opened under an env-group may
// show. A whole-project environment runs its own copy of each service, so
// showing the production service under its name would edit production.
export function placeService(
  project: string,
  service: string,
  group: string,
  services: readonly Named[],
  envs: readonly KusoEnvironmentSummary[],
): EnvPlacement {
  const svc = services.find((s) => serviceShortName(project, s.metadata.name) === service);
  if (!svc) return { kind: "here" }; // the workspace says it doesn't exist
  const own = resourceGroup(svc.metadata.labels);
  if (own === group) return { kind: "here" };
  if (own !== "production") return { kind: "elsewhere", service, env: own };
  if (envs.some((e) => e.spec.service === svc.metadata.name && envGroupName(e) === group)) return { kind: "here" };
  const clone = counterpartIn(project, service, group, services);
  return clone && clone !== service ? { kind: "elsewhere", service: clone, env: group } : { kind: "absent" };
}
