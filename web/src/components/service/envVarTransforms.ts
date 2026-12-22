// Pure transform logic for the env-vars editor, extracted from
// EnvVarsEditor.tsx so the lossy-round-trip-sensitive conversions
// (secretKeyRef ↔ ${{ addon.KEY }} refs, resolved service DNS ↔
// ${{ svc.URL/HOST }} refs, rows ↔ dotenv text) are unit-testable
// without rendering the component. No React, no state — every export
// is a pure function over plain data. Behavior is a 1:1 move from the
// component; see envVarTransforms.test.ts for the round-trip contract.

import type { KusoEnvVar } from "@/types/projects";

// The entries of an environment's effective read that are service rows.
// A name only the environment sets renders as that environment's own row.
export function serviceRowVars(envVars: readonly KusoEnvVar[]): KusoEnvVar[] {
  return envVars.filter((v) => !v.noServiceValue && v.source !== "env-secret");
}

export interface Row {
  // Stable per-row id assigned at row-creation time. React's `key`
  // attribute reads this so renaming the var (which mutates `name`
  // on every keystroke) doesn't unmount the row + steal focus from
  // the input. Generated client-side; never persisted.
  id: string;
  name: string;
  value: string;
  // fromSecret marks a row backed by an OPAQUE secretKeyRef the editor
  // has no user-facing representation for — a manually-mounted secret,
  // a legacy fieldRef/configMapKeyRef, or an addon ref that hasn't
  // resolved yet (addons query still in flight). It stays non-editable:
  // the user re-wires it with the 🔗 picker rather than typing over it.
  // Addon/shared refs that DO resolve are NOT fromSecret — they render
  // as an editable ${{ addon.KEY }} value like any other. This is the
  // "one secret primitive" model: every row is just a value; the server
  // decides storage on save (auto:true). There is no user-facing "store
  // as secret" concept any more.
  fromSecret: boolean;
  visible: boolean;
  // secretBacked marks a row whose real value lives OFF the CR — a
  // managed <service>-secrets value (server tags it source:
  // "managed-secret") or an addon/shared secretKeyRef. It arrives
  // masked/blank on the default read, so the editor renders a "•••••"
  // placeholder and lets the eye trigger a reveal fetch to show the real
  // value. It's purely a display hint — save still routes through the
  // unified {value, auto:true} write, so a secretBacked row the user
  // re-types is stored wherever the server decides.
  secretBacked: boolean;
  // managed is true ONLY for a row loaded as source="managed-secret",
  // i.e. a value that lives in the <service>-secrets Secret with NO
  // spec.envVars entry. It's the one removal case the bulk POST (which
  // overwrites spec.envVars) can't delete — the value survives in the
  // Secret — so removing such a row needs an explicit per-key DELETE.
  // Every other row (literal, opaque secretKeyRef, resolved addon ref)
  // is deleted implicitly by being omitted from the bulk overwrite.
  managed?: boolean;
  // plain is the server's record for a managed row (KusoEnvVar.plain).
  plain?: boolean;
  // origValueFrom preserves the raw `valueFrom` blob the server sent
  // for a secret-backed row that the editor has NO user-facing
  // representation for (legacy fieldRef / configMapKeyRef, a
  // secretKeyRef against a renamed/deleted addon, or a ref that
  // simply hasn't resolved because the addons query is still in
  // flight). Without re-emitting it verbatim, toEnvVar collapsed these
  // rows to `{name}` only — and the server, seeing a name with neither
  // value nor valueFrom, DROPPED the var on every save. We stash the
  // original here at load time and hand it straight back on save so an
  // untouched fromSecret row round-trips losslessly. Undefined for
  // rows the editor CAN represent (plain values, addon refs) — those
  // re-resolve from their edited value.
  origValueFrom?: Record<string, unknown>;
  // origName is the name this row loaded with, so save() can tell a
  // RENAME from a fresh row. It matters only for secret-backed rows: a
  // rename queues a delete of the old key, and if the value was never
  // revealed there's no plaintext to re-write under the new name — so
  // save refuses rather than silently dropping the secret. Undefined for
  // rows the user added in this session.
  origName?: string;
  // addon is set for a row whose value comes from an addon's conn Secret
  // (source="addon-secret"). Display-only: it labels the row's origin. The
  // row saves like any other — as a normal service var that overrides the
  // addon's envFrom mount — so nothing about the write path branches on it.
  addon?: string;
  // resolved is the plaintext behind a ${{ addon.KEY }} ref row, filled on a
  // reveal read, or the selected environment's copy of a plain value.
  // Display-only: `value` stays what every environment shares.
  resolved?: string;
  // envRef is the addon key the selected environment reads
  // ("db-staging.DATABASE_URL") for a ref row. Display-only.
  envRef?: string;
  // envOnly: the selected environment has its own value for this name.
  envOnly?: boolean;
  // lost: staged, but its secret value went with a reload.
  lost?: boolean;
}

