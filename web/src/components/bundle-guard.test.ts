import { existsSync, readdirSync, readFileSync } from "node:fs";
import path from "node:path";
import ts from "typescript";
import { describe, expect, it } from "vitest";

// The canvas (@xyflow) and the terminal (@xterm) are the two heaviest
// libraries. They must sit behind a dynamic import, or every page that
// statically reaches them ships them on first load. One helper imported
// from a canvas node file once put @xyflow on the project page this way.
const HEAVY = ["@xyflow/react", "@xterm/xterm", "@xterm/addon-fit"];

const src = path.resolve(__dirname, "..");

function staticImports(file: string): string[] {
  const text = readFileSync(file, "utf8");
  const sf = ts.createSourceFile(file, text, ts.ScriptTarget.Latest, false, ts.ScriptKind.TSX);
  const out: string[] = [];
  for (const s of sf.statements) {
    if (ts.isImportDeclaration(s)) {
      if (s.importClause?.isTypeOnly) continue;
      out.push((s.moduleSpecifier as ts.StringLiteral).text);
    } else if (ts.isExportDeclaration(s) && s.moduleSpecifier && !s.isTypeOnly) {
      out.push((s.moduleSpecifier as ts.StringLiteral).text);
    }
  }
  return out;
}

function resolve(from: string, spec: string): string | null {
  let base: string;
  if (spec.startsWith("@/")) base = path.join(src, spec.slice(2));
  else if (spec.startsWith(".")) base = path.resolve(path.dirname(from), spec);
  else return null;
  for (const c of [base, `${base}.ts`, `${base}.tsx`, path.join(base, "index.ts"), path.join(base, "index.tsx")]) {
    if (existsSync(c) && /\.tsx?$/.test(c)) return c;
  }
  return null;
}

// Returns the import chain from entry to a module in `targets`, or null.
function reaches(entry: string, targets: readonly string[] = HEAVY): string[] | null {
  const seen = new Set<string>();
  const stack: { file: string; chain: string[] }[] = [{ file: entry, chain: [entry] }];
  while (stack.length > 0) {
    const { file, chain } = stack.pop()!;
    if (seen.has(file)) continue;
    seen.add(file);
    for (const spec of staticImports(file)) {
      if (targets.some((h) => spec === h || spec.startsWith(`${h}/`))) return [...chain, spec];
      const next = resolve(file, spec);
      if (next) stack.push({ file: next, chain: [...chain, next] });
    }
  }
  return null;
}

// Walks the whole import graph, which a loaded machine does slowly.
describe("first-load bundle", { timeout: 60_000 }, () => {
  it("keeps the canvas and terminal libraries out of every page's static imports", () => {
    const entries = readdirSync(path.join(src, "app"), { recursive: true, encoding: "utf8" })
      .filter((p) => /(^|\/)(page|layout|view)\.tsx$/.test(p))
      .map((p) => path.join(src, "app", p));
    expect(entries.length).toBeGreaterThan(10);
    const leaks = entries
      .map((e) => reaches(e))
      .filter((c): c is string[] => c !== null)
      .map((c) => c.map((f) => (path.isAbsolute(f) ? path.relative(src, f) : f)).join(" -> "));
    expect(leaks).toEqual([]);
  });

  it("loads a service tab and the staged review only when they are opened", () => {
    const page = path.join(src, "app/(app)/projects/[project]/services/[service]/view.tsx");
    const panels = readdirSync(path.join(src, "components/service/overlay")).filter((f) => /^Service\w+Panel\.tsx$/.test(f));
    expect(panels.length).toBeGreaterThan(8);
    expect(reaches(page, ["./StagedReviewDialog", ...panels.map((p) => `../overlay/${p.replace(".tsx", "")}`)])).toBeNull();
  });
});
