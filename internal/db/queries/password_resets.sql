-- token holds a hash. raw_token matches a token that was stored before hashing
-- was introduced; it is empty for anything that looks like a hash.

-- name: CreatePasswordReset :one
INSERT INTO password_resets (user_id, token, expires_at)
VALUES ($1, $2, $3)
RETURNING id, user_id, token, expires_at, used_at, created_at;

-- name: ClaimPasswordReset :one
-- Uses a token up. Only the first of several requests gets a row.
UPDATE password_resets
SET used_at = sqlc.arg(now)
WHERE token IN (sqlc.arg(token_hash)::text, sqlc.arg(raw_token)::text)
  AND used_at IS NULL
  AND expires_at > sqlc.arg(now)
RETURNING user_id;

-- name: DeletePasswordResetsByUser :exec
DELETE FROM password_resets
WHERE user_id = $1;