// rid mints a fresh id for a Row. Math.random is fine — these
// only need to be unique within the current editor session.
// envScopesOf lists the project's environment scopes, longest first, for
// literalToRef to strip from a resolved service URL.
export function envScopesOf(envs: readonly { metadata?: { labels?: Record<string, string> } }[] | undefined): string[] {
  const scopes = new Set<string>(["production"]);
  for (const e of envs ?? []) {
    const scope = e.metadata?.labels?.["kuso.sislelabs.com/env"];
    if (scope) scopes.add(scope);
  }
  return Array.from(scopes).sort((a, b) => b.length - a.length);
}

export function rid(): string {
  return Math.random().toString(36).slice(2, 10);
}

// reservedEnvWarning mirrors server-go's projects.envNameReserved
// rules so the user sees the conflict at typing time, not at save
// time. Server is still authoritative — these are nudges. Returns
// the reason string when the name is reserved; empty string otherwise.
export function reservedEnvWarning(name: string): string {
  if (!name) return "";
  if (name === "PORT") {
    return "PORT is set by kuso from Settings → Networking → Port";
  }
  if (name === "HOSTNAME") {
    return "HOSTNAME is reserved by the kubelet";
  }
  if (name.startsWith("KUBERNETES_")) {
    return "KUBERNETES_* is reserved for in-cluster API access";
  }
  return "";
}

// Prefixes that front-end frameworks inline into the client bundle at
// build time (Next.js, Vite, CRA, Nuxt, Expo, Gatsby, SvelteKit/Astro).
// Ordered longest-first so NUXT_PUBLIC_/EXPO_PUBLIC_ win over PUBLIC_.
const BUILD_TIME_PREFIXES = [
  "NEXT_PUBLIC_",
  "NUXT_PUBLIC_",
  "EXPO_PUBLIC_",
  "REACT_APP_",
  "GATSBY_",
  "VITE_",
  "PUBLIC_",
] as const;

// buildTimePrefix returns the framework prefix that makes `name` a
// build-time (bundle-inlined) variable, or "" when it isn't one.
export function buildTimePrefix(name: string): string {
  for (const p of BUILD_TIME_PREFIXES) {
    if (name.startsWith(p) && name.length > p.length) return p;
  }
  return "";
}

// addonByConnSecret maps "<project>-<addon>-conn" → "<addon>" so the
// editor can detect a secretKeyRef that originally came from an addon
// ref like ${{ postgres.DATABASE_URL }} and render it as a ref again
// instead of an opaque (from secret) row. Without this the round-trip
// — type ref, save, reload — collapses to a disabled placeholder and
// the user can't edit their own value.
export function addonShortByConnSecret(
  addons: ReadonlyArray<{ metadata: { name: string }; status?: { connectionSecret?: string } }>,
  project: string
): Map<string, string> {
  const out = new Map<string, string>();
  const prefix = project + "-";
  for (const a of addons) {
    const fqn = a.metadata?.name ?? "";
    const short = fqn.startsWith(prefix) ? fqn.slice(prefix.length) : fqn;
    const sec = a.status?.connectionSecret;
    if (sec) out.set(sec, short);
    // Fallback: addons without a populated status yet still follow the
    // canonical "<fqn>-conn" naming. Index that too so freshly-created
    // addons round-trip before the operator backfills status.
    if (fqn) out.set(fqn + "-conn", short);
  }
  return out;
}

export function toRow(
  v: KusoEnvVar,
  project: string,
  addonByConn: Map<string, string>,
  knownScopes: string[] = []
): Row {
  const row = sharedRow(v, project, addonByConn, knownScopes);
  if (v.envRef) row.envRef = v.envRef;
  if (v.envValue !== undefined) row.resolved = v.envValue;
  if (v.envOnly) {
    row.envOnly = true;
    // A blank shared value is withheld, not empty: never write it back.
    if (row.value === "") row.secretBacked = true;
  }
  return row;
}

