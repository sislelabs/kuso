import { describe, expect, it, vi } from "vitest";
import { renderToStaticMarkup } from "react-dom/server";
import type { TrashItem } from "@/features/trash";

const item = (over: Partial<TrashItem>): TrashItem => ({
  id: over.name ?? "x",
  kind: "envgroup",
  project: "shop",
  name: "staging",
  purgeData: false,
  deletedBy: "u1",
  deletedAt: "2026-12-06T10:00:00Z",
  purgeAt: "2026-12-13T10:00:00Z",
  restore: "",
  ...over,
});

const items = [item({ name: "staging" }), item({ name: "qa", purgeData: true })];
const role = vi.hoisted(() => {
  const r: { current: "admin" | "editor" | "viewer" } = { current: "editor" };
  return r;
});

vi.mock("@/features/auth", () => ({
  useSession: () => ({ data: { session: { adminAll: false, projectRoles: { shop: role.current } } } }),
}));
vi.mock("@/features/trash", async (orig) => ({
  ...(await orig<typeof import("@/features/trash")>()),
  useTrash: () => ({ data: items, isPending: false, isError: false }),
  useRestoreTrash: () => ({ isPending: false, mutate: vi.fn() }),
  usePurgeTrash: () => ({ isPending: false, mutate: vi.fn() }),
}));

const { TrashCard } = await import("./TrashCard");

const count = (html: string, s: string) => html.split(s).length - 1;

describe("TrashCard", () => {
  it("offers an editor what the server lets them restore, and not the rest", () => {
    role.current = "editor";
    const html = renderToStaticMarkup(<TrashCard project="shop" />);
    expect(count(html, ">Restore<")).toBe(1);
    expect(html).toContain("Delete staging for good");
    expect(html).not.toContain("Delete qa for good");
  });

  it("offers a viewer nothing and an admin everything", () => {
    role.current = "viewer";
    expect(renderToStaticMarkup(<TrashCard project="shop" />)).not.toContain("Restore");
    role.current = "admin";
    expect(count(renderToStaticMarkup(<TrashCard project="shop" />), ">Restore<")).toBe(2);
  });
});
