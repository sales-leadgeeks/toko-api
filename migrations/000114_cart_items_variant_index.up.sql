-- The cart lines of a variant, for the same reason as 000113.
-- After a failure drop the invalid index first:
--   DROP INDEX CONCURRENTLY IF EXISTS idx_cart_items_variant; migrate force 113; migrate up
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_cart_items_variant ON cart_items (variant_id) WHERE variant_id IS NOT NULL;
