SET LOCAL lock_timeout = '5s';
ALTER TABLE support_tickets DROP COLUMN IF EXISTS staff_read_at, DROP COLUMN IF EXISTS customer_read_at;
