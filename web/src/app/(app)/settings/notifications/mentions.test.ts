import { describe, expect, it } from "vitest";
import { cleanMentionRules } from "./mentions";

const catalogue = [
  { type: "build.succeeded", defaultMention: "" },
  { type: "backup.failed", defaultMention: "@here" },
];

describe("cleanMentionRules", () => {
  it("drops a none rule that matches the event default", () => {
    expect(cleanMentionRules({ "build.succeeded": "none" }, catalogue)).toEqual({});
  });

  it("keeps a none rule that overrides a * rule", () => {
    const m = { "*": "@here", "build.succeeded": "none" };
    expect(cleanMentionRules(m, catalogue)).toEqual(m);
  });
});
