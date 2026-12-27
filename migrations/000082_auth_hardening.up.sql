SET LOCAL lock_timeout = '5s';
-- Sessions: when a session was last refreshed, and the refresh tokens it used
-- before. A token is used once; seeing an old one again ends the session.
ALTER TABLE sessions ADD COLUMN IF NOT EXISTS last_used_at timestamptz;
CREATE TABLE IF NOT EXISTS session_used_tokens (
  token_hash text PRIMARY KEY,
  session_id uuid NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
  used_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_session_used_tokens_session ON session_used_tokens (session_id);

-- Two-factor sign-in (TOTP). secret is encrypted by the application. A row with
-- enabled_at NULL is a setup that has not been confirmed yet. last_step is the
-- time step of the last accepted code, so that a code works once.
CREATE TABLE IF NOT EXISTS user_two_factor (
  user_id uuid PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
  secret bytea NOT NULL,
  setup_expires_at timestamptz NOT NULL,
  enabled_at timestamptz,
  last_step bigint NOT NULL DEFAULT 0,
  failures integer NOT NULL DEFAULT 0,
  failures_since timestamptz NOT NULL DEFAULT now(),
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE IF NOT EXISTS user_recovery_codes (
  user_id uuid NOT NULL REFERENCES user_two_factor(user_id) ON DELETE CASCADE,
  code_hash text NOT NULL,
  used_at timestamptz,
  PRIMARY KEY (user_id, code_hash)
);
