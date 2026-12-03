import { describe, expect, it, vi } from "vitest";
import { renderToStaticMarkup } from "react-dom/server";

// An editor on production: may deploy, may not change config or addons.
vi.mock("@/features/auth", () => ({ useCanOnProject: (_p: string, perm: string) => perm === "services:deploy" }));
vi.mock("@/features/needs", async (orig) => ({
  ...(await orig<typeof import("@/features/needs")>()),
  useRunFix: () => ({ isPending: false, mutateAsync: vi.fn() }),
}));

const { FixButton } = await import("./FixButton");

describe("FixButton", () => {
  it("isn't offered to someone the server would refuse", () => {
    const target = { project: "shop", target: "pg" };
    expect(renderToStaticMarkup(<FixButton playbook="rerun-backup" target={target} label="Back up now" safe />)).toBe("");
    expect(renderToStaticMarkup(<FixButton playbook="restart" target={{ project: "shop", target: "web" }} label="Restart" safe />)).toContain("Restart");
  });
});
