import { describe, expect, it } from "vitest";
import type { KusoEnvVar } from "@/types/projects";
import { reconcileRaw, rowsToRaw } from "./envvars/rawEnv";
import {
  addonRefFromValueFrom,
  addonShortByConnSecret,
  buildTimePrefix,
  dotenvToRows,
  envApplyFailureMessage,
  literalToRef,
  prefixGroups,
  reservedEnvWarning,
  rowDiffLabel,
  rowsShallowEqual,
  rowsToDotenv,
  serviceRowVars,
  rowUnchanged,
  shortServiceFromLabel,
  stripProjectPrefix,
  toRow,
  type Row,
} from "./envVarTransforms";

// ---------------------------------------------------------------------------
// Fixtures
// ---------------------------------------------------------------------------

const PROJECT = "proj";
const SCOPES = ["production", "staging", "preview-pr-7"];

// One addon with a populated connectionSecret status, one fresh addon
// (no status yet — falls back to canonical "<fqn>-conn" naming).
const addons = [
  {
    metadata: { name: "proj-postgres" },
    status: { connectionSecret: "proj-postgres-conn" },
  },
  { metadata: { name: "proj-redis" } },
];
const addonByConn = addonShortByConnSecret(addons, PROJECT);

function displayRow(v: KusoEnvVar): Row {
  return toRow(v, PROJECT, addonByConn, SCOPES);
}

// saveShape mirrors what the editor's save path hands back to the
// server for a row (see EnvVarsEditor.cleanRows/applyPending):
//   - fromSecret rows are untouched → their original valueFrom is what
//     stays on the server (re-emitted verbatim via origValueFrom);
//   - everything else is a per-key {value} write of the DISPLAY string
//     (the server re-expands ${{ }} refs into secretKeyRefs / DNS).
function saveShape(r: Row): KusoEnvVar {
  if (r.fromSecret) return { name: r.name, valueFrom: r.origValueFrom };
  return { name: r.name, value: r.value };
}

// ---------------------------------------------------------------------------
// Round-trip: server shape → display form → server shape
// ---------------------------------------------------------------------------

