import { beforeEach, describe, expect, it, vi } from "vitest";

const apiMock = vi.hoisted(() => vi.fn());
vi.mock("@/lib/api-client", () => ({ api: apiMock }));

import { deleteSandbox, listSandboxes } from "./api";

describe("sandboxes api", () => {
  beforeEach(() => apiMock.mockReset());

  it("lists and tolerates a null list", async () => {
    apiMock.mockResolvedValue(null);
    await expect(listSandboxes("shop")).resolves.toEqual([]);
    expect(apiMock).toHaveBeenCalledWith("/api/projects/shop/sandboxes");
  });

  it("deletes by name", async () => {
    apiMock.mockResolvedValue(undefined);
    await deleteSandbox("shop", "shop-web-sbx-1");
    expect(apiMock).toHaveBeenCalledWith("/api/projects/shop/sandboxes/shop-web-sbx-1", { method: "DELETE" });
  });
});
