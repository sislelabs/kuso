-- 0026: store preview reviewer tokens as their sha256, the way 0021 did for
-- invites. Links already on a pull request keep working. One-way: a server
-- older than this release can't open them.
UPDATE "PreviewReview"
   SET "token" = 'sha256:' || encode(sha256(convert_to("token", 'UTF8')), 'hex')
 WHERE "token" NOT LIKE 'sha256:%';