function sharedRow(
  v: KusoEnvVar,
  project: string,
  addonByConn: Map<string, string>,
  knownScopes: string[]
): Row {
  // Detect "secretKeyRef pointing at a known addon" and render it as a
  // ${{ <addon>.<KEY> }} ref instead of treating it as opaque. Anything
  // else with a valueFrom (manual secretKeyRef, fieldRef, etc.) stays
  // fromSecret because we have no user-facing representation for it.
  //
  // Managed-secret keys (source: "managed-secret") live in the
  // <service>-secrets mount off the CR. On the default read they carry
  // no value; on a reveal read the server resolves the plaintext into
  // `value`. Under the "one secret primitive" model there's no separate
  // managed-secret row type any more — it's just a value row whose real
  // value is secret-backed (masked until revealed), edited + saved like
  // any other via the unified auto write.
  // Addon-supplied key (DATABASE_URL, POSTGRES_*, S3 creds, …). Fully
  // editable like any other row: the save writes a normal service var of
  // the same name, which takes precedence over the addon's envFrom mount.
  // `addon` is kept only so the row can show where the value comes from.
  if (v.source === "addon-secret") {
    return {
      id: rid(),
      name: v.name ?? "",
      value: v.value ?? "", // populated on a reveal read; blank otherwise
      fromSecret: false,
      secretBacked: true,
      visible: false,
      addon: v.addon,
      origName: v.name ?? "",
    };
  }
  if (v.source === "managed-secret") {
    return {
      id: rid(),
      name: v.name ?? "",
      value: v.value ?? "", // populated on a reveal read; blank otherwise
      fromSecret: false,
      secretBacked: true,
      managed: true,
      plain: v.plain,
      visible: false,
      origName: v.name ?? "",
    };
  }
  const ref = addonRefFromValueFrom(v.valueFrom, addonByConn) || pendingRef(v.valueFrom, project);
  if (ref) {
    // A resolved addon/shared ref. Editable as a ${{ addon.KEY }} value;
    // secret-backed so the eye can reveal the underlying plaintext.
    return {
      id: rid(),
      name: v.name ?? "",
      value: ref,
      fromSecret: false,
      secretBacked: true,
      visible: false,
      origName: v.name ?? "",
      resolved: v.value || undefined,
    };
  }
  const fromSecret = !!v.valueFrom;
  // On a reveal read the server populates `value` even for a secretKeyRef
  // (keeping valueFrom); on the default read it's blank for fromSecret.
  const raw = v.value ?? "";
  return {
    id: rid(),
    name: v.name ?? "",
    // Reverse server-resolved literals back to ${{ x.KEY }} form so
    // the editor shows the original ref the user wrote. fromSecret rows
    // are opaque — the reveal read may populate `value` for the eye, but
    // save re-emits their original valueFrom rather than the plaintext.
    value: fromSecret ? raw : literalToRef(raw, project, knownScopes),
    fromSecret,
    // A valueFrom we couldn't represent is still secret-backed for the
    // eye/reveal affordance; a plain literal is not.
    secretBacked: fromSecret,
    visible: false,
    // Stash the opaque valueFrom so save() can re-emit it unchanged —
    // the editor can't render it, but it must not silently delete it.
    origValueFrom: fromSecret ? v.valueFrom : undefined,
    origName: v.name ?? "",
  };
}

// addonRefFromValueFrom picks the secretKeyRef out of a valueFrom blob
// (server returns it as `Record<string, unknown>` to stay forward-compat
// with future kube valueFrom variants) and, if it points at a known
// addon's connection secret, returns the equivalent `${{ <addon>.<KEY> }}`
// ref. Returns "" when the secretKeyRef is opaque (manually-mounted
// secret unrelated to a kuso addon) so the caller falls back to the
// fromSecret display path.
export function addonRefFromValueFrom(
  vf: Record<string, unknown> | undefined,
  addonByConn: Map<string, string>
): string {
  if (!vf) return "";
  const skr = vf.secretKeyRef as { name?: string; key?: string } | undefined;
  if (!skr || !skr.name || !skr.key) return "";
  const short = addonByConn.get(skr.name);
  if (!short) return "";
  return `\${{ ${short}.${skr.key} }}`;
}

// pendingRef renders a ref to an addon the project doesn't have (yet). The
// server stores ${{ nope.URL }} as a ref to <project>-nope-conn; shown as
// anything else it no longer matched what was typed, so a deployed row
// stayed "staged" forever.
function pendingRef(vf: Record<string, unknown> | undefined, project: string): string {
  const skr = vf?.secretKeyRef as { name?: string; key?: string } | undefined;
  const prefix = `${project}-`;
  if (!skr?.name || !skr.key || !skr.name.startsWith(prefix) || !skr.name.endsWith("-conn")) return "";
  const name = skr.name.slice(prefix.length, -"-conn".length);
  return name ? `\${{ ${name}.${skr.key} }}` : "";
}

