SET LOCAL lock_timeout = '5s';
-- A balance can never go below zero. NOT VALID: every new write is checked, rows
-- that exist are not scanned. OP-07 in docs/OPERATOR_TODO.md validates them.
ALTER TABLE loyalty_profiles
  DROP CONSTRAINT IF EXISTS loyalty_profiles_points_nonnegative,
  ADD CONSTRAINT loyalty_profiles_points_nonnegative CHECK (points >= 0) NOT VALID;
-- The Idempotency-Key of POST /loyalty/redeem and a hash of its request. NULL for
-- every other ledger row. Metadata-only change; the previous binary never names
-- these columns.
ALTER TABLE loyalty_transactions
  ADD COLUMN IF NOT EXISTS idempotency_key text,
  ADD COLUMN IF NOT EXISTS idempotency_fingerprint text;
