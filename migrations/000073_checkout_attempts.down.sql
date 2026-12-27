SET LOCAL lock_timeout = '5s';
DROP TABLE IF EXISTS order_number_counters;
ALTER TABLE orders
  DROP COLUMN IF EXISTS idempotency_fingerprint,
  DROP COLUMN IF EXISTS idempotency_key;
