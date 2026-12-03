import { describe, expect, it } from "vitest";
import { renderToStaticMarkup } from "react-dom/server";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { QuickFixButtons } from "./QuickFixes";

describe("QuickFixButtons", () => {
  it("names each Set value button after its variable", () => {
    const html = renderToStaticMarkup(
      <QueryClientProvider client={new QueryClient()}>
        <QuickFixButtons project="shop" service="api" fixes={[{ kind: "set-value", varName: "STRIPE_KEY" }]} onSetValue={() => {}} />
      </QueryClientProvider>,
    );
    expect(html).toContain('aria-label="Set value for STRIPE_KEY"');
  });
});
