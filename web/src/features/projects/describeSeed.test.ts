import { afterEach, describe, expect, it, vi } from "vitest";
import type { KusoEnvironment, KusoService } from "@/types/projects";

const env = { metadata: { name: "shop-api-production" }, spec: { service: "shop-api" } } as unknown as KusoEnvironment;
const svc = { metadata: { name: "shop-api" }, spec: { project: "shop" } } as unknown as KusoService;
const describeReply = { project: { metadata: { name: "shop" } }, services: [svc], environments: [env] };

// The service page reads the project describe first; the env list and the
// service CR it then asks for are already in that reply.
describe("queries seeded from the project describe", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
    vi.useRealTimers();
  });

  async function setup() {
    vi.stubGlobal("window", { addEventListener: () => {}, removeEventListener: () => {} });
    vi.resetModules();
    const rq = await import("@tanstack/react-query");
    const seed = await import("./describeSeed");
    const { projectQueryKey, envsQueryKey } = await import("./hooks");
    vi.useFakeTimers();
    const qc = new rq.QueryClient({ defaultOptions: { queries: { staleTime: 30_000 } } });
    return { rq, seed, qc, projectQueryKey, envsQueryKey };
  }

  it("serves the env list and the service without fetching them again", async () => {
    const { rq, seed, qc, projectQueryKey, envsQueryKey } = await setup();
    qc.setQueryData(projectQueryKey("shop"), describeReply);
    const envsFn = vi.fn(async () => [env]);
    const svcFn = vi.fn(async () => svc);
    const a = new rq.QueryObserver(qc, { queryKey: envsQueryKey("shop"), queryFn: envsFn, staleTime: 5_000, ...seed.envsSeed(qc, "shop") });
    const b = new rq.QueryObserver(qc, { queryKey: ["projects", "shop", "services", "api"], queryFn: svcFn, ...seed.serviceSeed(qc, "shop", "api") });
    const unsubA = a.subscribe(() => {});
    const unsubB = b.subscribe(() => {});
    await vi.advanceTimersByTimeAsync(10);
    expect(envsFn).not.toHaveBeenCalled();
    expect(svcFn).not.toHaveBeenCalled();
    expect(a.getCurrentResult().data).toEqual([env]);
    expect(b.getCurrentResult().data).toEqual(svc);
    unsubA();
    unsubB();
  });

  it("joins a describe that is still on its way", async () => {
    const { rq, seed, qc, projectQueryKey, envsQueryKey } = await setup();
    let answer: (d: typeof describeReply) => void = () => {};
    const describeFn = vi.fn(() => new Promise<typeof describeReply>((r) => (answer = r)));
    const d = new rq.QueryObserver(qc, { queryKey: projectQueryKey("shop"), queryFn: describeFn });
    const unsubD = d.subscribe(() => {});
    await vi.advanceTimersByTimeAsync(1);
    const envsOwn = vi.fn(async () => [env]);
    const svcOwn = vi.fn(async () => svc);
    const a = new rq.QueryObserver(qc, { queryKey: envsQueryKey("shop"), queryFn: () => seed.envsFromDescribe(qc, "shop", envsOwn), ...seed.envsSeed(qc, "shop") });
    const b = new rq.QueryObserver(qc, { queryKey: ["projects", "shop", "services", "api"], queryFn: () => seed.serviceFromDescribe(qc, "shop", "api", svcOwn), ...seed.serviceSeed(qc, "shop", "api") });
    const unsubA = a.subscribe(() => {});
    const unsubB = b.subscribe(() => {});
    await vi.advanceTimersByTimeAsync(1);
    answer(describeReply);
    await vi.advanceTimersByTimeAsync(10);
    expect(describeFn).toHaveBeenCalledTimes(1);
    expect(envsOwn).not.toHaveBeenCalled();
    expect(svcOwn).not.toHaveBeenCalled();
    expect(a.getCurrentResult().data).toEqual([env]);
    expect(b.getCurrentResult().data).toEqual(svc);
    unsubA();
    unsubB();
    unsubD();
  });

  it("fetches when the describe is old or missing the service", async () => {
    const { rq, seed, qc, projectQueryKey, envsQueryKey } = await setup();
    qc.setQueryData(projectQueryKey("shop"), describeReply, { updatedAt: Date.now() - 60_000 });
    const envsFn = vi.fn(async () => [env]);
    const svcFn = vi.fn(async () => svc);
    const a = new rq.QueryObserver(qc, { queryKey: envsQueryKey("shop"), queryFn: envsFn, staleTime: 5_000, ...seed.envsSeed(qc, "shop") });
    const b = new rq.QueryObserver(qc, { queryKey: ["projects", "shop", "services", "web"], queryFn: svcFn, ...seed.serviceSeed(qc, "shop", "web") });
    const unsubA = a.subscribe(() => {});
    const unsubB = b.subscribe(() => {});
    await vi.advanceTimersByTimeAsync(10);
    expect(envsFn).toHaveBeenCalledTimes(1);
    expect(svcFn).toHaveBeenCalledTimes(1);
    unsubA();
    unsubB();
  });
});