describe("round-trip losslessness", () => {
  it("plain literals pass through unchanged", () => {
    const literals = [
      "hello",
      "0",
      "false",
      "postgres://u:p@host:5432/db?sslmode=disable",
      "  leading and trailing  ",
      "with\ttabs",
      "üñí©ödé 🚀 值",
      "line1\nline2\nline3", // multiline survives the ROWS path
      "contains ${{ not a real ref }}",
      "${{", // bare opener
      'quotes " and \' and \\ backslash',
      "https://external.example.com:8443/path", // https never reverses
      "svc.cluster.local", // DNS-ish but not the resolved shape
    ];
    for (const value of literals) {
      const row = displayRow({ name: "V", value });
      expect(row.fromSecret).toBe(false);
      expect(row.secretBacked).toBe(false);
      expect(saveShape(row)).toEqual({ name: "V", value });
    }
  });

  it("empty-string literal stays an empty editable row", () => {
    const row = displayRow({ name: "EMPTY", value: "" });
    expect(row.value).toBe("");
    expect(row.fromSecret).toBe(false);
    expect(row.secretBacked).toBe(false);
  });

  it("addon secretKeyRef renders as ${{ addon.KEY }} (status-backed secret name)", () => {
    const row = displayRow({
      name: "DATABASE_URL",
      valueFrom: {
        secretKeyRef: { name: "proj-postgres-conn", key: "DATABASE_URL" },
      },
    });
    expect(row.value).toBe("${{ postgres.DATABASE_URL }}");
    expect(row.fromSecret).toBe(false); // editable, not opaque
    expect(row.secretBacked).toBe(true); // eye/reveal affordance
    // The display string is exactly what the user typed originally, so
    // the server's re-expansion on save reproduces the same secretKeyRef.
    expect(saveShape(row)).toEqual({
      name: "DATABASE_URL",
      value: "${{ postgres.DATABASE_URL }}",
    });
  });

  it("addon secretKeyRef resolves via canonical <fqn>-conn fallback before status lands", () => {
    const row = displayRow({
      name: "REDIS_URL",
      valueFrom: { secretKeyRef: { name: "proj-redis-conn", key: "REDIS_URL" } },
    });
    expect(row.value).toBe("${{ redis.REDIS_URL }}");
  });

  it("unknown secretKeyRef (not an addon conn secret) passes through unmangled", () => {
    const vf = { secretKeyRef: { name: "my-manual-secret", key: "TOKEN" } };
    const row = displayRow({ name: "TOKEN", valueFrom: vf });
    expect(row.fromSecret).toBe(true);
    expect(row.secretBacked).toBe(true);
    // The exact valueFrom blob is stashed verbatim so save re-emits it.
    expect(row.origValueFrom).toBe(vf);
    expect(saveShape(row)).toEqual({ name: "TOKEN", valueFrom: vf });
  });

  it("non-secretKeyRef valueFrom (fieldRef etc.) passes through unmangled", () => {
    const vf = { fieldRef: { fieldPath: "status.podIP" } };
    const row = displayRow({ name: "POD_IP", valueFrom: vf });
    expect(row.fromSecret).toBe(true);
    expect(row.origValueFrom).toBe(vf);
    expect(saveShape(row)).toEqual({ name: "POD_IP", valueFrom: vf });
  });

  it("revealed opaque secret keeps its valueFrom, not the plaintext", () => {
    // A ?reveal=true read populates `value` alongside valueFrom for an
    // opaque ref; save must still re-emit the ref, never the plaintext.
    const vf = { secretKeyRef: { name: "my-manual-secret", key: "TOKEN" } };
    const row = displayRow({ name: "TOKEN", value: "s3cret", valueFrom: vf });
    expect(row.fromSecret).toBe(true);
    expect(row.value).toBe("s3cret"); // shown to the eye…
    expect(saveShape(row)).toEqual({ name: "TOKEN", valueFrom: vf }); // …not saved
  });

  it("managed-secret rows are editable secret-backed values", () => {
    const row = displayRow({ name: "API_KEY", source: "managed-secret" } as KusoEnvVar);
    expect(row.managed).toBe(true);
    expect(row.secretBacked).toBe(true);
    expect(row.fromSecret).toBe(false);
    expect(row.value).toBe("");
    expect(displayRow({ name: "GREETING", source: "managed-secret", plain: true } as KusoEnvVar).plain).toBe(true);
  });

  it("resolved service URL literal reverses to ${{ svc.URL }}", () => {
    const row = displayRow({
      name: "API_URL",
      value: "http://proj-api-production.kuso.svc.cluster.local",
    });
    expect(row.value).toBe("${{ api.URL }}");
    expect(saveShape(row)).toEqual({ name: "API_URL", value: "${{ api.URL }}" });
  });

  it("resolved service HOST literal reverses to ${{ svc.HOST }}", () => {
    const row = displayRow({
      name: "API_HOST",
      value: "proj-api-production.kuso.svc.cluster.local",
    });
    expect(row.value).toBe("${{ api.HOST }}");
  });

  it("resolved service PORT literal is indistinguishable from a number and passes through", () => {
    // ${{ svc.PORT }} resolves server-side to a bare port number; a bare
    // "3000" cannot be safely reversed, so it must stay a literal (the
    // server keeps treating it as a literal → still lossless).
    const row = displayRow({ name: "API_PORT", value: "3000" });
    expect(row.value).toBe("3000");
  });

  it("mixed list round-trips every form at once", () => {
    const server: KusoEnvVar[] = [
      { name: "PLAIN", value: "v1" },
      {
        name: "DB",
        valueFrom: { secretKeyRef: { name: "proj-postgres-conn", key: "URL" } },
      },
      { name: "API", value: "http://proj-api-production.kuso.svc.cluster.local" },
      { name: "OPAQUE", valueFrom: { secretKeyRef: { name: "vendor-secret", key: "K" } } },
      { name: "EMPTY", value: "" },
    ];
    const rows = server.map(displayRow);
    expect(rows.map((r) => r.value)).toEqual([
      "v1",
      "${{ postgres.URL }}",
      "${{ api.URL }}",
      "",
      "",
    ]);
    expect(rows.map(saveShape)).toEqual([
      { name: "PLAIN", value: "v1" },
      { name: "DB", value: "${{ postgres.URL }}" },
      { name: "API", value: "${{ api.URL }}" },
      { name: "OPAQUE", valueFrom: server[3].valueFrom },
      { name: "EMPTY", value: "" },
    ]);
  });
});

