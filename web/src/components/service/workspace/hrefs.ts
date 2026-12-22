import { counterpartIn, placeService, shortNameFromURL } from "@/lib/env-target";
import { isProductionResource, resourceGroup } from "@/lib/env-group";
import { serviceShortName } from "@/lib/utils";
import type { KusoEnvironmentSummary, KusoService } from "@/types/projects";

// Links to the full-page service and addon views. Service and addon
// names are short names ("web", "db"); env is the env-group short name
// and is left out for production so links stay canonical.

export function servicePageHref(
  project: string,
  service: string,
  opts: { env?: string; tab?: string; highlight?: string; kind?: string; build?: string } = {},
): string {
  const q = new URLSearchParams();
  if (opts.env && opts.env !== "production") q.set("env", opts.env);
  if (opts.tab) q.set("tab", opts.tab);
  if (opts.kind) q.set("kind", opts.kind);
  if (opts.highlight) q.set("highlight", opts.highlight);
  if (opts.build) q.set("build", opts.build);
  const qs = q.toString();
  return `/projects/${encodeURIComponent(project)}/services/${encodeURIComponent(service)}${qs ? `?${qs}` : ""}`;
}

export function addonPageHref(project: string, addon: string, opts: { env?: string; tab?: string } = {}): string {
  const short = addon.startsWith(`${project}-`) ? addon.slice(project.length + 1) : addon;
  const q = new URLSearchParams();
  if (opts.env && opts.env !== "production") q.set("env", opts.env);
  if (opts.tab) q.set("tab", opts.tab);
  const qs = q.toString();
  return `/projects/${encodeURIComponent(project)}/addons/${encodeURIComponent(short)}${qs ? `?${qs}` : ""}`;
}

// addonPageEnv is the environment an addon page shows when its URL names
// none: the addon's own label says where it belongs (db-staging is
// staging's).
export function addonPageEnv(
  project: string,
  addon: string,
  addons: readonly { metadata: { name: string; labels?: Record<string, string> } }[] | undefined,
): string {
  const short = shortNameFromURL(project, addon, addons) ?? addon;
  return resourceGroup(addons?.find((a) => a.metadata.name === `${project}-${short}`)?.metadata.labels);
}

export function projectCanvasHref(project: string, env?: string): string {
  const base = `/projects/${encodeURIComponent(project)}`;
  return env && env !== "production" ? `${base}?env=${encodeURIComponent(env)}` : base;
}

// resourceFromPath reads /projects/<p>/services/<s> and
// /projects/<p>/addons/<a>. Positional on purpose: useRouteParams skips
// segments that look like static route names, which would lose a service
// called "logs" or "settings".
export function resourceFromPath(
  pathname: string | null,
): { project: string; kind: "service" | "addon"; name: string } | null {
  if (!pathname) return null;
  const seg = pathname.replace(/^\/+|\/+$/g, "").split("/");
  if (seg.length !== 4 || seg[0] !== "projects") return null;
  if (seg[2] !== "services" && seg[2] !== "addons") return null;
  const project = safeDecode(seg[1]);
  const name = safeDecode(seg[3]);
  if (!project || !name || project === "_" || name === "_") return null;
  return { project, kind: seg[2] === "services" ? "service" : "addon", name };
}

function safeDecode(s: string): string {
  try {
    return decodeURIComponent(s);
  } catch {
    return s;
  }
}

// envSwitchHref is where the env switcher goes from the current page: the
// same view of the resource that stands for it in that env, or the env's
// canvas when it has none.
export function envSwitchHref(at: {
  project: string;
  pathname: string;
  search: string;
  env: string;
  services?: readonly KusoService[];
  environments?: readonly KusoEnvironmentSummary[];
  addons?: readonly { metadata: { name: string; labels?: Record<string, string> } }[];
}): string {
  const { project, env } = at;
  const q = new URLSearchParams(at.search);
  if (env === "production") q.delete("env");
  else q.set("env", env);
  const withQuery = (path: string) => {
    const qs = q.toString();
    return qs ? `${path}?${qs}` : path;
  };
  const target = (kind: "service" | "addon", raw: string): string | null => {
    const items = kind === "service" ? at.services : at.addons;
    if (!items) return null;
    const name = shortNameFromURL(project, raw, items) ?? raw;
    if (kind === "addon") return counterpartIn(project, name, env, items) ?? (isSharedIn(project, name, items) ? name : null);
    const place = placeService(project, name, env, at.services ?? [], at.environments ?? []);
    if (place.kind === "here") return name;
    return counterpartIn(project, name, env, items);
  };
  const page = resourceFromPath(at.pathname);
  if (page) {
    q.delete("kind");
    q.delete("highlight");
    q.delete("build");
    const name = target(page.kind, page.name);
    if (!name) return projectCanvasHref(project, env);
    return withQuery(`/projects/${encodeURIComponent(project)}/${page.kind}s/${encodeURIComponent(name)}`);
  }
  for (const kind of ["service", "addon"] as const) {
    const raw = q.get(kind);
    if (!raw) continue;
    q.delete("kind");
    q.delete("highlight");
    q.delete("build");
    const name = target(kind, raw);
    if (name) q.set(kind, name);
    else for (const k of [kind, "tab"]) q.delete(k);
  }
  return withQuery(at.pathname);
}

// An addon without a copy in the env is the project's own, used there too.
function isSharedIn(project: string, name: string, items: readonly { metadata: { name: string; labels?: Record<string, string> } }[]): boolean {
  const self = items.find((i) => serviceShortName(project, i.metadata.name) === name);
  return !!self && isProductionResource(self.metadata.labels);
}
