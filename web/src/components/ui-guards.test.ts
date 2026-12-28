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

  // A native checkbox or radio that is drawn over has to be drawn with the
  // same 3:1 edge, unchecked included (WCAG 1.4.11).
  it("hidden natively are redrawn with --border-control", () => {
    const out: string[] = [];
    for (const f of files) {
      walk(f.sf, (n) => {
        if (!ts.isJsxOpeningElement(n) && !ts.isJsxSelfClosingElement(n)) return;
        if (n.tagName.getText() !== "input" || !/checkbox|radio/.test(attr(n, "type"))) return;
        if (!/sr-only|opacity-0|appearance-none|\bhidden\b/.test(attr(n, "className"))) return;
        let edge = false;
        for (let p: ts.Node = n.parent; p && !edge; p = p.parent) {
          if (!ts.isJsxElement(p)) continue;
          walk(p, (c) => {
            if ((ts.isJsxOpeningElement(c) || ts.isJsxSelfClosingElement(c)) && attr(c, "aria-hidden") && /border-(\[var\(--border-control\)\]|control)/.test(attr(c, "className"))) edge = true;
          });
          if (p.openingElement.tagName.getText() === "label") break;
        }
        if (!edge) out.push(at(f, n));
      });
    }
    expect(out).toEqual([]);
  });

  // A submit that waits for a field says which one.
  it("say what a disabled submit is waiting for", () => {
    const out: string[] = [];
    for (const f of files) {
      walk(f.sf, (n) => {
        if ((!ts.isJsxOpeningElement(n) && !ts.isJsxSelfClosingElement(n)) || n.tagName.getText() !== "Button") return;
        if (/!\w+(\.\w+)*\.trim\(\)/.test(attr(n, "disabled")) && !attr(n, "disabledReason") && !attr(n, "title")) out.push(at(f, n));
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

describe("tables", () => {
  // ScrollX names the scroller, makes it focusable while it overflows and
  // shows there is more to the right.
  it("sit in a ScrollX", () => {
    const out: string[] = [];
    for (const f of files) {
      walk(f.sf, (n) => {
        if (!ts.isJsxOpeningElement(n) || n.tagName.getText() !== "table") return;
        for (let p: ts.Node = n.parent.parent; p; p = p.parent) {
          if (ts.isJsxElement(p) && p.openingElement.tagName.getText() === "ScrollX") return;
        }
        out.push(at(f, n));
      });
    }
    // The canvas list view is the page itself and scrolls in its own region.
    expect(out.filter((p) => !p.startsWith("components/project/ProjectListView.tsx"))).toEqual([]);
  });

  it("have sentence-case headers", () => {
    const out: string[] = [];
    for (const f of files) {
      walk(f.sf, (n) => {
        if (!ts.isJsxOpeningElement(n) || !["tr", "th", "thead"].includes(n.tagName.getText())) return;
        if (/\buppercase\b/.test(attr(n, "className"))) out.push(at(f, n));
      });
    }
    expect(out).toEqual([]);
  });
});

describe("charts", () => {
  // role=img hides that a thing can be operated; a focusable chart is a slider.
  it("aren't focusable images", () => {
    const out: string[] = [];
    for (const f of files) {
      walk(f.sf, (n) => {
        if (!ts.isJsxOpeningElement(n) && !ts.isJsxSelfClosingElement(n)) return;
        if (attr(n, "role") === '"img"' && attr(n, "tabIndex")) out.push(at(f, n));
      });
    }
    expect(out).toEqual([]);
  });
});

describe("scrolling text blocks", () => {
  // Safari gives a scroller no focus of its own, so its text can't be
  // reached with the keyboard.
  it("take focus and have a name", () => {
    const out: string[] = [];
    for (const f of files) {
      walk(f.sf, (n) => {
        if (!ts.isJsxOpeningElement(n) || n.tagName.getText() !== "pre") return;
        if (!/\boverflow-(x-|y-)?auto\b/.test(attr(n, "className"))) return;
        if (!attr(n, "tabIndex") || !attr(n, "role") || !attr(n, "aria-label")) out.push(at(f, n));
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

describe("controls", () => {
  it("don't nest", () => {
    const out: string[] = [];
    for (const f of files) {
      walk(f.sf, (n) => {
        if (!ts.isJsxElement(n) || !["button", "a", "Link", "Button"].includes(n.openingElement.tagName.getText())) return;
        for (const c of n.children) {
          walk(c, (k) => {
            // A control handed to a prop (Button's render) replaces the outer one.
            if ((ts.isJsxOpeningElement(k) || ts.isJsxSelfClosingElement(k)) && ["button", "a", "Link", "Button", "Switch", "CopyButton"].includes(k.tagName.getText())) out.push(at(f, k));
          });
        }
      });
    }
    expect(out).toEqual([]);
  });
});

describe("wrapping rows", () => {
  // flex-1 alone starts from zero width, so a wrapping row never wraps it: its
  // text is squeezed to a column of single words beside fixed buttons.
  it("give their growing text a basis", () => {
    const out: string[] = [];
    for (const f of files) {
      walk(f.sf, (n) => {
        if (!ts.isJsxElement(n)) return;
        const row = attr(n.openingElement, "className");
        if (!/(?<![\w:-])flex-wrap/.test(row) || /(?<![\w:-])flex-col/.test(row)) return;
        for (const c of n.children) {
          const kid = ts.isJsxElement(c) ? c.openingElement : ts.isJsxSelfClosingElement(c) ? c : undefined;
          if (!kid || kid.tagName.getText() === "Input") continue;
          const cls = attr(kid, "className");
          if (/(?<![\w:-])flex-1\b/.test(cls) && /min-w-0/.test(cls) && !/basis-/.test(cls)) out.push(at(f, kid));
        }
      });
    }
    expect(out).toEqual([]);
  });
});

describe("inline overlays", () => {
  // Rendered inside a space-y stack, an overlay gets that stack's margin and
  // its scrim stops short of the screen edge.
  it("zero the margin their parent may add", () => {
    const out: string[] = [];
    for (const f of files) {
      if (f.p.startsWith("components/ui/")) continue;
      walk(f.sf, (n) => {
        if ((ts.isJsxOpeningElement(n) || ts.isJsxSelfClosingElement(n)) && /\bfixed inset-0\b(?!.*\bm-0\b)/.test(attr(n, "className"))) out.push(at(f, n));
      });
    }
    expect(out).toEqual([]);
  });
});

describe("modal surfaces", () => {
  // One Tab trap (lib/use-modal-focus) for every hand-built dialog, drawer
  // and side panel; tests/e2e/every-route.spec.ts presses Tab in each.
  it("trap Tab through useFocusTrap", () => {
    const out: string[] = [];
    for (const f of files) {
      if (f.p.startsWith("components/ui/") || f.p === "lib/use-modal-focus.ts") continue;
      const trapped = /\buse(ModalFocus|FocusTrap)\(/.test(f.text);
      walk(f.sf, (n) => {
        if ((ts.isJsxOpeningElement(n) || ts.isJsxSelfClosingElement(n)) && attr(n, "aria-modal") && !trapped) out.push(at(f, n));
      });
      if (/e\.key === "Tab"[^\n]*\n[^\n]*(first|last)\.focus\(/.test(f.text)) out.push(`${f.p}: hand-rolled Tab trap`);
    }
    expect(out).toEqual([]);
  });
});

describe("service settings", () => {
  it("name each section the same in the rail and on its card", () => {
    const dir = "components/service/overlay/settings/";
    const panel = files.find((f) => f.p === "components/service/overlay/ServiceSettingsPanel.tsx")?.text ?? "";
    const rail = new Map([...panel.matchAll(/\{ id: "(\w+)", label: "([^"]+)"/g)].map((m) => [m[1], m[2]]));
    const image = /s\.id === "build" && state\.runtime === "image" \? \{ \.\.\.s, label: "Image"/.test(panel);
    const out: string[] = [];
    for (const f of files.filter((x) => x.p.startsWith(dir))) {
      walk(f.sf, (n) => {
        if (!ts.isJsxOpeningElement(n) || n.tagName.getText() !== "Section") return;
        const id = attr(n, "id").replaceAll('"', "");
        const title = attr(n, "title");
        if (!title.startsWith('"')) return;
        const ok = rail.get(id) === title.slice(1, -1) || (id === "build" && title === '"Image"' && image);
        if (!ok) out.push(`${at(f, n)} ${id}: rail "${rail.get(id)}", card ${title}`);
      });
    }
    expect(out).toEqual([]);
    expect(rail.size).toBeGreaterThan(10);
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
  // the card's own controls. A box that makes a stacking context traps the
  // controls inside it under that link whatever their z-index, so it has to
  // let the pointer through (its controls opt back in with
  // pointer-events-auto). tests/e2e/card-hit-test.spec.ts asks the browser.
  it("have no stacking context that traps their controls", () => {
    const out: string[] = [];
    for (const f of files) {
      let overlay = false;
      const boxes: ts.JsxOpeningElement[] = [];
      walk(f.sf, (n) => {
        if (!ts.isJsxOpeningElement(n) && !ts.isJsxSelfClosingElement(n)) return;
        const cls = attr(n, "className");
        const link = ["a", "button", "Link"].includes(n.tagName.getText());
        if (link && /absolute inset-0/.test(cls)) overlay = true;
        else if (!link && ts.isJsxOpeningElement(n) && /(?<![\w:-])(isolate|opacity-\d|transform)\b/.test(cls)) boxes.push(n);
      });
      if (!overlay) continue;
      for (const n of boxes) if (!/pointer-events-none/.test(attr(n, "className"))) out.push(at(f, n));
    }
    expect(out).toEqual([]);
  });
});