// ---------------------------------------------------------------------------
// literalToRef / scope stripping edge cases
// ---------------------------------------------------------------------------

describe("literalToRef", () => {
  it("strips a known non-production scope", () => {
    expect(
      literalToRef("http://proj-api-staging.kuso.svc.cluster.local", PROJECT, SCOPES)
    ).toBe("${{ api.URL }}");
  });

  it("strips multi-segment preview scopes", () => {
    expect(
      literalToRef("proj-api-preview-pr-7.kuso.svc.cluster.local", PROJECT, SCOPES)
    ).toBe("${{ api.HOST }}");
  });

  it("defaults to stripping -production when no scope list is available", () => {
    expect(
      literalToRef("http://proj-api-production.kuso.svc.cluster.local", PROJECT)
    ).toBe("${{ api.URL }}");
  });

  it("keeps a dash-bearing service name intact", () => {
    expect(
      literalToRef("proj-my-worker-production.kuso.svc.cluster.local", PROJECT, SCOPES)
    ).toBe("${{ my-worker.HOST }}");
  });

  it("does not empty out a service literally named after a scope", () => {
    // Service short name "production" → label "proj-production-production"
    // strips ONE scope segment and keeps the service name.
    expect(shortServiceFromLabel("proj-production-production", PROJECT, SCOPES)).toBe(
      "production"
    );
    // And a label that IS just "<project>-<scope>" keeps the scope as name.
    expect(shortServiceFromLabel("proj-production", PROJECT, SCOPES)).toBe("production");
  });

  it("ignores https, external hosts, and embedded matches", () => {
    for (const v of [
      "https://proj-api-production.kuso.svc.cluster.local:3000", // https not cluster-resolved
      "http://example.com",
      "prefix http://proj-api-production.kuso.svc.cluster.local:3000", // not anchored
      "proj-api-production.kuso.svc.cluster.local/path", // trailing path
    ]) {
      expect(literalToRef(v, PROJECT, SCOPES)).toBe(v);
    }
  });

  it("leaves the empty string alone", () => {
    expect(literalToRef("", PROJECT, SCOPES)).toBe("");
  });

  it("keeps literals the server would never have produced", () => {
    for (const v of [
      "http://proj-api-production.kuso.svc.cluster.local:9090",
      "foo.infra.svc.cluster.local",
      "http://other-api-production.kuso.svc.cluster.local",
    ]) {
      expect(literalToRef(v, PROJECT, SCOPES)).toBe(v);
    }
  });
});

describe("stripProjectPrefix", () => {
  it("strips only its own project prefix", () => {
    expect(stripProjectPrefix("proj-api", "proj")).toBe("api");
    expect(stripProjectPrefix("other-api", "proj")).toBe("other-api");
    expect(stripProjectPrefix("proj", "proj")).toBe("proj");
  });
});

// ---------------------------------------------------------------------------
// addon conn-secret indexing
// ---------------------------------------------------------------------------

