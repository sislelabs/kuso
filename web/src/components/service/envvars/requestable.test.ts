import { describe, expect, it } from "vitest";
import { unrequestableValue } from "./requestable";

describe("unrequestableValue", () => {
  it("refuses a literal value", () => {
    expect(unrequestableValue("on")).toMatch(/can't be sent as a change request/);
    expect(unrequestableValue("postgres://${{ db.HOST }}/app")).not.toBeNull();
  });

  it("lets a whole reference through", () => {
    expect(unrequestableValue("${{ db.DATABASE_URL }}")).toBeNull();
    expect(unrequestableValue("${{api.URL}}")).toBeNull();
  });
});
