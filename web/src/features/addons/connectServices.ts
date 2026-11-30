import { getSubscribedAddons, setSubscribedAddons } from "./api";
import { putSubscriptionRebased } from "./subscriptionDelta";

// connectServices makes each service's subscription match the choice made
// when the addon was created, and returns the services it couldn't change.
// A service with no list of its own mounts every addon, so an unticked one
// is disconnected explicitly.
export async function connectServices(
  project: string,
  addon: string,
  services: readonly string[],
  connect: ReadonlySet<string>,
): Promise<string[]> {
  const failed: string[] = [];
  for (const svc of services) {
    const want = connect.has(svc);
    try {
      const have = (await getSubscribedAddons(project, svc)).subscribed;
      if (have.includes(addon) === want) continue;
      await putSubscriptionRebased(
        async () => (await getSubscribedAddons(project, svc)).subscribed,
        (fresh) => (want ? Array.from(new Set([...fresh, addon])) : fresh.filter((a) => a !== addon)),
        (next, expected) => setSubscribedAddons(project, svc, next, expected),
      );
    } catch {
      failed.push(svc);
    }
  }
  return failed;
}