describe("addonShortByConnSecret", () => {
  it("maps status secret and canonical fallback to the short name", () => {
    expect(addonByConn.get("proj-postgres-conn")).toBe("postgres");
    expect(addonByConn.get("proj-redis-conn")).toBe("redis");
  });

  it("keeps a foreign (unprefixed) addon name as-is", () => {
    const m = addonShortByConnSecret(
      [{ metadata: { name: "standalone" }, status: { connectionSecret: "standalone-conn" } }],
      PROJECT
    );
    expect(m.get("standalone-conn")).toBe("standalone");
  });
});

describe("addonRefFromValueFrom", () => {
  it("returns empty for missing/partial/unknown refs", () => {
    expect(addonRefFromValueFrom(undefined, addonByConn)).toBe("");
    expect(addonRefFromValueFrom({}, addonByConn)).toBe("");
    expect(addonRefFromValueFrom({ secretKeyRef: { name: "proj-postgres-conn" } }, addonByConn)).toBe("");
    expect(addonRefFromValueFrom({ secretKeyRef: { key: "URL" } }, addonByConn)).toBe("");
    expect(
      addonRefFromValueFrom({ secretKeyRef: { name: "not-an-addon", key: "URL" } }, addonByConn)
    ).toBe("");
  });
});

// ---------------------------------------------------------------------------
// dotenv bulk-mode round trip
// ---------------------------------------------------------------------------

function literalRow(name: string, value: string): Row {
  return { id: name, name, value, fromSecret: false, secretBacked: false, visible: false };
}

describe("dotenv round trip (bulk mode)", () => {
  it("single-line values round-trip through serialize → parse", () => {
    const rows = [
      literalRow("SIMPLE", "abc"),
      literalRow("WITH_SPACES", "a b c"),
      literalRow("WITH_EQ", "a=b=c"),
      literalRow("WITH_HASH", "not # a comment"),
      literalRow("WITH_QUOTES", 'say "hi"'),
      literalRow("WITH_BACKSLASH", "C:\\path\\to"),
      literalRow("UNICODE", "üñí©ödé🚀"),
      literalRow("EMPTY", ""),
      literalRow("REF", "${{ postgres.DATABASE_URL }}"),
    ];
    const parsed = dotenvToRows(rowsToDotenv(rows), []);
    expect(parsed.map((r) => [r.name, r.value])).toEqual(rows.map((r) => [r.name, r.value]));
  });

  // Multiline values must survive the bulk round trip: the emitter
  // writes them as \n escapes inside the quotes (the parser is
  // line-based, so a real newline inside a quoted value would truncate
  // it at the first line).
  it("multiline values survive the bulk round trip", () => {
    const rows = [literalRow("MULTI", "line1\nline2")];
    const parsed = dotenvToRows(rowsToDotenv(rows), []);
    expect(parsed).toHaveLength(1);
    expect(parsed[0].value).toBe("line1\nline2");
  });

  it("literal backslash-n text is not confused with a newline escape", () => {
    const rows = [literalRow("LITERAL", "not\\na newline"), literalRow("CRLF", "a\r\nb")];
    const parsed = dotenvToRows(rowsToDotenv(rows), []);
    expect(parsed.map((r) => r.value)).toEqual(["not\\na newline", "a\r\nb"]);
  });

  it("secret-backed rows are commented out and re-attached, never rewritten", () => {
    const secret: Row = {
      id: "s",
      name: "TOKEN",
      value: "",
      fromSecret: true,
      secretBacked: true,
      visible: false,
      origValueFrom: { secretKeyRef: { name: "vendor", key: "TOKEN" } },
    };
    const rows = [literalRow("PLAIN", "v"), secret];
    const text = rowsToDotenv(rows);
    expect(text).toContain("# TOKEN=<from secret>");
    const parsed = dotenvToRows(text, [secret]);
    // PLAIN parsed back as a literal; TOKEN re-attached as the SAME row.
    expect(parsed.find((r) => r.name === "PLAIN")?.value).toBe("v");
    expect(parsed.find((r) => r.name === "TOKEN")).toBe(secret);
  });

  // A revealed addon/managed row carries real plaintext. Bulk mode must
  // neither print it nor rebuild it as a plain literal: without the
  // addon/managed flag the save writes it back as a service var that
  // shadows the addon secret forever.
  it("keeps revealed addon and managed rows out of the text and untouched", () => {
    const addonRow = toRow(
      { name: "DATABASE_URL", value: "postgres://u:S3cretPass@db/app", source: "addon-secret", addon: "db" },
      PROJECT,
      new Map(),
      []
    );
    const managedRow = toRow(
      { name: "API_KEY", value: "sk_live_abc", source: "managed-secret" },
      PROJECT,
      new Map(),
      []
    );
    const rows = [literalRow("PLAIN", "v"), addonRow, managedRow];
    const text = rowsToDotenv(rows);
    expect(text).not.toContain("S3cretPass");
    expect(text).not.toContain("sk_live_abc");
    const parsed = dotenvToRows(text + "\nNEW=1", rows);
    expect(parsed.find((r) => r.name === "DATABASE_URL")).toBe(addonRow);
    expect(parsed.find((r) => r.name === "API_KEY")).toBe(managedRow);
    expect(parsed.find((r) => r.name === "NEW")?.value).toBe("1");
  });

  it("a bulk line that overrides an addon key stays secret-backed", () => {
    const addonRow = toRow(
      { name: "DATABASE_URL", value: "postgres://old", source: "addon-secret", addon: "db" },
      PROJECT,
      new Map(),
      []
    );
    const parsed = dotenvToRows("DATABASE_URL=postgres://new", [addonRow]);
    expect(parsed).toHaveLength(1);
    expect(parsed[0].value).toBe("postgres://new");
    expect(parsed[0].secretBacked).toBe(true);
    expect(parsed[0].addon).toBe("db");
    expect(rowDiffLabel(parsed[0])).not.toContain("postgres://new");
  });

  it("drops junk lines instead of inventing rows", () => {
    const parsed = dotenvToRows(
      ["# comment", "", "NOVALUE", "=nokey", "9BAD=x", "OK=fine"].join("\n"),
      []
    );
    expect(parsed.map((r) => [r.name, r.value])).toEqual([["OK", "fine"]]);
  });
});

