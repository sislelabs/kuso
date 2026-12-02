-- Who is behind a change: a person, an API token or an agent session
-- (internal/actor). Audit rows and revisions record it so a session can be
-- listed and undone as a unit (kuso session list/show/undo).
--
-- ADD COLUMN with a constant default is a catalog-only change: no rewrite.
-- The partial indexes only cover rows that carry a session, so they start
-- empty.
ALTER TABLE "Audit" ADD COLUMN IF NOT EXISTS "actorKind" TEXT NOT NULL DEFAULT '';
ALTER TABLE "Audit" ADD COLUMN IF NOT EXISTS "tokenId" TEXT NOT NULL DEFAULT '';
ALTER TABLE "Audit" ADD COLUMN IF NOT EXISTS "agent" TEXT NOT NULL DEFAULT '';
ALTER TABLE "Audit" ADD COLUMN IF NOT EXISTS "session" TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS "Audit_session_idx" ON "Audit" ("session", "id")
    WHERE "session" <> '';

ALTER TABLE "Revision" ADD COLUMN IF NOT EXISTS "session" TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS "Revision_session_idx" ON "Revision" ("session", "createdAt")
    WHERE "session" <> '';
