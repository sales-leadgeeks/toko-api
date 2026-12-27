-- name: SubscribeNewsletter :one
-- Without confirmation (NEWSLETTER_DOUBLE_OPT_IN is off).
INSERT INTO newsletter_subscribers AS n (tenant_id, email, status, locale, updated_at)
VALUES (sqlc.arg(tenant_id), sqlc.arg(email), 'SUBSCRIBED', COALESCE(sqlc.narg(locale)::text, 'id'), now())
ON CONFLICT (tenant_id, email) DO UPDATE SET
    status = 'SUBSCRIBED',
    locale = COALESCE(sqlc.narg(locale)::text, n.locale),
    confirm_token_hash = NULL,
    confirm_expires_at = NULL,
    unsubscribed_at = NULL,
    updated_at = now()
RETURNING n.id, n.status, n.locale;

-- name: RequestNewsletterConfirmation :one
-- A subscriber stays as it is. Everybody else becomes PENDING with a new token,
-- which replaces an earlier one. It is one statement, so that known and unknown
-- addresses take the same work.
INSERT INTO newsletter_subscribers AS n (tenant_id, email, status, locale, confirm_token_hash, confirm_expires_at, updated_at)
VALUES (sqlc.arg(tenant_id), sqlc.arg(email), 'PENDING', COALESCE(sqlc.narg(locale)::text, 'id'), sqlc.arg(token_hash)::text, sqlc.arg(expires_at), now())
ON CONFLICT (tenant_id, email) DO UPDATE SET
    status = CASE WHEN n.status = 'SUBSCRIBED' THEN n.status ELSE 'PENDING' END,
    locale = CASE WHEN n.status = 'SUBSCRIBED' THEN n.locale ELSE COALESCE(sqlc.narg(locale)::text, n.locale) END,
    confirm_token_hash = CASE WHEN n.status = 'SUBSCRIBED' THEN n.confirm_token_hash ELSE EXCLUDED.confirm_token_hash END,
    confirm_expires_at = CASE WHEN n.status = 'SUBSCRIBED' THEN n.confirm_expires_at ELSE EXCLUDED.confirm_expires_at END,
    confirmed_at = CASE WHEN n.status = 'SUBSCRIBED' THEN n.confirmed_at END,
    unsubscribed_at = CASE WHEN n.status = 'SUBSCRIBED' THEN n.unsubscribed_at END,
    updated_at = CASE WHEN n.status = 'SUBSCRIBED' THEN n.updated_at ELSE now() END
RETURNING n.id, n.status, n.locale;

-- name: ConfirmNewsletter :one
-- Uses the token. No row when it is unknown, too old or already used.
UPDATE newsletter_subscribers
SET status = 'SUBSCRIBED', confirmed_at = sqlc.arg(now)::timestamptz, updated_at = now()
WHERE tenant_id = sqlc.arg(tenant_id) AND confirm_token_hash = sqlc.arg(token_hash)::text
  AND status = 'PENDING' AND confirm_expires_at > sqlc.arg(now)::timestamptz
RETURNING id, email, locale;

-- name: IsNewsletterConfirmed :one
-- Whether this token confirmed an address that is still subscribed.
SELECT EXISTS (
  SELECT 1 FROM newsletter_subscribers
  WHERE tenant_id = sqlc.arg(tenant_id) AND confirm_token_hash = sqlc.arg(token_hash)::text
    AND status = 'SUBSCRIBED' AND confirm_expires_at > sqlc.arg(now)::timestamptz);

-- name: UnsubscribeNewsletter :exec
-- An open confirmation link stops working too.
UPDATE newsletter_subscribers
SET status = 'UNSUBSCRIBED', unsubscribed_at = now(), confirm_token_hash = NULL, confirm_expires_at = NULL, updated_at = now()
WHERE tenant_id = sqlc.arg(tenant_id) AND id = sqlc.arg(id) AND status <> 'UNSUBSCRIBED';

-- name: ListNewsletterSubscribers :many
SELECT id, tenant_id, email, status, created_at, updated_at
FROM newsletter_subscribers
WHERE tenant_id = $1
ORDER BY created_at DESC
LIMIT $2 OFFSET $3;

-- name: CountNewsletterSubscribers :one
SELECT count(*)
FROM newsletter_subscribers
WHERE tenant_id = $1 AND status = 'SUBSCRIBED';

-- name: DeleteUnconfirmedSubscribers :execrows
-- Addresses nobody confirmed. Their link stopped working before this time.
DELETE FROM newsletter_subscribers WHERE status = 'PENDING' AND confirm_expires_at < sqlc.arg(before)::timestamptz;
