-- 0021: store invite tokens as their sha256, in the form db.inviteTokenHash
-- writes. Links already handed out keep working: redemption hashes the
-- token it is given. One-way, so going back to an older server breaks the
-- unredeemed links.
UPDATE "Invite"
   SET "token" = 'sha256:' || encode(sha256(convert_to("token", 'UTF8')), 'hex')
 WHERE "token" NOT LIKE 'sha256:%';
