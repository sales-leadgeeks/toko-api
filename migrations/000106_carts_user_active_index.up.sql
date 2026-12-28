-- The open cart of a customer among the ended ones, of which every merge leaves one
-- (GetActiveCartByUser).
-- After a failure drop the invalid index first:
--   DROP INDEX CONCURRENTLY IF EXISTS idx_carts_user_open; migrate force 105; migrate up
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_carts_user_open ON carts (user_id, tenant_id, expires_at) WHERE user_id IS NOT NULL;
