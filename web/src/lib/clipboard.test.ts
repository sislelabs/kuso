import { readdirSync, readFileSync } from "node:fs";
import path from "node:path";
import { afterEach, describe, expect, it, vi } from "vitest";
import { copyTextOrThrow } from "./clipboard";

function sources(dir: string): string[] {
  return readdirSync(dir, { withFileTypes: true }).flatMap((e) => {
    const p = path.join(dir, e.name);
    if (e.isDirectory()) return sources(p);
    return /\.tsx?$/.test(e.name) && !/\.test\.tsx?$/.test(e.name) ? [p] : [];
  });
}

describe("clipboard", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("copyTextOrThrow rejects when neither clipboard path works", async () => {
    // http:// on a LAN address: no navigator.clipboard, not a secure context.
    vi.stubGlobal("navigator", {});
    vi.stubGlobal("window", { isSecureContext: false });
    vi.stubGlobal("document", {
      createElement: () => ({ setAttribute() {}, select() {}, style: {} }),
      body: { appendChild() {}, removeChild() {} },
      execCommand: () => false,
    });
    await expect(copyTextOrThrow("x")).rejects.toThrow("Clipboard unavailable");
  });

  it("is the only module that calls navigator.clipboard", () => {
    const src = path.resolve(__dirname, "..");
    const direct = sources(src)
      .filter((f) => !f.endsWith(path.join("lib", "clipboard.ts")))
      .filter((f) => readFileSync(f, "utf8").includes("navigator.clipboard"))
      .map((f) => path.relative(src, f));
    expect(direct).toEqual([]);
  });
});
