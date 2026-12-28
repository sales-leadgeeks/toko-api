-- The list of all reviews of a store, newest first (GET /admin/reviews).
-- After a failure drop the invalid index first:
--   DROP INDEX CONCURRENTLY IF EXISTS idx_reviews_newest; migrate force 101; migrate up
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_reviews_newest ON reviews (tenant_id, created_at DESC, id);