// rowDiffLabel renders a Row's value for the confirm-dialog diff without
// leaking the plaintext of a genuine secret. Rules:
//   - opaque secret ref (fromSecret) → "<secret>"
//   - a ${{ ref }} value → shown verbatim (names the source, not the
//     sensitive value; clipped so a long ref doesn't overflow the modal)
//   - a secret-backed value the user retyped → masked ("•••••"), since the
//     server may store it as a managed secret and the diff is shoulder-
//     surfable
//   - a plain literal → the value, clipped to 60 chars
// maskDigest is a short, non-reversible fingerprint of a secret value,
// used only so the diff can tell "changed" from "unchanged" without
// rendering plaintext. FNV-1a — not cryptographic, and it doesn't need to
// be: it never leaves the browser and guards a UI comparison, not a
// security boundary. 6 hex chars is plenty to separate two values a human
// is looking at side by side.
function maskDigest(v: string): string {
  let h = 0x811c9dc5;
  for (let i = 0; i < v.length; i++) {
    h ^= v.charCodeAt(i);
    h = Math.imul(h, 0x01000193);
  }
  return (h >>> 0).toString(16).padStart(8, "0").slice(0, 6);
}

export function rowDiffLabel(r: Row): string {
  if (r.fromSecret) return "<secret>";
  const val = r.value ?? "";
  if (val.includes("${{")) {
    return val.length > 60 ? val.slice(0, 57) + "…" : val;
  }
  // Secret-backed values are never rendered in the diff, but the label
  // must still CHANGE when the value does — a constant "•••••" made every
  // rotation (a new API key pasted over an old one) diff as identical, so
  // the confirm dialog said "No effective changes detected" and dropped
  // the save. Blank means "untouched, keep stored value"; anything else
  // gets a stable digest of the content so two different secrets never
  // collide (same-length keys are exactly the rotation case) while the
  // plaintext still never reaches the DOM.
  if (r.secretBacked) return val ? `••••• (${maskDigest(val)})` : "•••••";
  if (val.length > 60) return val.slice(0, 57) + "…";
  return val;
}

// Valid POSIX-ish env-var name: starts with a letter or underscore,
// rest letter/digit/underscore. Required because k8s accepts the
// CR but the kubelet drops invalid names from the pod env silently
// — the user types "FOO BAR" and gets nothing on the pod.
export const ENV_NAME_RE = /^[A-Za-z_][A-Za-z0-9_]*$/;

// ENV_MASK_SENTINEL mirrors the server's envMaskSentinel — the value a
// non-admin (masked) session sees instead of real plaintext. The editor
// is read-only when masked, but cleanRows also refuses to write this
// literal back so it can never clobber a real value (defense in depth).
export const ENV_MASK_SENTINEL = "••••••••";

// literalToRef reverses the server-side service-ref resolution. When
// a value matches the cluster-local DNS shape we recognise, render it
// as the equivalent `${{ <svc>.<KEY> }}` token. The server will
// re-expand on save, so the round-trip is lossless.
//
// Patterns we recognise (URL first to avoid mis-classifying
// "http://host:port" as a HOST):
//   http://<svc-fqn>-<scope>.<ns>.svc.cluster.local:<port> → ${{ svc.URL }}
//   <svc-fqn>-<scope>.<ns>.svc.cluster.local               → ${{ svc.HOST }}
//
// The first DNS label is "<project>-<svc>-<envScope>" (the server
// resolves the ref against a concrete env, stamping its scope). We
// strip BOTH the "<project>-" prefix AND the trailing "-<scope>"
// segment to recover the short service name the user typed. Without
// the scope strip, "http://proj-api-production.kuso.svc.cluster.local"
// reverses to ${{ api-production.URL }} — corrupting the ref on a
// no-op read→save round-trip (the saved value then points at a
// non-existent service "api-production").
//
// knownScopes are the env scopes for this project (production, staging,
// preview-pr-7, ...) so we strip a real scope and never mistake a dash
// in the service name itself for a scope boundary.
export function literalToRef(value: string, project: string, knownScopes: string[] = []): string {
  if (!value) return value;
  // Only reverse what the server's own expansion produces: no explicit
  // port (URL refs always elide :80) and a "<project>-<svc>-<scope>"
  // label. Anything else (an explicit :9090, another project's or
  // namespace's service) is a real literal; turning it into a ref lost
  // the port/target on the next save.
  const looksResolved = (label: string) =>
    label.startsWith(project + "-") &&
    shortServiceFromLabel(label, project, knownScopes) !== stripProjectPrefix(label, project);
  const urlMatch = value.match(/^http:\/\/([a-z0-9-]+)\.[a-z0-9-]+\.svc\.cluster\.local$/);
  if (urlMatch && looksResolved(urlMatch[1])) {
    return `\${{ ${shortServiceFromLabel(urlMatch[1], project, knownScopes)}.URL }}`;
  }
  const hostMatch = value.match(/^([a-z0-9-]+)\.[a-z0-9-]+\.svc\.cluster\.local$/);
  if (hostMatch && looksResolved(hostMatch[1])) {
    return `\${{ ${shortServiceFromLabel(hostMatch[1], project, knownScopes)}.HOST }}`;
  }
  return value;
}

