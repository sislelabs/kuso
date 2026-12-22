import { readdirSync, readFileSync } from "node:fs";
import path from "node:path";
import ts from "typescript";
import { expect, it } from "vitest";

// A component that says "nothing here" or "not set up" from a query has to
// tell a failed load apart: `data` is undefined in both cases, and acting on
// the wrong one creates duplicates or replaces working credentials.
const src = path.resolve(__dirname, "..");

const EMPTY_COPY =
  /\b(No|Nothing)\s[^.<{]*\b(yet|found|configured|set|here|to)\b|\b(not|isn't|isn&apos;t|aren't|aren&apos;t) (configured|set up|connected|installed|enabled)\b|\bNot (configured|set up|connected|backed up)\b|\b(Connect|Create|Set up|Configure) (a|an|the|your|GitHub|S3)\b/;
// Reading any of these off the query result means the author looked.
const ERROR_READS = new Set(["isError", "error", "isSuccess", "isFetched", "status", "isLoadingError", "failureReason"]);

type Fn = ts.FunctionDeclaration | ts.ArrowFunction | ts.FunctionExpression;
const isFn = (n: ts.Node): n is Fn => ts.isFunctionDeclaration(n) || ts.isArrowFunction(n) || ts.isFunctionExpression(n);

function walk(n: ts.Node, visit: (n: ts.Node) => void) {
  visit(n);
  n.forEachChild((c) => walk(c, visit));
}

const SETUP_COMPONENT = /^(EmptyState|(Create|Connect|Setup|SetUp|Configure)[A-Z]\w*)$/;

// Names whose failure the component can't confuse with "empty": what they
// decide is worded for unknown, or another checked query decides it too.
const ALLOWED = new Set([
  // env revisions only add config rows to the service's checked release list.
  "components/service/overlay/ServiceDeploymentsPanel.tsx ImageReleaseHistory: useRevisions as envRevs",
  // Env and service have their own error screens; these only pick a fix.
  "components/service/workspace/ServiceWorkspace.tsx ServiceWorkspace: useProject as proj",
  "components/service/workspace/ServiceWorkspace.tsx ServiceWorkspace: useLatestBuilds as latestBuilds",
  // The health strip says when the check couldn't be read.
  "components/service/workspace/ServiceWorkspace.tsx ServiceWorkspace: useProjectUptime as uptime",
  // The shell doesn't render without a session.
  "app/(app)/settings/alerts/page.tsx AlertsPageInner: useSession as session",
]);

// Names used in the conditions that decide whether an empty or setup message
// shows.
function emptyConditions(fn: Fn): Set<string> {
  const names = new Set<string>();
  const collect = (cond: ts.Node) => walk(cond, (n) => void (ts.isIdentifier(n) && names.add(n.text)));
  walk(fn, (n) => {
    const empty =
      (ts.isJsxText(n) && EMPTY_COPY.test(n.text)) ||
      (ts.isStringLiteralLike(n) && !ts.isJsxAttribute(n.parent) && EMPTY_COPY.test(n.text)) ||
      ((ts.isJsxOpeningElement(n) || ts.isJsxSelfClosingElement(n)) && SETUP_COMPONENT.test(n.tagName.getText()));
    if (!empty) return;
    for (let child: ts.Node = n, p = n.parent; child !== fn && p; child = p, p = p.parent) {
      if (ts.isConditionalExpression(p) && child !== p.condition) collect(p.condition);
      if (ts.isIfStatement(p) && child !== p.expression) collect(p.expression);
      if (ts.isBinaryExpression(p) && child === p.right && p.operatorToken.kind === ts.SyntaxKind.AmpersandAmpersandToken) collect(p.left);
    }
  });
  return names;
}

// name and every local computed from it.
function derivedFrom(name: string, body: ts.Block): Set<string> {
  const out = new Set([name]);
  for (let size = 0; size !== out.size; ) {
    size = out.size;
    for (const st of body.statements) {
      if (!ts.isVariableStatement(st)) continue;
      for (const d of st.declarationList.declarations) {
        let uses = false;
        if (d.initializer) walk(d.initializer, (n) => void (ts.isIdentifier(n) && out.has(n.text) && (uses = true)));
        if (uses) walk(d.name, (n) => void (ts.isIdentifier(n) && out.add(n.text)));
      }
    }
  }
  return out;
}

// Query results the component reads `.data` from without looking for an error.
function uncheckedQueries(fn: Fn): string[] {
  const out: string[] = [];
  const conditions = emptyConditions(fn);
  if (conditions.size === 0) return out;
  const body = fn.body;
  if (!body || !ts.isBlock(body)) return out;
  for (const st of body.statements) {
    if (!ts.isVariableStatement(st)) continue;
    for (const d of st.declarationList.declarations) {
      if (!d.initializer || !ts.isCallExpression(d.initializer)) continue;
      const callee = d.initializer.expression.getText();
      if (!/^use[A-Z]/.test(callee) || /^use(Mutation|State|Ref|Memo|Callback|Form|FieldErrors|QueryClient|Context)$/.test(callee)) continue;
      if (ts.isObjectBindingPattern(d.name)) {
        const names = d.name.elements.map((e) => (e.propertyName ?? e.name).getText());
        const data = d.name.elements.find((e) => (e.propertyName ?? e.name).getText() === "data")?.name.getText();
        const decides = data && [...derivedFrom(data, body)].some((x) => conditions.has(x));
        if (decides && !names.some((x) => ERROR_READS.has(x))) out.push(callee);
        continue;
      }
      if (!ts.isIdentifier(d.name)) continue;
      const name = d.name.text;
      let data = false;
      let checked = false;
      walk(body, (n) => {
        if (!ts.isIdentifier(n) || n.text !== name || n === d.name) return;
        const p = n.parent;
        if (ts.isPropertyAccessExpression(p) && p.expression === n) {
          if (p.name.text === "data") data = true;
          if (ERROR_READS.has(p.name.text)) checked = true;
          // `!q.data` and `q.data ?` are their own branch for "not known".
          const q = p.parent;
          if (p.name.text === "data" && ts.isPrefixUnaryExpression(q)) checked = true;
          if (p.name.text === "data" && ts.isConditionalExpression(q) && q.condition === p) checked = true;
        } else if (!(ts.isPropertyAssignment(p) && p.name === n) && !(ts.isPropertyAccessExpression(p) && p.name === n)) {
          // Handed on whole (a prop, a helper): whoever gets it sees the error.
          checked = true;
        }
      });
      if (data && !checked && [...derivedFrom(name, body)].some((x) => conditions.has(x))) out.push(`${callee} as ${name}`);
    }
  }
  return out;
}

it("a failed load never reads as an empty or unconfigured page", { timeout: 60_000 }, () => {
  const out: string[] = [];
  for (const p of readdirSync(src, { recursive: true, encoding: "utf8" })) {
    if (!p.endsWith(".tsx") || p.endsWith(".test.tsx")) continue;
    const sf = ts.createSourceFile(p, readFileSync(path.join(src, p), "utf8"), ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX);
    walk(sf, (n) => {
      if (!isFn(n) || (isFn(n.parent) && !ts.isBlock(n.parent))) return;
      const name = ts.isFunctionDeclaration(n) ? n.name?.text : ts.isVariableDeclaration(n.parent) ? n.parent.name.getText() : undefined;
      if (!name || !/^[A-Z]/.test(name)) return;
      for (const q of uncheckedQueries(n)) {
        const hit = `${p} ${name}: ${q}`;
        if (!ALLOWED.has(hit)) out.push(hit);
      }
    });
  }
  expect(out).toEqual([]);
});

// The same mistake one step earlier: a hook or component that folds
// "unknown" into false. `!!q.data?.configured` is false on a failed load too.
it("no query flag is collapsed to false without looking at the error", () => {
  const out: string[] = [];
  for (const p of readdirSync(src, { recursive: true, encoding: "utf8" })) {
    if (!/\.tsx?$/.test(p) || /\.test\.tsx?$/.test(p)) continue;
    const text = readFileSync(path.join(src, p), "utf8");
    for (const m of text.matchAll(/!!(\w+)\.data\?\.(configured|enabled|connected|installed|hasSecret|supported)\b/g)) {
      const q = m[1];
      if (!new RegExp(`\\b${q}\\.(isError|error|isSuccess|status)\\b`).test(text)) out.push(`${p}: ${m[0]}`);
    }
  }
  expect(out).toEqual([]);
});
