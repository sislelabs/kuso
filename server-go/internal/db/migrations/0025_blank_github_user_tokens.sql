-- 0025: forget the GitHub access tokens kept from sign-ins. Nothing reads them
-- and nothing writes them any more. A later release drops the column.
UPDATE "GithubUserLink" SET "accessToken" = NULL WHERE "accessToken" IS NOT NULL;
