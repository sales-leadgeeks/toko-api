SET LOCAL lock_timeout = '5s';
-- The previous schema has no RELEASED state: such rows count for nothing, so
-- they are removed instead of turning into used vouchers.
DELETE FROM voucher_usages WHERE status = 'RELEASED';
ALTER TABLE voucher_usages DROP CONSTRAINT IF EXISTS voucher_usages_status_check;
ALTER TABLE voucher_usages
  DROP COLUMN IF EXISTS released_at,
  DROP COLUMN IF EXISTS status;
