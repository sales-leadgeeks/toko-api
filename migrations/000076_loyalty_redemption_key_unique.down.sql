-- Single statement on purpose: DROP INDEX CONCURRENTLY cannot run inside a
-- transaction block.
DROP INDEX CONCURRENTLY IF EXISTS uq_loyalty_transactions_user_idempotency_key;
