SET LOCAL lock_timeout = '5s';
-- The language of transactional mail.
ALTER TABLE users ADD COLUMN IF NOT EXISTS locale text NOT NULL DEFAULT 'id';
ALTER TABLE users DROP CONSTRAINT IF EXISTS users_locale_check;
ALTER TABLE users ADD CONSTRAINT users_locale_check CHECK (locale IN ('id', 'en')) NOT VALID;

-- Newsletter with confirmation: PENDING until the address confirmed. The token is
-- stored as a hash and used once.
ALTER TABLE newsletter_subscribers
  ADD COLUMN IF NOT EXISTS locale text NOT NULL DEFAULT 'id',
  ADD COLUMN IF NOT EXISTS confirm_token_hash text,
  ADD COLUMN IF NOT EXISTS confirm_expires_at timestamptz,
  ADD COLUMN IF NOT EXISTS confirmed_at timestamptz,
  ADD COLUMN IF NOT EXISTS unsubscribed_at timestamptz;
ALTER TABLE newsletter_subscribers DROP CONSTRAINT IF EXISTS newsletter_subscribers_status_check;
ALTER TABLE newsletter_subscribers ADD CONSTRAINT newsletter_subscribers_status_check
  CHECK (status IN ('PENDING', 'SUBSCRIBED', 'UNSUBSCRIBED')) NOT VALID;
CREATE UNIQUE INDEX IF NOT EXISTS uq_newsletter_confirm_token ON newsletter_subscribers (confirm_token_hash) WHERE confirm_token_hash IS NOT NULL;
