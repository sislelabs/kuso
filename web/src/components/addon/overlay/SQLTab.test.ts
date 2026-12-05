import { describe, expect, it } from "vitest";
import { sqlCellDisplay, sqlErrorText } from "./SQLTab";

// r9h UX-4: database errors reached the user as raw driver strings.
describe("sqlErrorText", () => {
  it("says what went wrong in plain words and keeps the original", () => {
    expect(sqlErrorText("pq: cannot insert multiple commands into a prepared statement (42601)")).toEqual({
      text: "Run one statement at a time.",
      detail: "cannot insert multiple commands into a prepared statement (42601)",
    });
    expect(sqlErrorText("pq: cannot execute CREATE TABLE in a read-only transaction").text).toMatch(/read-only/);
  });
  it("drops the driver prefix from anything else", () => {
    expect(sqlErrorText('pq: relation "nope" does not exist')).toEqual({ text: 'relation "nope" does not exist' });
  });
});

describe("sqlCellDisplay", () => {
  it("never renders an empty string as NULL", () => {
    expect(sqlCellDisplay("", false)).toEqual({ kind: "empty" });
    expect(sqlCellDisplay("", undefined)).toEqual({ kind: "ambiguous" });
  });

  it("renders NULL only when the server says the cell is NULL", () => {
    expect(sqlCellDisplay("", true)).toEqual({ kind: "null" });
  });

  it("truncates long text", () => {
    const d = sqlCellDisplay("x".repeat(250), false);
    expect(d.kind === "text" && d.text.length).toBe(201);
  });
});
