import { describe, expect, it } from "vitest";
import { collectionNote, requestQuery, type RequestCollection } from "./api";

const none = { since: "24h", env: "", status: "", method: "", path: "", minMs: 0 };
const on: RequestCollection = { enabled: true, slowMs: 1000, sampleEvery: 10, maxPerMin: 600 };

describe("requestQuery", () => {
  it("sends only the filters that are set", () => {
    expect(requestQuery(none)).toBe("since=24h&limit=100");
    expect(requestQuery({ ...none, env: "staging", status: "5xx", method: "POST", path: " /a b ", minMs: 500 }, 9)).toBe(
      "since=24h&limit=100&env=staging&status=5xx&method=POST&path=%2Fa+b&minMs=500&beforeId=9",
    );
  });
});

describe("collectionNote", () => {
  it("says why the list is empty or partial", () => {
    expect(collectionNote(undefined)).toBeNull();
    expect(collectionNote(on)).toBeNull();
    expect(collectionNote({ ...on, errorsOnly: true })).toContain("only errors");
    expect(collectionNote({ ...on, enabled: false, reason: "access-log-off" })).toContain("access log is off");
    expect(collectionNote({ ...on, enabled: false, reason: "disabled" })).toContain("KUSO_REQUEST_LOG");
    expect(collectionNote({ ...on, enabled: false })).toContain("Couldn't tell");
  });
});
