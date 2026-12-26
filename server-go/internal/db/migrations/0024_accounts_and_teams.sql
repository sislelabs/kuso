-- First of three steps to a new layout for logins, roles, teams and API
-- tokens. This release only fills the new tables: triggers copy every write
-- to the old ones, and nothing reads the copies yet. The server keeps using
-- "User", "UserGroup", "Role", "Permission" and "Token", so a roll back to
-- the previous release needs nothing. The next release reads the new tables,
-- and the one after it drops the old ones.
--
-- Function bodies are quoted strings, not dollar-quoted: splitSQL doesn't
-- know dollar quotes. Everything can run again, because restoring an older
-- dump leaves the new tables behind with this migration pending.
CREATE TABLE IF NOT EXISTS "CustomRole" (
    "id"          TEXT PRIMARY KEY,
    "name"        TEXT NOT NULL UNIQUE,
    "description" TEXT NOT NULL DEFAULT '',
    "permissions" TEXT[] NOT NULL DEFAULT '{}',
    "createdAt"   TIMESTAMPTZ NOT NULL DEFAULT now(),
    "updatedAt"   TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE TABLE IF NOT EXISTS "Account" (
    "id"           TEXT PRIMARY KEY,
    "username"     TEXT NOT NULL UNIQUE,
    "email"        TEXT NOT NULL UNIQUE,
    "passwordHash" TEXT NOT NULL,
    "profile"      JSONB NOT NULL DEFAULT '{}',
    "instanceRole" TEXT,
    "customRoleId" TEXT REFERENCES "CustomRole" ("id") ON DELETE SET NULL,
    "disabledAt"   TIMESTAMPTZ,
    "lastSeenAt"   TIMESTAMPTZ,
    "lastSeenIp"   TEXT,
    "createdAt"    TIMESTAMPTZ NOT NULL DEFAULT now(),
    "updatedAt"    TIMESTAMPTZ NOT NULL DEFAULT now()
);
-- An OAuth sign-in: who the provider says the account is.
CREATE TABLE IF NOT EXISTS "AccountIdentity" (
    "provider"  TEXT NOT NULL,
    "subject"   TEXT NOT NULL,
    "accountId" TEXT NOT NULL REFERENCES "Account" ("id") ON DELETE CASCADE,
    PRIMARY KEY ("provider", "subject")
);
CREATE INDEX IF NOT EXISTS "AccountIdentity_account_idx" ON "AccountIdentity" ("accountId");
-- "UserGroup"."projectMemberships" is left out: "ProjectGrant" replaced it and
-- it grants nothing.
CREATE TABLE IF NOT EXISTS "Team" (
    "id"           TEXT PRIMARY KEY,
    "name"         TEXT NOT NULL UNIQUE,
    "description"  TEXT NOT NULL DEFAULT '',
    "instanceRole" TEXT NOT NULL DEFAULT '',
    "createdAt"    TIMESTAMPTZ NOT NULL DEFAULT now(),
    "updatedAt"    TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE TABLE IF NOT EXISTS "TeamMember" (
    "accountId" TEXT NOT NULL REFERENCES "Account" ("id") ON DELETE CASCADE,
    "teamId"    TEXT NOT NULL REFERENCES "Team" ("id") ON DELETE CASCADE,
    PRIMARY KEY ("accountId", "teamId")
);
CREATE INDEX IF NOT EXISTS "TeamMember_team_idx" ON "TeamMember" ("teamId");
-- "id" is the token's jti. The token itself is never stored.
CREATE TABLE IF NOT EXISTS "ApiToken" (
    "id"         TEXT PRIMARY KEY,
    "accountId"  TEXT NOT NULL REFERENCES "Account" ("id") ON DELETE CASCADE,
    "label"      TEXT NOT NULL DEFAULT '',
    "scope"      TEXT NOT NULL DEFAULT '',
    "active"     BOOLEAN NOT NULL DEFAULT true,
    "expiresAt"  TIMESTAMPTZ NOT NULL,
    "lastUsedAt" TIMESTAMPTZ,
    "lastUsedIp" TEXT,
    "createdAt"  TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS "ApiToken_account_idx" ON "ApiToken" ("accountId");

DELETE FROM "Account";
DELETE FROM "Team";
DELETE FROM "CustomRole";

CREATE OR REPLACE FUNCTION kuso_copy_role() RETURNS trigger LANGUAGE plpgsql AS '
BEGIN
    IF TG_OP = ''DELETE'' THEN
        DELETE FROM "CustomRole" WHERE "id" = OLD."id";
        RETURN NULL;
    END IF;
    INSERT INTO "CustomRole" ("id", "name", "description", "createdAt", "updatedAt")
    VALUES (NEW."id", NEW."name", COALESCE(NEW."description", ''''), NEW."createdAt", NEW."updatedAt")
    ON CONFLICT ("id") DO UPDATE SET "name" = excluded."name", "description" = excluded."description",
        "createdAt" = excluded."createdAt", "updatedAt" = excluded."updatedAt";
    RETURN NULL;
END';

-- The row lock comes first, so that of two writers on one role the second
-- counts the permissions the first one committed.
CREATE OR REPLACE FUNCTION kuso_copy_role_permissions() RETURNS trigger LANGUAGE plpgsql AS '
DECLARE
    role_id TEXT := CASE WHEN TG_OP = ''DELETE'' THEN OLD."B" ELSE NEW."B" END;
BEGIN
    PERFORM 1 FROM "CustomRole" WHERE "id" = role_id FOR UPDATE;
    UPDATE "CustomRole" SET "permissions" = ARRAY(
        SELECT DISTINCT p."resource" || '':'' || p."action"
        FROM "_PermissionToRole" l JOIN "Permission" p ON p."id" = l."A"
        WHERE l."B" = role_id ORDER BY 1)
    WHERE "id" = role_id;
    RETURN NULL;
END';

CREATE OR REPLACE FUNCTION kuso_copy_account() RETURNS trigger LANGUAGE plpgsql AS '
BEGIN
    IF TG_OP = ''DELETE'' THEN
        DELETE FROM "Account" WHERE "id" = OLD."id";
        RETURN NULL;
    END IF;
    INSERT INTO "Account" AS a ("id", "username", "email", "passwordHash", "profile", "instanceRole", "customRoleId",
        "disabledAt", "lastSeenAt", "lastSeenIp", "createdAt", "updatedAt")
    VALUES (NEW."id", NEW."username", NEW."email", NEW."password",
        jsonb_strip_nulls(jsonb_build_object(''firstName'', NEW."firstName", ''lastName'', NEW."lastName", ''avatar'', NEW."image")),
        NEW."instanceRole", NEW."roleId", CASE WHEN NOT NEW."isActive" THEN now() END,
        NEW."lastLogin", NEW."lastIp", NEW."createdAt", NEW."updatedAt")
    ON CONFLICT ("id") DO UPDATE SET "username" = excluded."username", "email" = excluded."email",
        "passwordHash" = excluded."passwordHash", "profile" = excluded."profile",
        "instanceRole" = excluded."instanceRole", "customRoleId" = excluded."customRoleId",
        "disabledAt" = CASE WHEN excluded."disabledAt" IS NOT NULL THEN COALESCE(a."disabledAt", excluded."disabledAt") END,
        "lastSeenAt" = excluded."lastSeenAt", "lastSeenIp" = excluded."lastSeenIp",
        "createdAt" = excluded."createdAt", "updatedAt" = excluded."updatedAt";
    IF TG_OP = ''INSERT'' OR (OLD."provider", OLD."providerId") IS DISTINCT FROM (NEW."provider", NEW."providerId") THEN
        DELETE FROM "AccountIdentity" WHERE "accountId" = NEW."id";
        INSERT INTO "AccountIdentity" ("provider", "subject", "accountId")
        SELECT NEW."provider", NEW."providerId", NEW."id"
        WHERE NEW."provider" <> '''' AND NEW."providerId" <> '''';
    END IF;
    RETURN NULL;
END';

CREATE OR REPLACE FUNCTION kuso_copy_team() RETURNS trigger LANGUAGE plpgsql AS '
BEGIN
    IF TG_OP = ''DELETE'' THEN
        DELETE FROM "Team" WHERE "id" = OLD."id";
        RETURN NULL;
    END IF;
    INSERT INTO "Team" ("id", "name", "description", "instanceRole", "createdAt", "updatedAt")
    VALUES (NEW."id", NEW."name", COALESCE(NEW."description", ''''), NEW."instanceRole", NEW."createdAt", NEW."updatedAt")
    ON CONFLICT ("id") DO UPDATE SET "name" = excluded."name", "description" = excluded."description",
        "instanceRole" = excluded."instanceRole", "createdAt" = excluded."createdAt", "updatedAt" = excluded."updatedAt";
    RETURN NULL;
END';

CREATE OR REPLACE FUNCTION kuso_copy_team_member() RETURNS trigger LANGUAGE plpgsql AS '
BEGIN
    IF TG_OP <> ''INSERT'' THEN
        DELETE FROM "TeamMember" WHERE "accountId" = OLD."A" AND "teamId" = OLD."B";
    END IF;
    IF TG_OP <> ''DELETE'' THEN
        INSERT INTO "TeamMember" ("accountId", "teamId") VALUES (NEW."A", NEW."B") ON CONFLICT DO NOTHING;
    END IF;
    RETURN NULL;
END';

CREATE OR REPLACE FUNCTION kuso_copy_api_token() RETURNS trigger LANGUAGE plpgsql AS '
BEGIN
    IF TG_OP = ''DELETE'' THEN
        DELETE FROM "ApiToken" WHERE "id" = OLD."id";
        RETURN NULL;
    END IF;
    INSERT INTO "ApiToken" ("id", "accountId", "label", "scope", "active", "expiresAt", "lastUsedAt", "lastUsedIp", "createdAt")
    VALUES (NEW."id", NEW."userId", COALESCE(NEW."name", ''''), NEW."scope", NEW."isActive", NEW."expiresAt",
        NEW."lastUsed", NEW."lastIp", NEW."createdAt")
    ON CONFLICT ("id") DO UPDATE SET "accountId" = excluded."accountId", "label" = excluded."label",
        "scope" = excluded."scope", "active" = excluded."active", "expiresAt" = excluded."expiresAt",
        "lastUsedAt" = excluded."lastUsedAt", "lastUsedIp" = excluded."lastUsedIp", "createdAt" = excluded."createdAt";
    RETURN NULL;
END';

-- Row triggers don't see TRUNCATE. The argument is the copy to empty.
CREATE OR REPLACE FUNCTION kuso_copy_truncate() RETURNS trigger LANGUAGE plpgsql AS '
BEGIN
    EXECUTE format(''DELETE FROM %I'', TG_ARGV[0]);
    RETURN NULL;
END';

DROP TRIGGER IF EXISTS kuso_copy ON "Role";
CREATE TRIGGER kuso_copy AFTER INSERT OR UPDATE OR DELETE ON "Role"
    FOR EACH ROW EXECUTE FUNCTION kuso_copy_role();
DROP TRIGGER IF EXISTS kuso_copy ON "_PermissionToRole";
CREATE TRIGGER kuso_copy AFTER INSERT OR UPDATE OR DELETE ON "_PermissionToRole"
    FOR EACH ROW EXECUTE FUNCTION kuso_copy_role_permissions();
DROP TRIGGER IF EXISTS kuso_copy ON "User";
CREATE TRIGGER kuso_copy AFTER INSERT OR UPDATE OR DELETE ON "User"
    FOR EACH ROW EXECUTE FUNCTION kuso_copy_account();
DROP TRIGGER IF EXISTS kuso_copy ON "UserGroup";
CREATE TRIGGER kuso_copy AFTER INSERT OR UPDATE OR DELETE ON "UserGroup"
    FOR EACH ROW EXECUTE FUNCTION kuso_copy_team();
DROP TRIGGER IF EXISTS kuso_copy ON "_UserToUserGroup";
CREATE TRIGGER kuso_copy AFTER INSERT OR UPDATE OR DELETE ON "_UserToUserGroup"
    FOR EACH ROW EXECUTE FUNCTION kuso_copy_team_member();
DROP TRIGGER IF EXISTS kuso_copy ON "Token";
CREATE TRIGGER kuso_copy AFTER INSERT OR UPDATE OR DELETE ON "Token"
    FOR EACH ROW EXECUTE FUNCTION kuso_copy_api_token();

DROP TRIGGER IF EXISTS kuso_copy_truncate ON "Role";
CREATE TRIGGER kuso_copy_truncate AFTER TRUNCATE ON "Role"
    FOR EACH STATEMENT EXECUTE FUNCTION kuso_copy_truncate('CustomRole');
DROP TRIGGER IF EXISTS kuso_copy_truncate ON "User";
CREATE TRIGGER kuso_copy_truncate AFTER TRUNCATE ON "User"
    FOR EACH STATEMENT EXECUTE FUNCTION kuso_copy_truncate('Account');
DROP TRIGGER IF EXISTS kuso_copy_truncate ON "UserGroup";
CREATE TRIGGER kuso_copy_truncate AFTER TRUNCATE ON "UserGroup"
    FOR EACH STATEMENT EXECUTE FUNCTION kuso_copy_truncate('Team');
DROP TRIGGER IF EXISTS kuso_copy_truncate ON "_UserToUserGroup";
CREATE TRIGGER kuso_copy_truncate AFTER TRUNCATE ON "_UserToUserGroup"
    FOR EACH STATEMENT EXECUTE FUNCTION kuso_copy_truncate('TeamMember');
DROP TRIGGER IF EXISTS kuso_copy_truncate ON "Token";
CREATE TRIGGER kuso_copy_truncate AFTER TRUNCATE ON "Token"
    FOR EACH STATEMENT EXECUTE FUNCTION kuso_copy_truncate('ApiToken');

-- Copy what is already there through the triggers. Roles and users come
-- before what refers to them.
UPDATE "Role" SET "id" = "id";
UPDATE "_PermissionToRole" SET "A" = "A";
UPDATE "User" SET "id" = "id";
INSERT INTO "AccountIdentity" ("provider", "subject", "accountId")
SELECT "provider", "providerId", "id" FROM "User" WHERE "provider" <> '' AND "providerId" <> ''
ON CONFLICT DO NOTHING;
UPDATE "UserGroup" SET "id" = "id";
UPDATE "_UserToUserGroup" SET "A" = "A";
UPDATE "Token" SET "id" = "id";