// ---------------------------------------------------------------------------
// small helpers
// ---------------------------------------------------------------------------

describe("rowDiffLabel", () => {
  it("never leaks secret plaintext", () => {
    expect(
      rowDiffLabel({ ...literalRow("A", "irrelevant"), fromSecret: true })
    ).toBe("<secret>");
    const label = rowDiffLabel({
      ...literalRow("B", "retyped-plaintext"),
      secretBacked: true,
    });
    expect(label).not.toContain("retyped-plaintext");
    expect(label.startsWith("•••••")).toBe(true);
    // An untouched (blank) secret-backed row stays the bare placeholder —
    // that's what marks it "not being rewritten" in the diff.
    expect(
      rowDiffLabel({ ...literalRow("B", ""), secretBacked: true })
    ).toBe("•••••");
  });

  // Regression: rowDiffLabel used to return a CONSTANT "•••••" for every
  // secret-backed row, so rotating a key (pasting a new secret over an old
  // one) diffed as identical — the confirm dialog reported "No effective
  // changes detected" and silently dropped the save.
  it("distinguishes two different secret values", () => {
    const a = rowDiffLabel({ ...literalRow("K", "sk-old-key-value"), secretBacked: true });
    const b = rowDiffLabel({ ...literalRow("K", "sk-new-key-value"), secretBacked: true });
    expect(a).not.toBe(b);
    // Same length, different content — the exact rotation case a
    // length-based label would have missed.
    expect(a).not.toContain("sk-old");
    expect(b).not.toContain("sk-new");
  });

  it("shows refs verbatim and clips long values", () => {
    expect(rowDiffLabel(literalRow("C", "${{ postgres.URL }}"))).toBe("${{ postgres.URL }}");
    const long = "x".repeat(80);
    expect(rowDiffLabel(literalRow("D", long))).toBe("x".repeat(57) + "…");
    expect(rowDiffLabel(literalRow("E", "short"))).toBe("short");
  });
});

