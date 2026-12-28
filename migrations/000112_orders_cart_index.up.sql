-- The order of a cart: deleting an account deletes all its carts, and each looks for it.
-- After a failure drop the invalid index first:
--   DROP INDEX CONCURRENTLY IF EXISTS idx_orders_cart; migrate force 111; migrate up
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_orders_cart ON orders (cart_id) WHERE cart_id IS NOT NULL;
