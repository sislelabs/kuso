import { describe, expect, it } from "vitest";
import { renderToStaticMarkup } from "react-dom/server";
import { TakeoverNote } from "./TakeoverNote";

describe("TakeoverNote", () => {
  const text = (items: Parameters<typeof TakeoverNote>[0]["items"]) =>
    renderToStaticMarkup(<TakeoverNote service="api" addon="new" items={items} />).replace(/<[^>]+>/g, "");

  it("doesn't say the service stops using a database it still reads from", () => {
    const html = text([{ from: "db", keys: ["DATABASE_URL"], partial: true }]);
    expect(html).toContain("db keeps its data. api still reads its other variables from db.");
    expect(html).not.toContain("stops using");
  });
  it("says it when every variable moves", () => {
    expect(text([{ from: "db", keys: ["DATABASE_URL"], partial: false }])).toContain("db keeps its data. api stops using db.");
  });
});