describe("reservedEnvWarning", () => {
  it("flags reserved names and passes normal ones", () => {
    expect(reservedEnvWarning("PORT")).toMatch(/PORT/);
    expect(reservedEnvWarning("HOSTNAME")).toMatch(/kubelet/);
    expect(reservedEnvWarning("KUBERNETES_SERVICE_HOST")).toMatch(/KUBERNETES_/);
    expect(reservedEnvWarning("DATABASE_URL")).toBe("");
    expect(reservedEnvWarning("")).toBe("");
  });
});

describe("rowsShallowEqual", () => {
  it("detects add/edit/remove and ignores UI-only fields", () => {
    const a = [literalRow("A", "1"), literalRow("B", "2")];
    expect(rowsShallowEqual(a, [literalRow("A", "1"), literalRow("B", "2")])).toBe(true);
    expect(rowsShallowEqual(a, [literalRow("A", "1")])).toBe(false);
    expect(rowsShallowEqual(a, [literalRow("A", "1"), literalRow("B", "changed")])).toBe(false);
    // visible/id differences don't count
    const b = a.map((r) => ({ ...r, id: r.id + "x", visible: true }));
    expect(rowsShallowEqual(a, b)).toBe(true);
  });
});

// Addon-supplied keys (DATABASE_URL, POSTGRES_*, S3 creds) reach the pod via
// an <addon>-conn envFrom mount with no spec.envVars entry, so they used to
// be absent from the editor entirely — users looked for DATABASE_URL and
// found nothing. They must render as ordinary editable rows, labelled with
// their origin, never as locked fromSecret refs.
describe("toRow addon-secret rows", () => {
  it("renders an addon key as an editable, labelled row", () => {
    const row = toRow(
      { name: "DATABASE_URL", value: "postgres://real", source: "addon-secret", addon: "db" },
      "proj",
      new Map(),
      []
    );
    expect(row.name).toBe("DATABASE_URL");
    expect(row.value).toBe("postgres://real");
    expect(row.addon).toBe("db");
    // Editable: NOT an opaque ref. secretBacked only drives masking.
    expect(row.fromSecret).toBe(false);
    expect(row.secretBacked).toBe(true);
    expect(row.visible).toBe(false);
  });

  it("keeps the value blank when the server didn't reveal it", () => {
    const row = toRow(
      { name: "POSTGRES_PASSWORD", source: "addon-secret", addon: "db" },
      "proj",
      new Map(),
      []
    );
    expect(row.value).toBe("");
    expect(row.fromSecret).toBe(false);
  });
});

describe("buildTimePrefix", () => {
  it("flags framework-inlined public vars", () => {
    expect(buildTimePrefix("NEXT_PUBLIC_API_URL")).toBe("NEXT_PUBLIC_");
    expect(buildTimePrefix("VITE_API_URL")).toBe("VITE_");
    expect(buildTimePrefix("REACT_APP_KEY")).toBe("REACT_APP_");
  });

  it("prefers the specific prefix over the generic PUBLIC_", () => {
    expect(buildTimePrefix("NUXT_PUBLIC_SITE")).toBe("NUXT_PUBLIC_");
    expect(buildTimePrefix("PUBLIC_SITE")).toBe("PUBLIC_");
  });

  it("ignores runtime vars and a bare prefix", () => {
    expect(buildTimePrefix("DATABASE_URL")).toBe("");
    expect(buildTimePrefix("API_PUBLIC_KEY")).toBe("");
    expect(buildTimePrefix("VITE_")).toBe("");
  });
});

