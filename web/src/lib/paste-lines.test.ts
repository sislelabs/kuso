import { describe, expect, it } from "vitest";
import { pasteLines } from "./paste-lines";

describe("pasteLines", () => {
  it("keeps the line breaks of a pasted key and leaves the caret after it", () => {
    expect(pasteLines("ab", 1, 2, "-----BEGIN-----\r\nMII\r\n-----END-----\r\n")).toEqual({
      value: "a-----BEGIN-----\nMII\n-----END-----\n",
      caret: 35,
    });
  });
  it("leaves one line, with or without its line end, to the browser", () => {
    expect(pasteLines("", 0, 0, "token")).toBeNull();
    expect(pasteLines("", 0, 0, "token\n")).toBeNull();
  });
});
