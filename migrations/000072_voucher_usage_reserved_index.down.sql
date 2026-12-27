-- Single statement on purpose: DROP INDEX CONCURRENTLY cannot run inside a
-- transaction block.
DROP INDEX CONCURRENTLY IF EXISTS idx_voucher_usages_reserved;
