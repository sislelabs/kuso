import { readdirSync, readFileSync, statSync } from "node:fs";
import { join, relative } from "node:path";
import ts from "typescript";
import { describe, expect, it } from "vitest";

// WCAG 2.5.3 Label in Name: when a control shows text, its accessible name
// must contain that text, or "click Send test" in voice control finds
// nothing. This walks every .tsx for elements with an aria-label and the
// text they render, and fails when the text isn't in the label. Dynamic
// text is checked through its literal alternatives ({x ?? "All projects"});
// the every-route axe run catches the rest.

const SRC = join(__dirname, "..", "..");

function files(dir: string): string[] {
  return readdirSync(dir).flatMap((name) => {
    const p = join(dir, name);
    if (statSync(p).isDirectory()) return name === "node_modules" ? [] : files(p);
    return p.endsWith(".tsx") && !p.endsWith(".test.tsx") ? [p] : [];
  });
}

const norm = (s: string) =>
  s
    .replace(/&apos;|&#39;/g, "'")
    .replace(/&quot;/g, '"')
    .replace(/&amp;/g, "&")
    .replace(/[’‘]/g, "'")
    .replace(/[…]/g, "...")
    .replace(/\s+/g, " ")
    .trim()
    .toLowerCase();

// The label's literal text; a template's substitutions could be anything,
// so visible text must sit in the literal parts to count as contained.
function labelParts(init: ts.Expression): string[] | null {
  if (ts.isStringLiteral(init) || ts.isNoSubstitutionTemplateLiteral(init)) return [init.text];
  if (ts.isTemplateExpression(init)) return [init.head.text, ...init.templateSpans.map((s) => s.literal.text)];
  return null;
}

const contains = (parts: string[], text: string) => parts.some((p) => norm(p).includes(text)) || norm(parts.join(" ")).includes(text);

// Roles whose name comes from their content: only there can the visible
// text and the name disagree (a labelled table or nav is just a landmark).
const NAMED_FROM_CONTENT = /^(button|a|Link|Button|summary|\w*Trigger)$/;
const CONTENT_ROLES = /^"(button|link|tab|menuitem\w*|switch|checkbox|radio|option|treeitem)"$/;

function isWidget(el: ts.JsxOpeningLikeElement): boolean {
  if (NAMED_FROM_CONTENT.test(el.tagName.getText())) return true;
  const role = attr(el, "role")?.initializer;
  return !!role && CONTENT_ROLES.test(role.getText());
}

function hasClass(el: ts.JsxOpeningLikeElement, cls: RegExp): boolean {
  return el.attributes.properties.some(
    (a) =>
      ts.isJsxAttribute(a) &&
      a.name.getText() === "className" &&
      a.initializer !== undefined &&
      cls.test(a.initializer.getText()),
  );
}

// Literal strings an expression child can render.
function literalAlternatives(e: ts.Expression): string[] {
  if (ts.isStringLiteral(e) || ts.isNoSubstitutionTemplateLiteral(e)) return [e.text];
  if (ts.isParenthesizedExpression(e)) return literalAlternatives(e.expression);
  if (ts.isConditionalExpression(e)) return [...literalAlternatives(e.whenTrue), ...literalAlternatives(e.whenFalse)];
  if (ts.isBinaryExpression(e)) {
    const op = e.operatorToken.kind;
    if (op === ts.SyntaxKind.QuestionQuestionToken || op === ts.SyntaxKind.BarBarToken) return [...literalAlternatives(e.left), ...literalAlternatives(e.right)];
    if (op === ts.SyntaxKind.AmpersandAmpersandToken) return literalAlternatives(e.right);
  }
  return [];
}

// Visible text of a JSX subtree: static text joined, plus each literal
// alternative of an expression child on its own.
function visibleText(children: ts.NodeArray<ts.JsxChild>): { text: string; alternatives: string[] } {
  let text = "";
  const alternatives: string[] = [];
  for (const c of children) {
    if (ts.isJsxText(c)) text += ` ${c.text}`;
    else if (ts.isJsxExpression(c) && c.expression) alternatives.push(...literalAlternatives(c.expression));
    else if (ts.isJsxElement(c)) {
      if (hasClass(c.openingElement, /sr-only/) || attr(c.openingElement, "aria-hidden")) continue;
      const inner = visibleText(c.children);
      text += ` ${inner.text}`;
      alternatives.push(...inner.alternatives);
    }
  }
  return { text, alternatives };
}

function attr(el: ts.JsxOpeningLikeElement, name: string): ts.JsxAttribute | undefined {
  return el.attributes.properties.find((a): a is ts.JsxAttribute => ts.isJsxAttribute(a) && a.name.getText() === name);
}

export function labelInNameViolations(file: string, source: string): string[] {
  const sf = ts.createSourceFile(file, source, ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX);
  const out: string[] = [];
  const visit = (n: ts.Node) => {
    if (ts.isJsxElement(n)) {
      const a = attr(n.openingElement, "aria-label");
      const init = a?.initializer;
      const expr = init && ts.isJsxExpression(init) ? init.expression : init;
      const parts = expr && isWidget(n.openingElement) ? labelParts(expr) : null;
      if (parts) {
        const { text, alternatives } = visibleText(n.children);
        // "Saving..." is a busy state nobody speaks to.
        const shown = [text, ...alternatives].map(norm).filter((t) => /\w\w/.test(t) && !t.endsWith("..."));
        for (const t of shown) {
          if (!contains(parts, t)) {
            const line = sf.getLineAndCharacterOfPosition(n.getStart()).line + 1;
            out.push(`${file}:${line} shows "${t}" but is named ${a!.initializer!.getText()}`);
          }
        }
      }
    }
    ts.forEachChild(n, visit);
  };
  visit(sf);
  return out;
}

describe("label in name (WCAG 2.5.3)", () => {
  it("flags a label that drops the visible text", () => {
    expect(labelInNameViolations("x.tsx", `<button aria-label={\`Send a test alert for \${n}\`}>Send test</button>`)).toHaveLength(1);
    expect(labelInNameViolations("x.tsx", `<button aria-label="Switch project">{name ?? "All projects"}</button>`)).toHaveLength(1);
    expect(labelInNameViolations("x.tsx", `<button aria-label={\`Send test alert for \${n}\`}>Send test</button>`)).toEqual([]);
    expect(labelInNameViolations("x.tsx", `<button aria-label="Close"><X /></button>`)).toEqual([]);
  });

  it("holds for every component", () => {
    const all = files(SRC).flatMap((f) => labelInNameViolations(relative(SRC, f), readFileSync(f, "utf8")));
    expect(all).toEqual([]);
  });
});
