-- name: CreateSession :one
-- No row means that the password was changed or ended after it was checked.
INSERT INTO sessions (user_id, refresh_token, user_agent, ip, expires_at)
SELECT u.id, sqlc.arg(refresh_token), sqlc.arg(user_agent), sqlc.arg(ip), sqlc.arg(expires_at)
FROM users u
WHERE u.id = sqlc.arg(user_id) AND u.tokens_valid_from IS NOT DISTINCT FROM sqlc.arg(valid_from)
FOR SHARE
RETURNING *;

-- name: RotateSessionToken :one
-- Exchanges a refresh token for the next one. It is one statement, so of two
-- requests with the same token only one gets a row. The old token is remembered.
WITH rotated AS (
  UPDATE sessions s
  SET refresh_token = sqlc.arg(new_token),
      expires_at = sqlc.arg(new_expires_at),
      last_used_at = sqlc.arg(now)
  WHERE s.refresh_token = sqlc.arg(old_token)
    AND s.expires_at > sqlc.arg(now)
  RETURNING s.id AS session_id, s.user_id AS session_user
), remembered AS (
  INSERT INTO session_used_tokens (token_hash, session_id, used_at)
  SELECT sqlc.arg(old_token), rotated.session_id, sqlc.arg(now) FROM rotated
)
SELECT rotated.session_id, rotated.session_user FROM rotated;

-- name: GetUsedSessionToken :one
SELECT t.session_id, t.used_at, s.user_id, s.refresh_token, s.expires_at
FROM session_used_tokens t
JOIN sessions s ON s.id = t.session_id
WHERE t.token_hash = sqlc.arg(token_hash)
  AND s.expires_at > sqlc.arg(now);

-- name: DeleteSession :exec
DELETE FROM sessions
WHERE id = $1;

-- name: DeleteSessionByToken :exec
DELETE FROM sessions
WHERE refresh_token = $1;

-- name: DeleteSessionsByUser :exec
-- Signs the user out everywhere. A device that is signed out gets no pushes either.
WITH pushes AS (
  DELETE FROM push_subscriptions p WHERE p.user_id = $1
)
DELETE FROM sessions s
WHERE s.user_id = $1;

-- name: ListSessions :many
SELECT *
FROM sessions
WHERE user_id = sqlc.arg(user_id)
  AND expires_at > sqlc.arg(now)
ORDER BY COALESCE(last_used_at, created_at) DESC, id
LIMIT 100;

-- name: PruneExpiredAuth :one
-- Deletes what can no longer be used: expired sessions, and reset and
-- verification tokens a week after they expired.
WITH s AS (
  DELETE FROM sessions x WHERE x.expires_at < sqlc.arg(now) RETURNING 1
), t AS (
  DELETE FROM session_used_tokens x WHERE x.used_at < sqlc.arg(used_before) RETURNING 1
), r AS (
  DELETE FROM password_resets x WHERE x.expires_at < sqlc.arg(tokens_before) RETURNING 1
), v AS (
  DELETE FROM email_verifications x WHERE x.expires_at < sqlc.arg(tokens_before) RETURNING 1
)
SELECT ((SELECT count(*) FROM s) + (SELECT count(*) FROM t) + (SELECT count(*) FROM r) + (SELECT count(*) FROM v))::bigint AS deleted;

-- name: HasSessionFrom :one
-- Whether the account is signed in from this address.
SELECT EXISTS (
  SELECT 1 FROM sessions s JOIN users u ON u.id = s.user_id
  WHERE u.email = sqlc.arg(email) AND s.ip = sqlc.arg(ip)::text AND s.expires_at > sqlc.arg(now)
);
