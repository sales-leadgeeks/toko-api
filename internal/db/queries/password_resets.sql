-- token holds a hash. raw_token (ResetPassword, VerifyUserEmail in users.sql) matches a
-- token that was stored before hashing was introduced; it is empty for anything that
-- looks like a hash.

-- name: CreatePasswordReset :one
INSERT INTO password_resets (user_id, token, expires_at)
VALUES ($1, $2, $3)
RETURNING id, user_id, token, expires_at, used_at, created_at;
