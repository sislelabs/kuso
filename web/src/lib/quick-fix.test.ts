import { describe, expect, it } from "vitest";
import { databaseKindForVar, fixesForMissingVar, missingVarFromCrash, needsMigrations } from "./quick-fix";

describe("quick fixes", () => {
  it("maps connection variables to the database that provides them", () => {
    expect(databaseKindForVar("DATABASE_URL")).toBe("postgres");
    expect(databaseKindForVar("redis_url")).toBe("redis");
    expect(databaseKindForVar("STRIPE_KEY")).toBeNull();
  });

  it("offers Add Postgres when the project has none", () => {
    expect(fixesForMissingVar("DATABASE_URL", [], [])).toEqual([
      { kind: "add-database", varName: "DATABASE_URL", addonKind: "postgres", addonName: "postgres" },
      { kind: "set-value", varName: "DATABASE_URL" },
    ]);
  });

  it("picks a free name when 'postgres' is taken by something else", () => {
    const [fix] = fixesForMissingVar("DATABASE_URL", [{ name: "postgres", kind: "redis" }], []);
    expect(fix).toMatchObject({ kind: "add-database", addonName: "postgres-2" });
  });

  it("offers to connect an existing database instead of adding another", () => {
    const fixes = fixesForMissingVar("DATABASE_URL", [{ name: "db", kind: "postgres" }], []);
    expect(fixes[0]).toEqual({ kind: "connect-database", varName: "DATABASE_URL", addon: "db" });
  });

  it("only offers Set value when the database is already connected", () => {
    expect(fixesForMissingVar("DATABASE_URL", [{ name: "db", kind: "postgres" }], ["db"])).toEqual([
      { kind: "set-value", varName: "DATABASE_URL" },
    ]);
    expect(fixesForMissingVar("STRIPE_KEY", [], [])).toEqual([{ kind: "set-value", varName: "STRIPE_KEY" }]);
  });

  it("reads the missing variable from the summary or the log", () => {
    expect(missingVarFromCrash("Missing env var: REDIS_URL", [])).toBe("REDIS_URL");
    expect(missingVarFromCrash(undefined, ["starting", "DATABASE_URL not set — attach a postgres addon"])).toBe("DATABASE_URL");
    expect(missingVarFromCrash(undefined, ["Error: connect ECONNREFUSED"])).toBeNull();
  });

  it("spots a schema that was never migrated", () => {
    expect(needsMigrations(['error: relation "todo" does not exist'])).toBe(true);
    expect(needsMigrations(["listening on :8080"])).toBe(false);
  });
});
