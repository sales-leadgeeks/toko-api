-- Products by the time they became visible, for the alerts of saved searches (MatchNewProducts).
-- After a failure drop the invalid index first:
--   DROP INDEX CONCURRENTLY IF EXISTS idx_products_visible_since; migrate force 108; migrate up
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_products_visible_since ON products (tenant_id, (COALESCE(first_published_at, created_at)));
