import { describe, expect, it } from "vitest";
import { envOnlyDescription, REQUEST_VALUE_NOTE } from "./requestable";

describe("envOnlyDescription", () => {
  it("says a direct write applies now and restarts the environment", () => {
    expect(envOnlyDescription({ env: "staging", ownService: false, requesting: false })).toBe(
      "Wins over the shared value in staging. Other environments keep theirs. It applies now and restarts staging only.",
    );
  });

  it("words request mode as a request, not as a change made now", () => {
    const text = envOnlyDescription({ env: "production", ownService: true, requesting: true });
    expect(text).not.toMatch(/applies now/);
    expect(text).toMatch(/project admin/);
    expect(text).toMatch(/Nothing changes until/);
  });
});

describe("REQUEST_VALUE_NOTE", () => {
  it("lets plain values be requested and names what can't be", () => {
    expect(REQUEST_VALUE_NOTE).toMatch(/plain value/i);
    expect(REQUEST_VALUE_NOTE).not.toMatch(/never store/);
  });
});
