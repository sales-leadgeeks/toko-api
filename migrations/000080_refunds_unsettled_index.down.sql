-- Single statement on purpose: DROP INDEX CONCURRENTLY cannot run inside a
-- transaction block.
DROP INDEX CONCURRENTLY IF EXISTS idx_refunds_order_unsettled;
