import type { KusoAddon, KusoEnvironment, KusoService } from "@/types/projects";
import { ENV_GROUP_LABEL, resourceGroup } from "@/lib/env-group";
import { serviceShortName } from "@/lib/utils";

const SOURCE_SERVICE = "kuso.sislelabs.com/env-group-source-service";
const FIRST_CREATED = "kuso.sislelabs.com/first-created-at";

// envGroupCopies are the services env groups made as copies of service
// (its staging, etc.). The server's DeleteService deletes them with it,
// mirroring kube.IsEnvGroupCopyOf.
export function envGroupCopies(project: string, service: string, services: readonly KusoService[]): KusoService[] {
  const fqn = `${project}-${service}`;
  const self = services.find((s) => s.metadata.name === fqn)?.metadata;
  // An older copy was made from another service that had the name.
  const since = Date.parse(self?.annotations?.[FIRST_CREATED] ?? "") || Date.parse(self?.creationTimestamp ?? "");
  return services.filter(
    (s) =>
      s.metadata.name !== fqn &&
      resourceGroup(s.metadata.labels) !== "production" &&
      s.metadata.annotations?.[SOURCE_SERVICE] === fqn &&
      !(Date.parse(s.metadata.creationTimestamp ?? "") < since),
  );
}

export interface CopyPlan {
  env: string;
  // Short name of the copy.
  service: string;
  // The environment's own addons that go with the copy, or stay because
  // other services still run there.
  databases: string[];
  keptDatabases: string[];
}

// copyPlans says what deleting service takes from each environment group.
// The server deletes a group's own addons once no environment of another
// service is left in it (deleteEnvironmentForce in server-go).
export function copyPlans(
  project: string,
  service: string,
  services: readonly KusoService[],
  envs: readonly KusoEnvironment[],
  addons: readonly KusoAddon[],
): CopyPlan[] {
  const copies = envGroupCopies(project, service, services);
  const going = new Set([`${project}-${service}`, ...copies.map((c) => c.metadata.name)]);
  return copies.map((c) => {
    const env = resourceGroup(c.metadata.labels);
    const own = addons.filter((a) => a.metadata.labels?.[ENV_GROUP_LABEL] === env).map((a) => serviceShortName(project, a.metadata.name));
    const shared = envs.some((e) => e.metadata.labels?.[ENV_GROUP_LABEL] === env && !going.has(e.spec.service));
    return {
      env,
      service: serviceShortName(project, c.metadata.name),
      databases: shared ? [] : own,
      keptDatabases: shared ? own : [],
    };
  });
}

export function listNames(names: readonly string[]): string {
  return names.length < 2 ? (names[0] ?? "") : `${names.slice(0, -1).join(", ")} and ${names[names.length - 1]}`;
}

// addonsUsedBy returns the short names of the addons a service uses: the
// ones mounted through its subscription (unset = every addon) plus any
// referenced from an env var (a secretKeyRef on "<addon-fqn>-conn", or a
// literal ${{ addon.KEY }} the server hasn't resolved yet).
export function addonsUsedBy(project: string, svc: KusoService, allAddons: readonly string[]): Set<string> {
  const used = new Set<string>();
  const subscribed = svc.spec.subscribedAddons;
  for (const a of subscribed ?? allAddons) used.add(a);
  for (const ev of svc.spec.envVars ?? []) {
    const ref = (ev.valueFrom as { secretKeyRef?: { name?: string } } | undefined)?.secretKeyRef?.name;
    if (ref?.endsWith("-conn")) used.add(serviceShortName(project, ref.slice(0, -"-conn".length)));
    const m = ev.value?.match(/^\$\{\{\s*([a-zA-Z0-9_-]+)\.[A-Z_][A-Z0-9_]*\s*\}\}$/);
    if (m) used.add(serviceShortName(project, m[1]));
  }
  return new Set([...used].filter((a) => allAddons.includes(a)));
}

// exclusiveAddons are the project addons this service uses and no other
// service does: candidates for an optional follow-up delete. Another
// environment's own addons aren't: copyPlans says what becomes of them. Crons and
// runs aren't checked (they borrow a service's env), so the UI says so.
export function exclusiveAddons(
  project: string,
  service: string,
  services: readonly KusoService[],
  addons: readonly KusoAddon[],
): KusoAddon[] {
  const names = addons.map((a) => serviceShortName(project, a.metadata.name));
  const self = services.find((s) => serviceShortName(project, s.metadata.name) === service);
  if (!self) return [];
  const mine = addonsUsedBy(project, self, names);
  const copies = envGroupCopies(project, service, services);
  const others = new Set<string>();
  for (const s of services) {
    if (s === self || copies.includes(s)) continue;
    for (const a of addonsUsedBy(project, s, names)) others.add(a);
  }
  return addons.filter((a) => {
    const short = serviceShortName(project, a.metadata.name);
    const group = resourceGroup(a.metadata.labels);
    const elsewhere = group !== "production" && group !== resourceGroup(self.metadata.labels);
    return !elsewhere && mine.has(short) && !others.has(short);
  });
}

export interface EnvSummary {
  name: string;
  label: string;
  kind: "production" | "preview" | "custom";
}

// serviceEnvs lists the environments the server's DeleteService tears
// down: every env CR labelled with this project + service.
export function serviceEnvs(project: string, service: string, envs: readonly KusoEnvironment[]): EnvSummary[] {
  return envs
    .filter((e) => {
      const svc = e.spec.service;
      return svc === service || svc === `${project}-${service}`;
    })
    .map((e) => {
      const group = e.metadata.labels?.["kuso.sislelabs.com/env"];
      const pr = e.spec.pullRequest?.number;
      const label =
        e.spec.kind === "production" ? "production" : e.spec.kind === "preview" && pr ? `PR #${pr}` : group || e.metadata.name;
      return { name: e.metadata.name, label, kind: e.spec.kind };
    })
    .sort((a, b) => (a.kind === "production" ? -1 : b.kind === "production" ? 1 : a.label.localeCompare(b.label)));
}
