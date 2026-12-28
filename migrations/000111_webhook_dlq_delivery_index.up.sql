-- The dead letters of a delivery: deleting an endpoint deletes all its deliveries, and each looks for them.
-- After a failure drop the invalid index first:
--   DROP INDEX CONCURRENTLY IF EXISTS idx_webhook_dlq_delivery; migrate force 110; migrate up
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_webhook_dlq_delivery ON webhook_dlq (delivery_id);
