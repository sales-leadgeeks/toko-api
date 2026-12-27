-- Single statement on purpose: DROP INDEX CONCURRENTLY cannot run inside a
-- transaction block.
DROP INDEX CONCURRENTLY IF EXISTS uq_orders_tenant_user_idempotency_key;