// shortServiceFromLabel recovers the short service name from a resolved
// DNS label "<project>-<svc>-<envScope>". Strips the project prefix, then
// a recognised trailing env-scope segment. Falls back to stripping a
// trailing "-production" when the scope list is unavailable (the dominant
// case — service refs resolve against production at SetEnv time).
export function shortServiceFromLabel(label: string, project: string, knownScopes: string[]): string {
  const name = stripProjectPrefix(label, project);
  const scopes = knownScopes.length ? knownScopes : ["production"];
  for (const scope of scopes) {
    const suffix = "-" + scope;
    // Only strip if there's a real service name left in front of it,
    // so a service literally named after a scope isn't emptied out.
    if (name.endsWith(suffix) && name.length > suffix.length) {
      return name.slice(0, name.length - suffix.length);
    }
  }
  return name;
}

// stripProjectPrefix returns the user-friendly short name from a
// project-prefixed kube name. KusoService CRs are named
// "<project>-<short>"; the editor + canvas display the short form.
export function stripProjectPrefix(fqn: string, project: string): string {
  const prefix = project + "-";
  if (fqn.startsWith(prefix)) return fqn.slice(prefix.length);
  return fqn;
}

// keptOutOfBulk marks rows the bulk textarea can't safely round-trip:
// opaque secret refs, unrevealed secret-backed rows, and addon/managed
// rows. A revealed addon/managed row holds real plaintext, and parsing it
// back as a plain literal loses the flag that stops save() from writing it
// as a service var that shadows the secret.
export function keptOutOfBulk(r: Row): boolean {
  return r.fromSecret || !!r.managed || !!r.addon || (r.secretBacked && r.value === "");
}

