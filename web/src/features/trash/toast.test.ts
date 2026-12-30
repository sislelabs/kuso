import { QueryClient } from "@tanstack/react-query";
import { beforeEach, describe, expect, it, vi } from "vitest";

const sonner = vi.hoisted(() => ({ success: vi.fn(), error: vi.fn(), warning: vi.fn() }));
vi.mock("sonner", () => ({ toast: Object.assign(vi.fn(), sonner) }));
const apiMock = vi.hoisted(() => vi.fn());
vi.mock("@/lib/api-client", () => ({ api: apiMock, ApiError: class extends Error {} }));

import { toastDeleted } from "./toast";

describe("toastDeleted", () => {
  beforeEach(() => {
    sonner.success.mockReset();
    apiMock.mockReset();
  });

  it("offers Restore for a delete that went to the recycle bin, and restores it", async () => {
    const purgeAt = new Date(Date.now() + 47.5 * 3_600_000).toISOString();
    toastDeleted({ what: "web", binned: { id: "t1", project: "shop", purgeAt }, qc: new QueryClient() });
    const [title, opts] = sonner.success.mock.calls[0];
    expect(title).toBe("web moved to the recycle bin");
    expect(opts.description).toContain("47 h left");
    expect(opts.action.label).toBe("Restore");
    apiMock.mockResolvedValue(undefined);
    opts.action.onClick();
    await vi.waitFor(() => expect(sonner.success).toHaveBeenCalledWith("web restored"));
    expect(apiMock).toHaveBeenCalledWith("/api/projects/shop/trash/t1/restore", { method: "POST" });
  });

  it("says deleted, with no Restore, when the delete was for good", () => {
    toastDeleted({ what: "web", binned: null, qc: new QueryClient() });
    expect(sonner.success).toHaveBeenCalledWith("web deleted");
  });

  it("warns who still uses a deleted service's address", () => {
    toastDeleted({ what: "api", binned: null, qc: new QueryClient(), usedBy: "service web (API_URL)" });
    const [title, opts] = sonner.warning.mock.calls[0];
    expect(title).toBe("api deleted");
    expect(opts.description).toBe("Still using its address: service web (API_URL). Those values are not changed.");
  });
});