describe("prefixGroups", () => {
  const names = [
    "BETTER_AUTH_SECRET", "BETTER_AUTH_URL", "DATABASE_URL",
    "POOLER_HOST", "POOLER_PORT", "POOLER_URL",
    "POSTGRES_DB", "POSTGRES_HOST", "POSTGRES_PASSWORD", "POSTGRES_PORT", "POSTGRES_USER",
    "STRIPE_PRICE_BASIC_T1", "STRIPE_PRICE_BASIC_T2", "STRIPE_PRICE_BASIC_T3",
    "STRIPE_PRICE_PLUS_T1", "STRIPE_PRICE_PLUS_T2",
    "STRIPE_PUBLISHABLE_KEY", "STRIPE_SECRET_KEY", "STRIPE_WEBHOOK_SECRET",
  ];

  it("groups the most specific shared prefix with enough members", () => {
    const g = prefixGroups(names);
    expect(g.get("STRIPE_PRICE_PLUS_T1")).toBe("STRIPE_PRICE");
    expect(g.get("POSTGRES_USER")).toBe("POSTGRES");
  });

  it("leaves small families and the remainder of a split family alone", () => {
    const g = prefixGroups(names);
    for (const n of ["POOLER_URL", "STRIPE_SECRET_KEY", "BETTER_AUTH_URL", "DATABASE_URL"]) {
      expect(g.has(n)).toBe(false);
    }
  });
});

describe("toRow addon ref reveal", () => {
  it("keeps the ref as the editable value and the plaintext as resolved", () => {
    const conn = new Map([["p-db-conn", "db"]]);
    const r = toRow(
      {
        name: "DATABASE_URL",
        value: "postgres://real",
        valueFrom: { secretKeyRef: { name: "p-db-conn", key: "DATABASE_URL" } },
      },
      "p",
      conn,
    );
    expect(r.value).toBe("${{ db.DATABASE_URL }}");
    expect(r.resolved).toBe("postgres://real");
  });
});

describe("rowUnchanged", () => {
  const row = (name: string, value: string, extra: Partial<Row> = {}): Row => ({
    id: name,
    name,
    value,
    fromSecret: false,
    visible: false,
    secretBacked: false,
    ...extra,
  });
  const baseline = new Map<string, Row>([
    ["PLAIN", row("PLAIN", "1")],
    ["REF", row("REF", "${{ api.URL }}")],
    ["OPAQUE", row("OPAQUE", "", { fromSecret: true })],
  ]);

  it("skips untouched literals and refs", () => {
    expect(rowUnchanged(row("PLAIN", "1"), baseline)).toBe(true);
    expect(rowUnchanged(row("REF", "${{ api.URL }}"), baseline)).toBe(true);
  });

  it("writes edited, new and opaque-replacing rows", () => {
    expect(rowUnchanged(row("PLAIN", "2"), baseline)).toBe(false);
    expect(rowUnchanged(row("NEW", "1"), baseline)).toBe(false);
    expect(rowUnchanged(row("OPAQUE", ""), baseline)).toBe(false);
  });
});

describe("envApplyFailureMessage", () => {
  it("names the failed key and the keys that already went live", () => {
    const msg = envApplyFailureMessage(["A", "B"], "C", "boom");
    expect(msg).toContain("Failed to save C: boom");
    expect(msg).toContain("Already applied: A, B");
  });

  it("says nothing changed when the first write failed", () => {
    expect(envApplyFailureMessage([], "A", "boom")).toContain("Nothing was changed");
  });
});

