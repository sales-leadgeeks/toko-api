SET LOCAL lock_timeout = '5s';
-- Returns, transfer proofs and answers in other people's tickets stay when an
-- account is deleted. They then have no user.
ALTER TABLE returns ALTER COLUMN user_id DROP NOT NULL;
ALTER TABLE payment_proofs ALTER COLUMN user_id DROP NOT NULL;
ALTER TABLE support_messages ALTER COLUMN author_id DROP NOT NULL;

-- Every choice a customer made about their data, as evidence of consent.
CREATE TABLE IF NOT EXISTS privacy_preference_changes (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  preferences jsonb NOT NULL,
  changed_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_privacy_preference_changes_user ON privacy_preference_changes (user_id, changed_at);
