-- The reservations of a variant: deleting a product deletes all its variants, and each looks for them.
-- After a failure drop the invalid index first:
--   DROP INDEX CONCURRENTLY IF EXISTS idx_inventory_reservations_variant; migrate force 112; migrate up
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_inventory_reservations_variant ON inventory_reservations (variant_id);
