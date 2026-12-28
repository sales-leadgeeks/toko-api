SET LOCAL lock_timeout = '5s';
-- One order per checkout attempt: the attempt's Idempotency-Key and a hash of its
-- payload are kept on the order. Both are NULL for orders placed without a key.
-- Nullable columns without a default are metadata-only, and the previous binary
-- never names them.
ALTER TABLE orders
  ADD COLUMN IF NOT EXISTS idempotency_key text,
  ADD COLUMN IF NOT EXISTS idempotency_fingerprint text;

-- Last number given out per UTC day (ORD-YYYYMMDD-NNN), so that checkouts at the
-- same moment get different numbers. The first checkout of a day creates its row.
CREATE TABLE IF NOT EXISTS order_number_counters (
  day date PRIMARY KEY,
  last_value bigint NOT NULL CHECK (last_value > 0)
);
