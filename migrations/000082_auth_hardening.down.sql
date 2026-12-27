SET LOCAL lock_timeout = '5s';
DROP TABLE IF EXISTS user_recovery_codes;
DROP TABLE IF EXISTS user_two_factor;
DROP TABLE IF EXISTS session_used_tokens;
ALTER TABLE sessions DROP COLUMN IF EXISTS last_used_at;
