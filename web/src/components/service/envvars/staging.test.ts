import { describe, expect, it } from "vitest";
import type { Row } from "@/components/service/envVarTransforms";
import { applyStagedEnv, isEmptyDraft, isRowStaged, rebaseRows, rowStageMarker, toStagedEnv } from "./staging";

const row = (name: string, value: string, extra: Partial<Row> = {}): Row => ({
  id: name,
  name,
  value,
  fromSecret: false,
  secretBacked: false,
  visible: true,
  origName: name,
  ...extra,
});

describe("rebaseRows", () => {
  it("takes in a newer read without turning it into edits", () => {
    const from = [row("A", "1"), row("B", "2"), row("C", "3"), row("D", "4")];
    const to = [row("A", "1"), row("B", "theirs"), row("D", "4"), row("NEW", "theirs")];
    const edited = [row("A", "mine"), row("B", "2"), row("C", "3"), row("X", "mine")];
    const rows = rebaseRows(from, to, edited);
    expect(rows.map((r) => `${r.name}=${r.value}`)).toEqual(["A=mine", "B=theirs", "X=mine", "NEW=theirs"]);
  });

  it("keeps an edit to a variable someone else removed", () => {
    expect(rebaseRows([row("A", "1")], [], [row("A", "mine")]).map((r) => r.value)).toEqual(["mine"]);
  });
});

describe("env staging", () => {
  it("round-trips a plan through the staged form", () => {
    const base = [row("A", "1"), row("B", "2"), row("SECRET_KEY", "", { secretBacked: true })];
    const staged = toStagedEnv({ valueWrites: [{ name: "A", value: "9" }, { name: "C", value: "3" }], deletes: ["B"], lost: [] }, base, [])!;
    expect(staged.set).toEqual([
      { name: "A", value: "9", before: "1", sensitive: false },
      { name: "C", value: "3", before: null, sensitive: false },
    ]);
    expect(staged.unset).toEqual([{ name: "B", before: "2", sensitive: false }]);
    const rows = applyStagedEnv(base, staged);
    expect(rows.map((r) => `${r.name}=${r.value}`)).toEqual(["A=9", "C=3", "SECRET_KEY="]);
  });

  it("keeps the value an edit was made against when the editor reopens on a newer one", () => {
    const prev = { set: [{ name: "A", value: "9", before: "1", sensitive: false }], unset: [{ name: "B", before: "2", sensitive: false }] };
    const now = [row("A", "changed"), row("B", "changed")];
    expect(toStagedEnv({ valueWrites: [{ name: "A", value: "9" }], deletes: ["B"], lost: [] }, now, [], prev)).toEqual(prev);
    expect(toStagedEnv({ valueWrites: [{ name: "A", value: "10" }], deletes: [], lost: [] }, now, [], prev)!.set[0]!.before).toBe("changed");
  });

  it("returns undefined for an empty plan", () => {
    expect(toStagedEnv({ valueWrites: [], deletes: [], lost: [] }, [], [])).toBeUndefined();
  });
});

describe("row stage markers", () => {
  const staged = { set: [{ name: "REVIEW_FLAG", value: "on", before: null, sensitive: false }], unset: [] };

  it("keeps a stored row marked staged while another row's error blocks staging", () => {
    const stored = isRowStaged(row("REVIEW_FLAG", "on", { origName: undefined }), staged);
    expect(stored).toBe(true);
    expect(rowStageMarker({ changed: true, staged: stored, blocked: true })).toBe("staged");
  });

  it("says an edit the error kept out of the store is not staged", () => {
    const stored = isRowStaged(row("REVIEW_FLAG", "off"), staged);
    expect(stored).toBe(false);
    expect(rowStageMarker({ changed: true, staged: stored, blocked: true })).toBe("not-staged");
    expect(rowStageMarker({ changed: true, staged: stored, blocked: false })).toBe("staged");
    expect(rowStageMarker({ changed: false, staged: false, blocked: true })).toBeNull();
  });

  it("treats a new value-less row as a draft, but not a deployed or staged one", () => {
    expect(isEmptyDraft(row("SHARED_TOKEN", "", { origName: undefined }), undefined)).toBe(true);
    expect(isEmptyDraft(row("", "", { origName: undefined }), undefined)).toBe(true);
    expect(isEmptyDraft(row("SHARED_TOKEN", "x", { origName: undefined }), undefined)).toBe(false);
    // Deployed rows (origName set) and blank values staged on purpose stay.
    expect(isEmptyDraft(row("SECRET_KEY", "", { secretBacked: true }), undefined)).toBe(false);
    const blank = { set: [{ name: "EMPTY_OK", value: "", before: null, sensitive: false }], unset: [] };
    expect(isEmptyDraft(row("EMPTY_OK", "", { origName: undefined }), blank)).toBe(false);
  });
});

it("keeps a lost secret staged and unset until it's typed again", () => {
  const staged = { set: [{ name: "DB_PASSWORD", value: "", before: null, sensitive: true, lost: true }], unset: [] };
  const rows = applyStagedEnv([], staged);
  expect(rows).toMatchObject([{ name: "DB_PASSWORD", value: "", lost: true }]);
  expect(toStagedEnv({ valueWrites: [], deletes: [], lost: ["DB_PASSWORD"] }, [], rows)).toEqual(staged);
});
