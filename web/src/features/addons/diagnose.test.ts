import { describe, expect, it } from "vitest";
import { lastWords, type AddonLog } from "./diagnose";

const log = (previous: boolean, ...lines: string[]): AddonLog => ({ pod: "db-0", container: "postgres", previous, lines });

describe("lastWords", () => {
  it("shows the run that died while the new one has barely started", () => {
    const got = lastWords([log(true, "a", "b", "FATAL: could not open"), log(false, "starting")], 3);
    expect(got).toMatchObject({ previous: true, lines: ["a", "b", "FATAL: could not open"] });
  });
  it("shows the current run once it has said enough", () => {
    const got = lastWords([log(true, "old"), log(false, "1", "2", "FATAL")], 3);
    expect(got).toMatchObject({ previous: false, lines: ["1", "2", "FATAL"] });
  });
  it("is null with nothing logged", () => {
    expect(lastWords([log(false)], 3)).toBeNull();
    expect(lastWords([], 3)).toBeNull();
  });
});
