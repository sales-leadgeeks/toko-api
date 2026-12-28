SET LOCAL lock_timeout = '5s';
DROP TABLE IF EXISTS review_votes;
ALTER TABLE reviews DROP COLUMN IF EXISTS helpful_count;
