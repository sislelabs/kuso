import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { describe, expect, it } from "vitest";
import { casesOf } from "@/test/cases";
import { formatCommand, parseCommand } from "./command";

interface Vector {
  in: string;
  want?: string[];
  error?: boolean;
}

const vectors = JSON.parse(
  readFileSync(join(__dirname, "../../../cli/cmd/kusoCli/testdata/command_vectors.json"), "utf8"),
) as Vector[];

describe("parseCommand matches the CLI", () => {
  it("reads what was typed", () => casesOf(vectors.map((v) => [v.in, v] as const), (_in, v) => {
    const got = parseCommand(v.in);
    if (v.error) expect(got.kind).toBe("error");
    else expect(got).toEqual({ kind: "ok", argv: v.want });
  }));
});

describe("formatCommand", () => {
  it("reads back unchanged", () => casesOf([
    [["sh", "-c", "echo starting; exit 3"]],
    [["sh", "-c", "echo it's $HOME"]],
    [["./bin", "", "a b", "x\ny"]],
    [["node", "server.js", "--list=a,b"]],
    [["grep", "\\d+", "`x`"]],
  ], (argv) => {
    expect(parseCommand(formatCommand(argv))).toEqual({ kind: "ok", argv });
  }));
});

function sources(dir: string): string[] {
  return readdirSync(dir, { withFileTypes: true }).flatMap((e) => {
    const p = join(dir, e.name);
    if (e.isDirectory()) return sources(p);
    return /\.tsx?$/.test(e.name) && !e.name.includes(".test.") ? [p] : [];
  });
}

it("no command field splits its text on whitespace or joins an argv with spaces", () => {
  const bad = sources(join(__dirname, "..")).filter((p) => {
    const src = readFileSync(p, "utf8");
    return (
      /(cmd|command)[^\n;]{0,40}\n?\s*\.trim\(\)\s*\.split\(\/\\s\+\//i.test(src) ||
      /(ommand(\s*\?\?\s*\[\])?\)?|argv|rgv)\.join\(" "\)/.test(src)
    );
  });
  expect(bad).toEqual([]);
});
