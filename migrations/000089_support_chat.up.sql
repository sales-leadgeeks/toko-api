SET LOCAL lock_timeout = '5s';
-- Until when each side has read a ticket. NULL: nothing read yet.
ALTER TABLE support_tickets
  ADD COLUMN IF NOT EXISTS customer_read_at timestamptz,
  ADD COLUMN IF NOT EXISTS staff_read_at timestamptz;
