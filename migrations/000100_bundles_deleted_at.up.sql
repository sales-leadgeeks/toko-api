SET LOCAL lock_timeout = '5s';
-- A deleted bundle stays as long as carts refer to it, so that the checkout can tell the
-- shopper that it no longer saves anything.
ALTER TABLE bundles ADD COLUMN IF NOT EXISTS deleted_at timestamptz;
