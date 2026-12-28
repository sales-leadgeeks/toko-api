-- name: GetPushSubscriptionsByUser :many
SELECT id, user_id, endpoint, p256dh, auth, created_at, updated_at
FROM push_subscriptions
WHERE user_id = $1;

-- name: CreatePushSubscription :one
-- A browser belongs to the account that subscribed last: the one before must not send its
-- orders to whoever uses the browser now.
WITH before AS (
  DELETE FROM push_subscriptions WHERE endpoint = $2 AND user_id <> $1
)
INSERT INTO push_subscriptions (user_id, endpoint, p256dh, auth)
VALUES ($1, $2, $3, $4)
ON CONFLICT (user_id, endpoint) DO UPDATE SET
    p256dh = EXCLUDED.p256dh,
    auth = EXCLUDED.auth,
    updated_at = NOW()
RETURNING id, user_id, endpoint, p256dh, auth, created_at, updated_at;

-- name: DeletePushSubscription :exec
DELETE FROM push_subscriptions
WHERE user_id = $1 AND endpoint = $2;

-- name: DeleteAllPushSubscriptions :exec
DELETE FROM push_subscriptions WHERE user_id = $1;

-- name: GetPushPreferences :one
SELECT user_id, enabled, order_updates, promo_updates, stock_updates, updated_at
FROM push_preferences
WHERE user_id = $1;

-- name: UpsertPushPreferences :one
-- Changes what is given. Everything is on for a user without preferences.
INSERT INTO push_preferences (user_id, enabled, order_updates, promo_updates, stock_updates)
VALUES (sqlc.arg(user_id), COALESCE(sqlc.narg(enabled)::boolean, true), COALESCE(sqlc.narg(order_updates)::boolean, true),
        COALESCE(sqlc.narg(promo_updates)::boolean, true), COALESCE(sqlc.narg(stock_updates)::boolean, true))
ON CONFLICT (user_id) DO UPDATE SET
    enabled = COALESCE(sqlc.narg(enabled)::boolean, push_preferences.enabled),
    order_updates = COALESCE(sqlc.narg(order_updates)::boolean, push_preferences.order_updates),
    promo_updates = COALESCE(sqlc.narg(promo_updates)::boolean, push_preferences.promo_updates),
    stock_updates = COALESCE(sqlc.narg(stock_updates)::boolean, push_preferences.stock_updates),
    updated_at = NOW()
RETURNING user_id, enabled, order_updates, promo_updates, stock_updates, updated_at;

-- name: TrimPushSubscriptions :exec
-- Keeps the $2 most recently (re)subscribed subscriptions of a user and
-- deletes the rest. updated_at is bumped by the CreatePushSubscription upsert.
DELETE FROM push_subscriptions
WHERE push_subscriptions.user_id = $1
  AND push_subscriptions.id IN (
    SELECT ps.id FROM push_subscriptions ps
    WHERE ps.user_id = $1
    ORDER BY ps.updated_at DESC, ps.id
    OFFSET $2
  );
