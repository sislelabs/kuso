import { readdirSync, readFileSync } from "node:fs";
import path from "node:path";
import ts from "typescript";
import { describe, expect, it } from "vitest";

// Static guards for accessibility rules that have regressed before. Each
// one covers the class of mistake, not one screen.
const src = path.resolve(__dirname, "..");
const files = readdirSync(src, { recursive: true, encoding: "utf8" })
  .filter((p) => /\.tsx?$/.test(p) && !/\.test\.tsx?$/.test(p))
  .map((p) => {
    const text = readFileSync(path.join(src, p), "utf8");
    return { p, text, sf: ts.createSourceFile(p, text, ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX) };
  });

type File = (typeof files)[number];
const at = (f: File, n: ts.Node) => `${f.p}:${f.sf.getLineAndCharacterOfPosition(n.getStart()).line + 1}`;

function walk(n: ts.Node, visit: (n: ts.Node) => void) {
  visit(n);
  n.forEachChild((c) => walk(c, visit));
}

function attr(n: ts.JsxOpeningLikeElement, name: string): string {
  const a = n.attributes.properties.find((x): x is ts.JsxAttribute => ts.isJsxAttribute(x) && x.name.getText() === name);
  return a ? (a.initializer?.getText() ?? "true") : "";
}

describe("form fields", () => {
  // globals.css gives every input, textarea and select the 3:1
  // --border-control edge; a resting border colour utility would win.
  it("take their edge colour from --border-control", () => {
    const out: string[] = [];
    for (const f of files) {
      walk(f.sf, (n) => {
        if (!ts.isJsxOpeningElement(n) && !ts.isJsxSelfClosingElement(n)) return;
        if (!["input", "textarea", "select", "Input", "Select", "InputPrimitive"].includes(n.tagName.getText())) return;
        if (/(?<![\w:\-[\]])border-(border|line|\[var\(--border-)/.test(attr(n, "className"))) out.push(at(f, n));
      });
    }
    expect(out).toEqual([]);
  });

  // A validation message belongs next to its field (useFieldErrors), not in
  // a toast: `if (bad) { toast.error(…); return; }`.
  it("don't report validation in a toast", () => {
    // Not about a field: permissions, clipboard, staged work, a menu action,
    // a canvas drag, a picked file.
    const allowed = /permission|editor access|admin-only|[Cc]lipboard|Couldn't copy|Deploy or discard|already exists in project secrets|planResult\.reason|\(problem\)/;
    const out: string[] = [];
    for (const f of files) {
      walk(f.sf, (n) => {
        if (!ts.isIfStatement(n) || !ts.isBlock(n.thenStatement)) return;
        const [first, second] = n.thenStatement.statements;
        if (!first || !second || !ts.isReturnStatement(second) || second.expression) return;
        if (first.getText().startsWith("toast.error(") && !allowed.test(first.getText())) out.push(`${at(f, first)} ${first.getText()}`);
      });
    }
    expect(out).toEqual([]);
  });
});

describe("fixed bars", () => {
  // Anything pinned to the bottom of the viewport hides focus under it
  // (WCAG 2.4.11) unless the scroller reserves and scroll-pads its height.
  it("reserve their space in the scroller behind them", () => {
    const out = files.flatMap((f) => {
      const pinned = /(?<![\w-])fixed (?:[\w[\]().:-]+ )*?bottom-(?!0 )/.test(f.text) || /fixed inset-x-0 bottom-0/.test(f.text);
      if (!pinned || f.p.startsWith("components/ui/")) return [];
      return /useReserveBarSpace|--mobile-nav-h/.test(f.text) ? [] : [f.p];
    });
    expect(out).toEqual([]);
  });

  it("are scroll-padded wherever the content is padded", () => {
    const out = files.filter((f) => /pb-\[[^\]]*--staged-bar-space/.test(f.text)).map((f) => f.p);
    expect(out).toEqual([]);
  });
});

describe("single-key shortcuts", () => {
  // WCAG 2.1.4: every window-level handler of a bare character honours the
  // off switch in the shortcuts dialog.
  it("check singleKeyShortcutsOn()", () => {
    const out = files.flatMap((f) => {
      if (!/(window|document)\.addEventListener\("keydown"/.test(f.text)) return [];
      const bare = /\bkey\b\s*===\s*"[a-z?/]"/i.test(f.text);
      const onlyWithModifier = /key === "k"[^;]*&& \(e\.metaKey \|\| e\.ctrlKey\)/.test(f.text);
      return bare && !onlyWithModifier && !f.text.includes("singleKeyShortcutsOn()") ? [f.p] : [];
    });
    expect(out).toEqual([]);
  });
});

describe("overlay-link cards", () => {
  // A link stretched over a whole card (absolute inset-0) must not swallow
  // the card's own controls. A control can only rise above it by z-index if
  // no ancestor inside the card traps it in a stacking context; otherwise
  // that ancestor has to sit above the link with pointer-events-none and
  // the control opt back in with pointer-events-auto.
  it("leave their other controls clickable", () => {
    const interactive = new Set(["a", "button", "Link", "Button", "input", "select"]);
    const out: string[] = [];
    for (const f of files) {
      const hasOverlay = (n: ts.Node) => {
        let found = false;
        walk(n, (m) => {
          if (
            (ts.isJsxSelfClosingElement(m) || ts.isJsxOpeningElement(m)) &&
            interactive.has(m.tagName.getText()) &&
            /absolute inset-0/.test(attr(m, "className"))
          )
            found = true;
        });
        return found;
      };
      if (!hasOverlay(f.sf)) continue;
      walk(f.sf, (n) => {
        if (!ts.isJsxOpeningElement(n) && !ts.isJsxSelfClosingElement(n)) return;
        if (!interactive.has(n.tagName.getText())) return;
        const cls = attr(n, "className");
        if (/absolute inset-0/.test(cls)) return;
        for (let p: ts.Node = n.parent; p; p = p.parent) {
          if (!ts.isJsxElement(p) || p.openingElement === n) continue;
          const pc = attr(p.openingElement, "className");
          if (/(?<![\w:-])(isolate|opacity-\d|transform|translate-)/.test(pc)) {
            if (!/pointer-events-none/.test(pc) || !/pointer-events-auto/.test(cls)) out.push(at(f, n));
            break;
          }
        }
      });
    }
    expect(out).toEqual([]);
  });
});
