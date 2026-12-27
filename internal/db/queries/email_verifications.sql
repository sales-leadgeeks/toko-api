-- token holds a hash; see password_resets.sql for raw_token.

-- name: CreateEmailVerification :one
INSERT INTO email_verifications (user_id, token, expires_at)
VALUES ($1, $2, $3)
RETURNING id, user_id, token, expires_at, used_at, created_at;

-- name: ClaimEmailVerification :one
UPDATE email_verifications
SET used_at = sqlc.arg(now)
WHERE token IN (sqlc.arg(token_hash)::text, sqlc.arg(raw_token)::text)
  AND used_at IS NULL
  AND expires_at > sqlc.arg(now)
RETURNING user_id;
