SET LOCAL lock_timeout = '5s';
ALTER TABLE payments DROP COLUMN IF EXISTS provider_reference;
