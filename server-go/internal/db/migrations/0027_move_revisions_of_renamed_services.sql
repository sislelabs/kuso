-- 0027: a rename left the service's change history under its old name, where
-- no page shows it and nothing can undo it. Renames now take it along. Marking
-- the earlier ones unfinished has the history mover go through them once more,
-- oldest first, which is safe to repeat. A server older than this release
-- only moves the other tables again.
UPDATE "ServiceRename" SET "historyMoved" = false;
