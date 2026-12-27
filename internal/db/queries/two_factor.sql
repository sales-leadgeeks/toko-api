-- name: GetTwoFactor :one
SELECT * FROM user_two_factor WHERE user_id = $1;

-- name: StartTwoFactorSetup :one
-- Starts, or starts over, a setup. No row means two-factor is already on.
INSERT INTO user_two_factor (user_id, secret, setup_expires_at)
VALUES (sqlc.arg(user_id), sqlc.arg(secret), sqlc.arg(setup_expires_at))
ON CONFLICT (user_id) DO UPDATE
SET secret = EXCLUDED.secret,
    setup_expires_at = EXCLUDED.setup_expires_at,
    last_step = 0,
    failures = 0
WHERE user_two_factor.enabled_at IS NULL
RETURNING user_id;

-- name: BeginTwoFactorAttempt :one
-- Counts an attempt before the code is looked at, so that attempts at the same
-- moment cannot pass the limit. No row means too many failures in the window.
UPDATE user_two_factor
SET failures = CASE WHEN failures_since < sqlc.arg(window_start) THEN 1 ELSE failures + 1 END,
    failures_since = CASE WHEN failures_since < sqlc.arg(window_start) THEN sqlc.arg(now) ELSE failures_since END
WHERE user_id = sqlc.arg(user_id)
  AND (failures < sqlc.arg(max_failures)::int OR failures_since < sqlc.arg(window_start))
RETURNING *;

-- name: AcceptTwoFactorStep :execrows
-- Accepts a code of this time step. Each step works once.
UPDATE user_two_factor
SET last_step = sqlc.arg(step),
    failures = 0,
    enabled_at = COALESCE(enabled_at, sqlc.arg(now))
WHERE user_id = sqlc.arg(user_id)
  AND last_step < sqlc.arg(step);

-- name: ResetTwoFactorFailures :exec
UPDATE user_two_factor SET failures = 0 WHERE user_id = $1;

-- name: DeleteTwoFactor :exec
DELETE FROM user_two_factor WHERE user_id = $1;

-- name: DeleteRecoveryCodes :exec
DELETE FROM user_recovery_codes WHERE user_id = $1;

-- name: InsertRecoveryCodes :exec
INSERT INTO user_recovery_codes (user_id, code_hash)
SELECT sqlc.arg(user_id), unnest(sqlc.arg(code_hashes)::text[]);

-- name: UseRecoveryCode :execrows
UPDATE user_recovery_codes
SET used_at = now()
WHERE user_id = $1 AND code_hash = $2 AND used_at IS NULL;

-- name: CountRecoveryCodes :one
SELECT count(*) FROM user_recovery_codes WHERE user_id = $1 AND used_at IS NULL;
