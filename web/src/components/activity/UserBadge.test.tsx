import { describe, expect, it, vi } from "vitest";
import { renderToStaticMarkup } from "react-dom/server";

// A viewer can't list users, so the directory resolves nobody.
vi.mock("@/features/users", () => ({ useUserDirectory: () => ({ resolve: () => null, canList: false }) }));

const { UserBadge } = await import("./UserBadge");

describe("UserBadge", () => {
  it("names a teammate from the row when the directory can't", () => {
    const out = renderToStaticMarkup(<UserBadge id="0123456789abcdef0123456789abcdef" name="ana" />);
    expect(out).toContain("ana");
    expect(out).not.toContain("Unknown user");
  });

  it("still says unknown when the row carries no name", () => {
    expect(renderToStaticMarkup(<UserBadge id="0123456789abcdef0123456789abcdef" />)).toContain("Unknown user");
  });
});
