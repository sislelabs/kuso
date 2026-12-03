import { afterEach, describe, expect, it, vi } from "vitest";
import { applyConfig, deleteEnvGroup, runSQL } from "./api";

function serve(body: unknown) {
  vi.stubGlobal(
    "fetch",
    vi.fn(async () => new Response(JSON.stringify(body), { status: 200 })),
  );
}

afterEach(() => vi.unstubAllGlobals());

// The server's spec.Plan leaves empty buckets nil, which encode as null.
const nullPlan = {
  servicesToCreate: ["web"],
  servicesToUpdate: null,
  servicesToDelete: null,
  addonsToCreate: null,
  addonsToUpdate: null,
  addonsToDelete: null,
  cronsToCreate: null,
  cronsToUpdate: null,
  cronsToDelete: null,
};

describe("applyConfig", () => {
  it("turns null plan buckets into empty arrays on a dry run", async () => {
    serve(nullPlan);
    const plan = await applyConfig("p", "x", true);
    expect(plan.servicesToCreate).toEqual(["web"]);
    expect(plan.addonsToUpdate).toEqual([]);
    expect(plan.cronsToDelete).toEqual([]);
  });

  it("normalises the plan inside an apply result", async () => {
    serve({ plan: nullPlan, errors: null });
    const res = await applyConfig("p", "x", false);
    expect(res.plan.addonsToUpdate).toEqual([]);
    expect(res.plan.servicesToDelete).toEqual([]);
    expect(res.errors).toBeUndefined();
  });
});

describe("runSQL", () => {
  it("turns null columns/rows (e.g. from SET) into empty arrays", async () => {
    serve({ columns: null, rows: null, truncated: false, elapsed: "1ms" });
    const res = await runSQL("p", "p-db", "SET x = 1");
    expect(res.columns).toEqual([]);
    expect(res.rows).toEqual([]);
  });
});

describe("deleteEnvGroup", () => {
  it("says when the environment went to the recycle bin", async () => {
    serve({ inBin: true, item: { id: "1", kind: "envgroup", name: "staging" } });
    expect(await deleteEnvGroup("p", "staging")).toBe(true);
  });

  it("says when it was deleted for good", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => new Response(null, { status: 204 })));
    expect(await deleteEnvGroup("p", "preview-pr-3")).toBe(false);
  });
});
