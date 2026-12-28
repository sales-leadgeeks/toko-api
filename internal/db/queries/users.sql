-- name: CreateUser :one
-- The account and its membership of the store it registers at.
WITH created AS (
  INSERT INTO users (name, email, password_hash, locale)
  VALUES (sqlc.arg(name), sqlc.arg(email), sqlc.arg(password_hash), COALESCE(sqlc.narg(locale)::text, 'id'))
  RETURNING id, name, email, phone, roles, email_verified_at, locale, created_at, updated_at
), membership AS (
  INSERT INTO tenant_memberships (tenant_id, user_id, role, status)
  SELECT sqlc.arg(tenant_id), created.id, 'CUSTOMER', 'ACTIVE' FROM created
)
SELECT id, name, email, phone, roles, email_verified_at, locale, created_at, updated_at FROM created;

-- name: GetUserByEmail :one
SELECT id, name, email, phone, password_hash, roles, email_verified_at, locale, created_at, updated_at, tokens_valid_from
FROM users
WHERE email = $1
LIMIT 1;

-- name: GetUserByID :one
SELECT id, name, email, phone, roles, email_verified_at, locale, created_at, updated_at, tokens_valid_from
FROM users
WHERE id = $1
LIMIT 1;

-- name: ResetPassword :one
-- Uses a reset token up, sets the password, and ends every session, access token, push
-- subscription and other reset of the user. Only the first of several requests with one token gets a row.
WITH claimed AS (
  UPDATE password_resets r
  SET used_at = sqlc.arg(now)
  WHERE r.token IN (sqlc.arg(token_hash)::text, sqlc.arg(raw_token)::text)
    AND r.used_at IS NULL
    AND r.expires_at > sqlc.arg(now)
  RETURNING r.id AS reset_id, r.user_id AS reset_user
), ended AS (
  DELETE FROM sessions s USING claimed WHERE s.user_id = claimed.reset_user
), pushes AS (
  DELETE FROM push_subscriptions p USING claimed WHERE p.user_id = claimed.reset_user
), others AS (
  DELETE FROM password_resets r USING claimed WHERE r.user_id = claimed.reset_user AND r.id <> claimed.reset_id
)
UPDATE users u
SET password_hash = sqlc.arg(password_hash), updated_at = now(),
    tokens_valid_from = date_trunc('second', sqlc.arg(now)::timestamptz), -- tokens carry whole seconds
    email_verified_at = COALESCE(u.email_verified_at, now()) -- the token came to the address
FROM claimed
WHERE u.id = claimed.reset_user
RETURNING u.name, u.email, u.locale;

-- name: RequireNewPassword :execrows
-- For somebody who becomes staff: anybody can have registered their address and still
-- know the password. No password matches the new value; a mailed link sets one. Once is
-- enough: nobody can sign in with a password from before. Tokens carry whole seconds, and
-- one of this second must not get the new role.
WITH ended AS (
  UPDATE users u SET password_hash = '!', updated_at = now(), tokens_valid_from = date_trunc('second', sqlc.arg(now)::timestamptz) + interval '1 second'
  WHERE u.id = sqlc.arg(id) AND u.tokens_valid_from IS NULL AND NOT 'admin' = ANY(u.roles)
  RETURNING u.id
), signed_out AS (
  DELETE FROM sessions s USING ended WHERE s.user_id = ended.id
), pushes AS (
  DELETE FROM push_subscriptions p USING ended WHERE p.user_id = ended.id
), codes AS (
  DELETE FROM user_recovery_codes c USING ended WHERE c.user_id = ended.id
), factors AS (
  DELETE FROM user_two_factor f USING ended WHERE f.user_id = ended.id
)
SELECT id FROM ended;

-- name: UpdateUserProfile :one
UPDATE users
SET name       = COALESCE(sqlc.narg('name'), name),
    phone      = COALESCE(sqlc.narg('phone'), phone),
    locale     = COALESCE(sqlc.narg('locale'), locale),
    updated_at = now()
WHERE id = sqlc.arg('id')
RETURNING id, name, email, phone, roles, email_verified_at, locale, created_at, updated_at;

-- name: VerifyUserEmail :one
-- Uses a verification token up and marks the address as the user's.
WITH claimed AS (
  UPDATE email_verifications v
  SET used_at = sqlc.arg(now)
  WHERE v.token IN (sqlc.arg(token_hash)::text, sqlc.arg(raw_token)::text)
    AND v.used_at IS NULL
    AND v.expires_at > sqlc.arg(now)
  RETURNING v.user_id AS verified_user
)
UPDATE users u
SET email_verified_at = COALESCE(u.email_verified_at, now()), updated_at = now()
FROM claimed
WHERE u.id = claimed.verified_user
RETURNING u.id, u.name, u.email, u.phone, u.roles, u.email_verified_at, u.locale, u.created_at, u.updated_at;

-- name: GetUserVerifiedBy :one
-- The user a used token has verified. The page behind the link can send it twice.
SELECT u.id, u.name, u.email, u.phone, u.roles, u.email_verified_at, u.locale, u.created_at, u.updated_at
FROM email_verifications v
JOIN users u ON u.id = v.user_id
WHERE v.token IN (sqlc.arg(token_hash)::text, sqlc.arg(raw_token)::text)
  AND v.used_at IS NOT NULL
  AND v.expires_at > sqlc.arg(now)
  AND u.email_verified_at IS NOT NULL;


-- name: IsAddressConfirmed :one
SELECT EXISTS (SELECT 1 FROM users WHERE email = sqlc.arg(email)::text::citext AND email_verified_at IS NOT NULL);
