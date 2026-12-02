import { readdirSync, readFileSync } from "node:fs";
import path from "node:path";
import ts from "typescript";
import { expect, it } from "vitest";

// Default UI copy speaks the user's language: no Kubernetes or ingress
// internals. Raw terms belong under "Infrastructure details"
// (<InfraDetails>), behind an Advanced toggle (`showAdvanced && …`,
// data-settings-advanced), or on the admin pages listed in ADMIN_ONLY.
const JARGON = /\b(pods?|PVCs?|CRDs?|helm|Traefik|envFrom)\b/i;

// Instance-admin and operator surfaces, where the platform's own words
// are the point.
const ADMIN_ONLY = [
  /^app\/\(app\)\/settings\//,
  /^components\/settings\//,
  /^components\/health\//,
  /^components\/nodes?\//,
  /^components\/insights\//,
  /^components\/vulns\//,
  /^app\/\(app\)\/admin\//,
];

// Props whose string value is shown to people.
const COPY_PROPS = new Set([
  "label",
  "hint",
  "description",
  "title",
  "placeholder",
  "aria-label",
  "confirmLabel",
  "body",
  "summary",
  "footerNote",
  "status",
  "emptyNote",
  "what",
  "disabledReason",
  "stateLabel",
  "headline",
]);

// Cards that only render inside the folded Advanced settings, and
// sections that only render inside <InfraDetails>.
const FOLDED = new Set([
  "components/service/overlay/settings/AccessSection.tsx",
  "components/service/overlay/settings/AllowListControl.tsx",
  "components/service/overlay/settings/PlacementSection.tsx",
  "components/service/overlay/settings/VolumesSection.tsx",
  "components/service/overlay/settings/VolumeBackups.tsx",
  "components/service/overlay/settings/FilesSection.tsx",
  "components/service/overlay/settings/BuildSection.tsx",
  "components/service/overlay/settings/DeploySection.tsx",
  "components/service/overlay/settings/ReleaseSection.tsx",
  "components/service/overlay/settings/UptimeSection.tsx",
  "components/service/overlay/settings/AlertsSection.tsx",
  "components/service/overlay/settings/IntegrationsSection.tsx",
  "components/service/overlay/settings/SecuritySection.tsx",
  "components/service/overlay/ServicePodsSection.tsx",
  "components/service/overlay/ServiceEventsSection.tsx",
  "components/addon/overlay/AddonPodsSection.tsx",
]);

// Files that still carry jargon in default copy, owned by other work in
// flight. Shrink this list; never grow it.
const KNOWN: ReadonlySet<string> = new Set([
  "components/canvas/ProjectCanvas.tsx",
  "components/command/CommandPalette.tsx",
  "components/cron/CronRuns.tsx",
  "components/layout/NewEnvironmentDialog.tsx",
  "components/project/ProjectAccessPanel.tsx",
  "components/project/ProjectStatusStrip.tsx",
  "components/project/list/ProjectTile.tsx",
  "app/(app)/projects/[project]/settings/view.tsx",
  "app/(app)/projects/[project]/services/new/view.tsx",
]);

const src = path.resolve(__dirname, "..");

function isAdvancedGuard(n: ts.Node): boolean {
  // {showAdvanced && (...)} / {advanced && ...}
  return (
    ts.isBinaryExpression(n) &&
    n.operatorToken.kind === ts.SyntaxKind.AmpersandAmpersandToken &&
    /advanced/i.test(n.left.getText())
  );
}

function skipped(n: ts.Node): boolean {
  if (ts.isJsxElement(n)) {
    const open = n.openingElement;
    if (open.tagName.getText() === "InfraDetails") return true;
    if (open.attributes.properties.some((a) => ts.isJsxAttribute(a) && a.name.getText() === "data-settings-advanced")) return true;
  }
  return isAdvancedGuard(n);
}

function copyOf(n: ts.Node): string | null {
  if (ts.isJsxText(n)) return n.text;
  if (!ts.isStringLiteral(n) && !ts.isNoSubstitutionTemplateLiteral(n) && !ts.isTemplateExpression(n)) return null;
  if (n.parent && ts.isTemplateSpan(n.parent)) return null;
  // A template's code (${…}) isn't copy, only its literal parts.
  const text = ts.isTemplateExpression(n) ? [n.head.text, ...n.templateSpans.map((t) => t.literal.text)].join(" … ") : n.text;
  // A string is copy when it's a shown prop's value or rendered as a child.
  for (let p: ts.Node | undefined = n.parent; p; p = p.parent) {
    if (ts.isJsxAttribute(p)) return COPY_PROPS.has(p.name.getText()) ? text : null;
    if (ts.isJsxExpression(p) && p.parent && (ts.isJsxElement(p.parent) || ts.isJsxFragment(p.parent))) return text;
    if (ts.isCallExpression(p) && /^toast(\.\w+)?$/.test(p.expression.getText())) return text;
    if (ts.isPropertyAssignment(p) && ["headline", "body", "sentence", "action", "description"].includes(p.name.getText())) return text;
    if (ts.isBlock(p) || ts.isSourceFile(p)) return null;
  }
  return null;
}

it("default UI copy has no Kubernetes jargon", { timeout: 60_000 }, () => {
  const out: string[] = [];
  for (const p of readdirSync(src, { recursive: true, encoding: "utf8" })) {
    if (!p.endsWith(".tsx") || p.endsWith(".test.tsx")) continue;
    if (ADMIN_ONLY.some((re) => re.test(p)) || FOLDED.has(p) || KNOWN.has(p)) continue;
    const sf = ts.createSourceFile(p, readFileSync(path.join(src, p), "utf8"), ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX);
    const visit = (n: ts.Node) => {
      if (skipped(n)) return;
      const text = copyOf(n);
      if (text && JARGON.test(text)) {
        out.push(`${p}:${sf.getLineAndCharacterOfPosition(n.getStart()).line + 1} ${text.trim().slice(0, 80)}`);
      }
      n.forEachChild(visit);
    };
    visit(sf);
  }
  expect(out).toEqual([]);
});