describe("a reference to an addon that isn't there", () => {
  const stored = { name: "REF", valueFrom: { secretKeyRef: { name: "proj-nope-conn", key: "URL" } } };

  it("reads back as what was typed, so a deployed row is no longer staged", () => {
    const row = toRow(stored, "proj", new Map());
    expect(row).toMatchObject({ value: "${{ nope.URL }}", fromSecret: false });
    expect(rowUnchanged({ ...row, value: "${{ nope.URL }}" }, new Map([["REF", row]]))).toBe(true);
  });

  it("leaves other secrets opaque", () => {
    expect(toRow({ name: "K", valueFrom: { secretKeyRef: { name: "elsewhere", key: "K" } } }, "proj", new Map()).fromSecret).toBe(true);
  });
});

describe("rowUnchanged with an addon key", () => {
  it("treats a reference to the key the addon already injects as no change", () => {
    const base = toRow({ name: "DATABASE_URL", value: "postgres://x", source: "addon-secret", addon: "db" }, "proj", new Map());
    const by = new Map([["DATABASE_URL", base]]);
    expect(rowUnchanged({ ...base, value: "${{ db.DATABASE_URL }}" }, by)).toBe(true);
    expect(rowUnchanged({ ...base, value: "${{ other.DATABASE_URL }}" }, by)).toBe(false);
  });
});

describe("rows read as one environment", () => {
  const conns = new Map([
    ["shop-db-conn", "db"],
    ["shop-db-staging-conn", "db-staging"],
  ]);

  it("shows the environment's value and addon, and keeps the shared form for edits", () => {
    const ref = toRow(
      {
        name: "DIRECT_URL",
        value: "postgres://shop-db-staging/x",
        valueFrom: { secretKeyRef: { name: "shop-db-conn", key: "DIRECT_URL" } },
        envRef: "db-staging.DIRECT_URL",
      },
      "shop",
      conns,
    );
    expect(ref).toMatchObject({ value: "${{ db.DIRECT_URL }}", envRef: "db-staging.DIRECT_URL", resolved: "postgres://shop-db-staging/x" });
    const addon = toRow({ name: "DATABASE_URL", value: "postgres://shop-db-staging/x", source: "addon-secret", addon: "db-staging" }, "shop", conns);
    expect(addon).toMatchObject({ addon: "db-staging", value: "postgres://shop-db-staging/x" });
    const host = toRow({ name: "SITE", value: "https://shop.example.com", envValue: "https://staging.example.com" }, "shop", conns);
    expect(host).toMatchObject({ value: "https://shop.example.com", resolved: "https://staging.example.com" });
  });

  it("never writes back or exports a shared value this environment doesn't read", () => {
    const row = toRow({ name: "TOKEN", envOnly: true }, "shop", conns);
    expect(row).toMatchObject({ envOnly: true, value: "", secretBacked: true });
    expect(rowUnchanged(row, new Map([["TOKEN", row]]))).toBe(true);
    const raw = rowsToRaw([row]);
    expect(raw).toContain("# TOKEN=");
    expect(reconcileRaw(raw, [row]).rows).toEqual([row]);
  });
});

describe("serviceRowVars", () => {
  // A production-only variable rendered twice: once as an "overridden"
  // service row (the service has no such value) and once as its own
  // "production only" row.
  it("leaves out names only the environment sets", () => {
    const vars: KusoEnvVar[] = [
      { name: "PINNED", value: "shared", envOnly: true },
      { name: "LOG_LEVEL", value: "debug", envOnly: true, noServiceValue: true },
      { name: "ONLY", value: "s", source: "env-secret", envOnly: true, noServiceValue: true },
      { name: "SHARED", value: "all" },
    ];
    expect(serviceRowVars(vars).map((v) => v.name)).toEqual(["PINNED", "SHARED"]);
  });
  // An env group's copy: its own vars are service rows, an override set
  // only on the copy's environment is not.
  it("keeps an env group copy's own variables", () => {
    const vars: KusoEnvVar[] = [
      { name: "GREETING", value: "", source: "managed-secret" },
      { name: "FEATURE_X", value: "on", envOnly: true, noServiceValue: true },
    ];
    expect(serviceRowVars(vars).map((v) => v.name)).toEqual(["GREETING"]);
  });
});
