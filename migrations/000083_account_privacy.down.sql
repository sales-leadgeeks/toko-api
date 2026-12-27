SET LOCAL lock_timeout = '5s';
DROP TABLE IF EXISTS privacy_preference_changes;
-- The three columns stay nullable: rows of deleted accounts have no user, and the
-- previous version reads them without a change.
