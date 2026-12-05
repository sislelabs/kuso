-- "small" is now the default pod size for new services, so it keeps the
-- 1Gi memory ceiling the old default (medium) had: a Node or Next.js app
-- must not get OOM-killed just because it was created after the upgrade.
-- Only the seeded row with its original values changes; a preset an admin
-- edited is left alone. Existing services carry their own resources and
-- don't change.
UPDATE "PodSize"
SET "memoryLimit" = '1Gi',
    "description" = CASE WHEN "description" = 'light apps and workers'
                         THEN 'default for most apps and workers' ELSE "description" END,
    "updatedAt" = CURRENT_TIMESTAMP
WHERE "id" = 'podsize-small' AND "name" = 'small'
  AND "cpuRequest" = '50m' AND "memoryRequest" = '128Mi'
  AND "cpuLimit" = '' AND "memoryLimit" = '512Mi';

UPDATE "PodSize"
SET "description" = 'busier web apps', "updatedAt" = CURRENT_TIMESTAMP
WHERE "id" = 'podsize-medium' AND "description" = 'default for most web apps';
