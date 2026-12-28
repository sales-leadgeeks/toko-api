-- The refunds of an order: whether the money of a payment left the store is asked for every
-- order that staff list or send (ListReversedPayments, ListReversedOrders).
-- After a failure drop the invalid index first:
--   DROP INDEX CONCURRENTLY IF EXISTS idx_refunds_order; migrate force 106; migrate up
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_refunds_order ON refunds (order_id);
