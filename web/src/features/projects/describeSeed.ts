import type { QueryClient } from "@tanstack/react-query";
import type { KusoEnvironment, KusoService } from "@/types/projects";
import { getProject } from "./api";

type Describe = Awaited<ReturnType<typeof getProject>>;

// The project describe (GET /api/projects/{p}) already carries every env and
// service CR, and the service page asks for it at the same moment as the env
// list and the service. Those two read the describe instead when it is fresh
// in the cache (initialData, stamped with the describe's own fetch time) or
// on its way (the queryFn joins that request), and fetch their own otherwise.
const describeKey = (project: string) => ["projects", project] as const;

function cached(qc: QueryClient, project: string): Describe | undefined {
  return qc.getQueryData<Describe>(describeKey(project));
}

async function inFlight(qc: QueryClient, project: string): Promise<Describe | undefined> {
  if (qc.getQueryState(describeKey(project))?.fetchStatus !== "fetching") return undefined;
  try {
    // staleTime 0: join the running request rather than take the older copy.
    return await qc.fetchQuery({ queryKey: describeKey(project), queryFn: () => getProject(project), staleTime: 0 });
  } catch {
    return undefined;
  }
}

const findService = (d: Describe | undefined, project: string, service: string) =>
  d?.services.find((s) => s.metadata.name === `${project}-${service}`);

export function envsSeed(qc: QueryClient, project: string) {
  return {
    initialData: (): KusoEnvironment[] | undefined => cached(qc, project)?.environments,
    initialDataUpdatedAt: (): number | undefined => qc.getQueryState(describeKey(project))?.dataUpdatedAt,
  };
}

export async function envsFromDescribe(qc: QueryClient, project: string, own: () => Promise<KusoEnvironment[]>) {
  return (await inFlight(qc, project))?.environments ?? own();
}

export function serviceSeed(qc: QueryClient, project: string, service: string) {
  return {
    initialData: (): KusoService | undefined => findService(cached(qc, project), project, service),
    initialDataUpdatedAt: (): number | undefined => qc.getQueryState(describeKey(project))?.dataUpdatedAt,
  };
}

export async function serviceFromDescribe(qc: QueryClient, project: string, service: string, own: () => Promise<KusoService>) {
  return findService(await inFlight(qc, project), project, service) ?? own();
}
