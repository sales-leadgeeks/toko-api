SET LOCAL lock_timeout = '5s';
ALTER TABLE loyalty_transactions
  DROP COLUMN IF EXISTS idempotency_fingerprint,
  DROP COLUMN IF EXISTS idempotency_key;
ALTER TABLE loyalty_profiles DROP CONSTRAINT IF EXISTS loyalty_profiles_points_nonnegative;
