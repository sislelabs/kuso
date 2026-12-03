import { describe, expect, it } from "vitest";
import { webHint } from "./cliHint";

describe("webHint", () => {
  it("names the web action instead of the CLI command", () => {
    const w =
      "staging: 2 secret(s) shared with production, same value (A, B); give staging its own with `kuso secret set shop api KEY VALUE --env staging`";
    expect(webHint(w, "staging")).toBe(
      'staging: 2 secret(s) shared with production, same value (A, B); give staging its own with "Set in staging" on the service\'s Variables tab',
    );
  });

  it("leaves a warning without a command alone", () => {
    expect(webHint("api: ${{ db.URL }} points nowhere in staging", "staging")).toBe("api: ${{ db.URL }} points nowhere in staging");
  });
});
