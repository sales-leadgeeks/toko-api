SET LOCAL lock_timeout = '5s';
DELETE FROM bundles WHERE deleted_at IS NOT NULL;
ALTER TABLE bundles DROP COLUMN IF EXISTS deleted_at;
