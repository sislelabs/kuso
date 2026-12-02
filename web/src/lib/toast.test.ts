import { describe, expect, it, vi } from "vitest";

const sonner = vi.hoisted(() => {
  let next = 0;
  return {
    dismissed: [] as (string | number)[],
    toast: {
      success: vi.fn(() => ++next),
      error: vi.fn(() => ++next),
      dismiss: vi.fn((id: string | number) => {
        sonner.dismissed.push(id);
      }),
    },
  };
});
vi.mock("sonner", () => ({ toast: sonner.toast }));

import { toast } from "./toast";

// r5 ux L15: an error toast lasts 30s; the success that follows (the save
// that fixed it) takes it away instead of sitting under it.
describe("toast", () => {
  it("dismisses open errors on a success", () => {
    const id = toast.error("Couldn't save");
    toast.success("Saved");
    expect(sonner.dismissed).toEqual([id]);
    toast.success("Saved again");
    expect(sonner.dismissed).toEqual([id]);
  });
});
