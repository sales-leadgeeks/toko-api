SET LOCAL lock_timeout = '5s';
-- Voucher usage lifecycle. A usage row is
--   USED      counted when an order was paid (every row that exists today),
--   RESERVED  held by an unpaid order,
--   RELEASED  given back because the order ended unpaid; it counts for nothing.
-- vouchers.used_count counts the RESERVED and USED rows.
--
-- Backward compatible: the default is a constant (no table rewrite), so the
-- previous binary keeps inserting USED rows without naming the column. RESERVED
-- rows are written only when VOUCHER_RESERVE_AT_CHECKOUT is on.
ALTER TABLE voucher_usages
  ADD COLUMN IF NOT EXISTS status text NOT NULL DEFAULT 'USED',
  ADD COLUMN IF NOT EXISTS released_at timestamptz;
-- NOT VALID: new writes are checked at once, existing rows are not scanned. They
-- all carry the default, so VALIDATE can run at any later time.
ALTER TABLE voucher_usages
  DROP CONSTRAINT IF EXISTS voucher_usages_status_check,
  ADD CONSTRAINT voucher_usages_status_check CHECK (status IN ('RESERVED', 'USED', 'RELEASED')) NOT VALID;
