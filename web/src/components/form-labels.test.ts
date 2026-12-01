import { readdirSync, readFileSync } from "node:fs";
import path from "node:path";
import ts from "typescript";
import { describe, expect, it } from "vitest";

// Static guard: every form control and hand-built dialog carries a name
// (WCAG 4.1.2 / 3.3.2), and every <label> is tied to a control. A
// placeholder is not a name.
const CONTROLS = new Set(["input", "textarea", "select", "Input", "Textarea", "Select", "SettingsSelect", "Combobox"]);
const NAMING = ["aria-label", "aria-labelledby"];
const SELF_NAMED_TYPES = new Set(["hidden", "submit", "button", "file"]);
const src = path.resolve(__dirname, "..");

function tagName(n: ts.JsxOpeningLikeElement): string {
  return n.tagName.getText();
}

// Components that wrap their child in a <label>, found rather than listed:
// any component whose own JSX is a <label> around {children}.
function labelWrappers(files: readonly ts.SourceFile[]): Set<string> {
  const out = new Set(["label", "Label"]);
  for (const f of files) {
    f.forEachChild(function top(n): void {
      if (ts.isFunctionDeclaration(n) && n.name && n.body) {
        const text = n.body.getText(f);
        if (/<label[\s>][\s\S]*\{children\}[\s\S]*<\/label>/.test(text)) out.add(n.name.text);
        // FormField-style: passes the generated id to its child.
        if (/cloneElement\(|htmlFor=\{/.test(text) && /\bchildren\b/.test(text)) out.add(n.name.text);
      }
      n.forEachChild(top);
    });
  }
  return out;
}

// Text fields whose name is on screen some other way than a <label>.
const VISIBLE_OTHERWISE: Record<string, string> = {
  "components/service/EnvVarsEditor.tsx r.name ? `Name of variable ${r.name}` : `Name of new variable`": "a cell of the variables table",
  "components/service/envvars/RawEnvEditor.tsx Variables as .env": "the Raw tab it fills",
  "components/service/EnvVarParts.tsx .env contents": "the dialog's only field, titled Paste .env",
  "components/addon/overlay/SQLTab.tsx SQL query": "the query pane of the Data tab",
  "components/addon/overlay/data/InsertRowDialog.tsx c.name": "the column name heads its row",
  "components/service/workspace/ServiceWorkspace.tsx Service display name": "renames the title in place",
  "components/project/ConfigTab.tsx Project config (kuso.yaml)": "the page it fills",
  "components/service/overlay/ServiceSettingsPanel.tsx `Branch ${service} tracks in ${env}`": "the section's title",
  "components/shared/CronPicker.tsx Cron expression": "the Custom schedule tab it fills",
  "app/(app)/settings/nodes/view.tsx Label key": "one key=value chip, shown as such",
  "app/(app)/settings/nodes/view.tsx Label value": "one key=value chip, shown as such",
  "components/addon/overlay/SettingsTab.tsx `Rule ${i + 1} label key`": "one key=value row of the rule list",
  "components/addon/overlay/SettingsTab.tsx `Rule ${i + 1} label value`": "one key=value row of the rule list",
  "components/service/overlay/settings/PlacementSection.tsx Label key": "one key=value row of the rule list",
  "components/service/overlay/settings/PlacementSection.tsx Label value": "one key=value row of the rule list",
  // Primitives: their callers wrap them in a Field.
  "components/service/overlay/settings/ScaleSection.tsx opts.label": "wrapped in a Field by its callers",
  "components/service/overlay/settings/ScaleSection.tsx label": "wrapped in a Field by its callers",
  "components/service/overlay/settings/BranchInput.tsx ariaLabel": "wrapped in a Field by its callers",
  "components/service/envvars/refCatalog.tsx ariaLabel": "a cell of the variables table",
};

// Placeholder-only fields (WCAG 3.3.2): an aria-label helps a screen reader,
// but everyone else loses the name with the first keystroke. Search and
// filter boxes keep their name in the magnifier and the list they narrow.
function placeholderOnlyIn(f: ts.SourceFile, wrappers: ReadonlySet<string>): string[] {
  const out: string[] = [];
  const visit = (n: ts.Node, wrapped: boolean): void => {
    if ((ts.isJsxOpeningElement(n) || ts.isJsxSelfClosingElement(n)) && /^(input|textarea|Input|Textarea)$/.test(tagName(n))) {
      const get = (name: string) =>
        n.attributes.properties
          .find((a): a is ts.JsxAttribute => ts.isJsxAttribute(a) && a.name.getText() === name)
          ?.initializer?.getText()
          .replace(/^[{"]+|[}"]+$/g, "");
      const label = get("aria-label");
      if (label && get("placeholder") && !wrapped && get("type") !== "search" && !/\b(Search|Filter|Find)\b|contains$/.test(label)) {
        const hit = `${path.relative(src, f.fileName)} ${label}`;
        if (!(hit in VISIBLE_OTHERWISE)) out.push(hit);
      }
    }
    if (ts.isJsxElement(n)) {
      const inside = wrapped || wrappers.has(tagName(n.openingElement));
      visit(n.openingElement, wrapped);
      n.children.forEach((c) => visit(c, inside));
      return;
    }
    n.forEachChild((c) => visit(c, wrapped));
  };
  visit(f, false);
  return out;
}

function unnamedIn(f: ts.SourceFile, wrappers: ReadonlySet<string>): string[] {
  const out: string[] = [];
  // A literal id only counts when a htmlFor in the same file points at it;
  // computed ids (useId) are taken on trust.
  const targets = new Set([...f.text.matchAll(/htmlFor="([^"]+)"/g)].map((m) => m[1]));
  const visit = (n: ts.Node, wrapped: boolean): void => {
    if (ts.isJsxOpeningElement(n) || ts.isJsxSelfClosingElement(n)) {
      const tag = tagName(n);
      const attrs = n.attributes.properties;
      const has = (name: string) => attrs.some((a) => ts.isJsxAttribute(a) && a.name.getText() === name);
      const typeAttr = attrs.find((a): a is ts.JsxAttribute => ts.isJsxAttribute(a) && a.name.getText() === "type");
      const type = typeAttr?.initializer && ts.isStringLiteral(typeAttr.initializer) ? typeAttr.initializer.text : "";
      const spread = attrs.some((a) => ts.isJsxSpreadAttribute(a));
      const idAttr = attrs.find((a): a is ts.JsxAttribute => ts.isJsxAttribute(a) && a.name.getText() === "id");
      const labelled = idAttr?.initializer
        ? !ts.isStringLiteral(idAttr.initializer) || targets.has(idAttr.initializer.text)
        : false;
      const hidden = has("aria-hidden") || has("hidden");
      if (
        CONTROLS.has(tag) &&
        !wrapped &&
        !spread &&
        !hidden &&
        !SELF_NAMED_TYPES.has(type) &&
        !labelled &&
        !NAMING.some(has)
      ) {
        const { line } = f.getLineAndCharacterOfPosition(n.getStart());
        out.push(`${path.relative(src, f.fileName)}:${line + 1} <${tag}>`);
      }
      const role = attrs.find((a): a is ts.JsxAttribute => ts.isJsxAttribute(a) && a.name.getText() === "role");
      if (role?.initializer && /"(alert)?dialog"/.test(role.initializer.getText()) && !NAMING.some(has)) {
        const { line } = f.getLineAndCharacterOfPosition(n.getStart());
        out.push(`${path.relative(src, f.fileName)}:${line + 1} dialog without a name`);
      }
      if (tag === "label" && ts.isJsxOpeningElement(n) && !has("htmlFor") && !spread) {
        const body = n.parent.getText();
        const tied = [...CONTROLS].some((c) => body.includes(`<${c}`)) || /\{children\}|<(Switch|Checkbox|[A-Z]\w*)/.test(body);
        if (!tied) {
          const { line } = f.getLineAndCharacterOfPosition(n.getStart());
          out.push(`${path.relative(src, f.fileName)}:${line + 1} <label> without a control`);
        }
      }
    }
    if (ts.isJsxElement(n)) {
      const inside = wrapped || wrappers.has(tagName(n.openingElement));
      visit(n.openingElement, wrapped);
      n.children.forEach((c) => visit(c, inside));
      return;
    }
    n.forEachChild((c) => visit(c, wrapped));
  };
  visit(f, false);
  return out;
}

describe("form controls", () => {
  const files = readdirSync(src, { recursive: true, encoding: "utf8" })
    .filter((p) => p.endsWith(".tsx"))
    .map((p) => {
      const full = path.join(src, p);
      return ts.createSourceFile(full, readFileSync(full, "utf8"), ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX);
    });
  const wrappers = labelWrappers(files);

  it("have a label that stays when you type", () => {
    expect(files.flatMap((f) => placeholderOnlyIn(f, wrappers))).toEqual([]);
  });

  it("all have an accessible name", () => {
    expect(files.flatMap((f) => unnamedIn(f, wrappers))).toEqual([]);
  });
});
