SET LOCAL lock_timeout = '5s';
-- Set when a mailed link chose the password, or when the password was ended. Access tokens
-- and two-factor challenges from before are refused.
ALTER TABLE users ADD COLUMN IF NOT EXISTS tokens_valid_from timestamptz;