// Serialize plain (non-secret) rows to dotenv format. Secret-backed
// rows are emitted as a comment so the user sees them in the bulk
// view but can't accidentally rewrite them as plain values.
export function rowsToDotenv(rows: Row[]): string {
  return rows
    .map((r) => {
      // Opaque secret-ref rows (fromSecret) have no representable value in
      // the dotenv textarea — emit them as a comment so they're visible
      // but can't be rewritten as a plain literal. Secret-backed VALUE
      // rows (managed secrets / addon refs) whose plaintext isn't revealed
      // also can't round-trip through the textarea, so comment them too.
      if (keptOutOfBulk(r)) {
        return r.addon ? `# ${r.name}=<from addon ${r.addon}>` : `# ${r.name}=<from secret>`;
      }
      const v = r.value ?? "";
      // Quote when the value contains whitespace, =, or # so the
      // round-trip parse picks it back up unchanged. Newlines become
      // \n escapes — the parser is line-based, so a real newline
      // inside the quotes would truncate the value at the first line.
      const needsQuotes = /[\s#"=]/.test(v) || v === "";
      const escaped = v
        .replace(/\\/g, "\\\\")
        .replace(/"/g, '\\"')
        .replace(/\n/g, "\\n")
        .replace(/\r/g, "\\r");
      return needsQuotes ? `${r.name}="${escaped}"` : `${r.name}=${v}`;
    })
    .join("\n");
}

// Parse dotenv-ish text. Each non-empty, non-comment line is split on
// the first '=' into key/value. Surrounding double quotes are
// stripped and \" / \\ / \n / \r are unescaped. Anything that doesn't
// match a valid `KEY=value` pattern is silently dropped — the textarea
// is the user's pasteboard, not a strict parser.
export function dotenvToRows(text: string, prevRows: Row[]): Row[] {
  const out: Row[] = [];
  const lines = text.split(/\r?\n/);
  for (const raw of lines) {
    const line = raw.trim();
    if (!line || line.startsWith("#")) continue;
    const eq = line.indexOf("=");
    if (eq <= 0) continue;
    const name = line.slice(0, eq).trim();
    if (!/^[A-Za-z_][A-Za-z0-9_]*$/.test(name)) continue;
    let value = line.slice(eq + 1).trim();
    if (
      (value.startsWith('"') && value.endsWith('"')) ||
      (value.startsWith("'") && value.endsWith("'"))
    ) {
      // Single pass so an unescaped backslash can't merge with the
      // following char and be re-interpreted (`\\n` must stay `\` + `n`,
      // not become a newline). Unknown escapes pass through untouched.
      const unescape: Record<string, string> = { '"': '"', "\\": "\\", n: "\n", r: "\r" };
      value = value
        .slice(1, -1)
        .replace(/\\(.)/g, (m, c: string) => unescape[c] ?? m);
    }
    // A line naming a kept-out row is an explicit override: keep its
    // origin flags so the diff stays masked.
    const prev = prevRows.find((p) => p.name === name && keptOutOfBulk(p));
    out.push({
      id: rid(),
      name,
      value,
      fromSecret: false,
      secretBacked: prev ? prev.secretBacked : false,
      visible: false,
      managed: prev?.managed,
      addon: prev?.addon,
      origName: prev?.origName,
    });
  }
  // Re-attach the rows the textarea couldn't represent, untouched.
  for (const s of prevRows) {
    if (keptOutOfBulk(s) && !out.some((r) => r.name === s.name)) out.push(s);
  }
  return out;
}

// rowsShallowEqual is a cheap diff for the conflict detector — same
// length, same name/value/fromSecret tuple per row in order. Catches
// the common cases (added var, edited value, removed var) without
// pulling in lodash.isEqual.
export function rowsShallowEqual(a: Row[], b: Row[]): boolean {
  if (a.length !== b.length) return false;
  for (let i = 0; i < a.length; i++) {
    if (a[i].name !== b[i].name) return false;
    if (a[i].value !== b[i].value) return false;
    if (a[i].fromSecret !== b[i].fromSecret) return false;
    if (a[i].secretBacked !== b[i].secretBacked) return false;
  }
  return true;
}

// prefixGroups picks families of vars to collapse under one row, mapping each
// member name to its group prefix. A two-token prefix is tried first so
// STRIPE_PRICE_* groups without swallowing STRIPE_SECRET_KEY; the leftovers
// then try a one-token prefix. A family needs `min` members to collapse.
export function prefixGroups(names: readonly string[], min = 4): Map<string, string> {
  const out = new Map<string, string>();
  for (const depth of [2, 1]) {
    const members = new Map<string, string[]>();
    for (const n of names) {
      if (out.has(n)) continue;
      const parts = n.split("_");
      if (parts.length <= depth) continue;
      const prefix = parts.slice(0, depth).join("_");
      members.set(prefix, [...(members.get(prefix) ?? []), n]);
    }
    for (const [prefix, list] of members) {
      if (list.length >= min) for (const n of list) out.set(n, prefix);
    }
  }
  return out;
}

// envApplyFailureMessage explains a per-key save that stopped part-way:
// which keys already went live and which one failed, so the user isn't
// left guessing what the pod will see.
export function envApplyFailureMessage(applied: string[], failed: string, reason: string): string {
  const head = failed ? `Failed to save ${failed}: ${reason}` : `Failed to save env vars: ${reason}`;
  if (applied.length === 0) return `${head}. Nothing was changed.`;
  return `${head}. Already applied: ${applied.join(", ")}. Save again to retry the rest.`;
}

// rowUnchanged reports whether a row's write would be a no-op: the
// server-known row of the same name already holds this exact value.
// Re-sending such rows rewrote every var on every save, which re-ran
// server storage selection (moving legacy CR literals into the managed
// Secret), re-resolved refs and recorded a revision per key.
export function rowUnchanged(r: Row, baselineByName: ReadonlyMap<string, Row>): boolean {
  const b = baselineByName.get(r.name.trim());
  if (!b || b.fromSecret) return false;
  // Referencing the key the addon already injects under this name.
  if (b.addon && !b.value.startsWith("${{") && r.value.replace(/\s+/g, "") === `\${{${b.addon}.${b.name.trim()}}}`) return true;
  return b.value === r.value;
}
