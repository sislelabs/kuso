import { afterEach, describe, expect, it } from "vitest";
import { MutationObserver, onlineManager } from "@tanstack/react-query";
import { ApiError } from "./api-client";
import { __resetStagedForTests, getStagedState, hasUnpersistedStaged, stageEnv } from "@/features/staged/store";
import { createQueryClient, warningText } from "./query-client";

describe("createQueryClient mutations while offline", () => {
  afterEach(() => onlineManager.setOnline(true));

  it("runs the request at once instead of holding it for reconnect", async () => {
    onlineManager.setOnline(false);
    const qc = createQueryClient();
    let calls = 0;
    const observer = new MutationObserver(qc, {
      mutationFn: async () => {
        calls++;
        throw new TypeError("Failed to fetch");
      },
      onError: () => {},
    });

    const outcome = await Promise.race([
      observer.mutate().then(
        () => "resolved",
        (e: unknown) => (e instanceof TypeError ? "failed" : "other"),
      ),
      new Promise<string>((r) => setTimeout(() => r("paused"), 200)),
    ]);

    expect(outcome).toBe("failed");
    expect(calls).toBe(1);

    onlineManager.setOnline(true);
    await new Promise((r) => setTimeout(r, 50));
    expect(calls).toBe(1);
  });
});

describe("warningText", () => {
  const mount =
    "not mounted anywhere: web already gets DATABASE_URL from db, so mounting it would repoint running services. To use it in one: kuso project addon subscribe p <service> db2 (it then replaces those variables)";

  it("drops the CLI's mount advice after adding a database, and keeps the rest", () => {
    const w = { method: "POST", path: "/api/projects/p/addons" };
    expect(warningText({ ...w, message: mount })).toBe("");
    expect(warningText({ ...w, message: `${mount}; no backups are configured` })).toBe("no backups are configured");
  });
  it("leaves other warnings alone", () => {
    expect(warningText({ method: "PATCH", path: "/api/projects/p/services/web", message: mount })).toBe(mount);
  });
});

describe("an expired session", () => {
  it("leaves staged edits for the user to come back to, without asking on the way out", async () => {
    __resetStagedForTests();
    stageEnv("p", "api", { set: [{ name: "TOKEN", value: "t", before: null, sensitive: true }], unset: [] });
    expect(hasUnpersistedStaged("p")).toBe(true);
    const observer = new MutationObserver(createQueryClient(), {
      mutationFn: async () => {
        throw new ApiError(401, { error: "unauthorized" }, "401");
      },
    });
    await observer.mutate().catch(() => {});
    expect(getStagedState().p?.api).toBeDefined();
    expect(hasUnpersistedStaged("p")).toBe(false);
    __resetStagedForTests();
  });
});
