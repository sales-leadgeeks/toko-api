SET LOCAL lock_timeout = '5s';
DROP INDEX IF EXISTS uq_newsletter_confirm_token;
ALTER TABLE newsletter_subscribers DROP CONSTRAINT IF EXISTS newsletter_subscribers_status_check;
-- The previous version knows no PENDING; these addresses never confirmed.
UPDATE newsletter_subscribers SET status = 'UNSUBSCRIBED' WHERE status = 'PENDING';
ALTER TABLE newsletter_subscribers ADD CONSTRAINT newsletter_subscribers_status_check
  CHECK (status IN ('SUBSCRIBED', 'UNSUBSCRIBED'));
ALTER TABLE newsletter_subscribers
  DROP COLUMN IF EXISTS unsubscribed_at,
  DROP COLUMN IF EXISTS confirmed_at,
  DROP COLUMN IF EXISTS confirm_expires_at,
  DROP COLUMN IF EXISTS confirm_token_hash,
  DROP COLUMN IF EXISTS locale;
ALTER TABLE users DROP COLUMN IF EXISTS locale;
