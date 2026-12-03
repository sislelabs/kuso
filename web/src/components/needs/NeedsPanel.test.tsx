import { describe, expect, it } from "vitest";
import { renderToStaticMarkup } from "react-dom/server";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { NeedItem, NeedsView } from "@/features/needs";
import { NeedsPanel } from "./NeedsPanel";

const item = (i: number, extra: Partial<NeedItem> = {}): NeedItem => ({
  id: `n${i}`,
  kind: "crashloop",
  severity: "high",
  project: "shop",
  service: `svc${i}`,
  title: `Item ${i}`,
  fixes: [],
  ...extra,
});

function render(view?: NeedsView): string {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false, retryOnMount: false } } });
  if (view) qc.setQueryData(["needs", "", false], view);
  return renderToStaticMarkup(
    <QueryClientProvider client={qc}>
      <NeedsPanel />
    </QueryClientProvider>,
  );
}

describe("NeedsPanel", () => {
  it("holds its place with a busy placeholder while loading", () => {
    const html = render();
    expect(html).toContain('aria-busy="true"');
    expect(html).toContain("Needs you");
  });

  it("marks the Show more toggle collapsed and points it at the list", () => {
    const items = [1, 2, 3, 4, 5].map((i) => item(i));
    const html = render({ items, hidden: 0, total: 5 });
    const id = /<ul id="([^"]+)"/.exec(html)?.[1];
    expect(id).toBeTruthy();
    expect(html).toContain(`aria-expanded="false" aria-controls="${id}"`);
    // Two rows on phones, three on wider screens.
    expect(html).toContain("Show 3 more");
    expect(html).toContain("Show 2 more");
  });

  it("offers Show more only on phones when exactly three items fit on desktop", () => {
    const html = render({ items: [1, 2, 3].map((i) => item(i)), hidden: 0, total: 3 });
    expect(html).toContain("Show 1 more");
    expect(html).not.toContain("Show 0 more");
  });
});

describe("NeedsPanel fixes", () => {
  it("renders an advice-only fix as text, not a chip, and its backticks as code", () => {
    const html = render({
      items: [
        item(1, {
          title: "`ERROR` matched 12 lines",
          fixes: [{ label: "Rotate the secret", note: "Set a new `JWT_SECRET`." }],
        }),
      ],
      hidden: 0,
      total: 1,
    });
    expect(html).toContain("<code");
    expect(html).not.toContain("`ERROR`");
    expect(html).toMatch(/<p[^>]*><span[^>]*>Rotate the secret\.<\/span> Set a new <code[^>]*>JWT_SECRET<\/code>\.<\/p>/);
  });
});
