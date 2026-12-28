import { beforeEach, describe, expect, it, vi } from "vitest";

const apiMock = vi.hoisted(() => vi.fn());
vi.mock("@/lib/api-client", () => ({ api: apiMock }));

import { deleteService, getServiceEnvOverrides, wakeService } from "./api";

describe("getServiceEnvOverrides", () => {
  beforeEach(() => apiMock.mockReset());

  // Without ?env= the server returns the service-wide list, so a
  // staging-only override set via `kuso env set --env staging` never shows.
  it("asks for the selected environment's own overrides", async () => {
    apiMock.mockResolvedValue({ envVars: [] });
    await getServiceEnvOverrides("shop", "api", "staging");
    expect(apiMock).toHaveBeenCalledWith("/api/projects/shop/services/api/env?env=staging&reveal=true");
  });

  // An env group's copy returns its whole list with only the overrides
  // marked envOnly; the rest are the copy's own vars, not overrides.
  it("keeps only the environment's own entries for an env group copy", async () => {
    apiMock.mockResolvedValue({
      envService: "api-staging",
      envVars: [
        { name: "DATABASE_URL", value: "", source: "addon-secret" },
        { name: "GREETING", value: "", source: "managed-secret" },
        { name: "FEATURE_X", value: "on", envOnly: true },
      ],
    });
    const out = await getServiceEnvOverrides("shop", "api-staging", "staging");
    expect(out.envVars.map((v) => v.name)).toEqual(["FEATURE_X"]);
  });
});

describe("wakeService", () => {
  beforeEach(() => apiMock.mockReset());

  it("wakes production without ?env= and another env with it", async () => {
    apiMock.mockResolvedValue(undefined);
    await wakeService("shop", "api");
    await wakeService("shop", "api", "shop-api-pr-7");
    expect(apiMock.mock.calls.map((c) => c[0])).toEqual([
      "/api/projects/shop/services/api/wake",
      "/api/projects/shop/services/api/wake?env=shop-api-pr-7",
    ]);
  });
});

describe("deleteService", () => {
  it("takes the environment copies only when told to", async () => {
    apiMock.mockReset();
    apiMock.mockResolvedValue(undefined);
    await deleteService("shop", "api");
    await deleteService("shop", "api", { withEnvironments: true });
    expect(apiMock.mock.calls.map((c) => c[0])).toEqual([
      "/api/projects/shop/services/api",
      "/api/projects/shop/services/api?withEnvironments=true",
    ]);
  });
});
